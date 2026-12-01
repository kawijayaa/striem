package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kawijayaa/striem/internal/api"
	"github.com/kawijayaa/striem/internal/database"
	"github.com/kawijayaa/striem/internal/deployment"
	"github.com/kawijayaa/striem/internal/ingest"
)

// defaultGoMemoryLimit is the Go heap's soft limit when GOMEMLIMIT is
// unset. With SQLite's own limit (STRIEM_SQLITE_MEMORY_LIMIT, 1 GiB by
// default) it keeps the process near 2-3 GiB under hostile queries; set the
// container's hard memory limit above that.
const defaultGoMemoryLimit = 1 << 30

func main() {
	os.Exit(run())
}

func run() int {
	level, levelErr := parseLogLevel(os.Getenv("STRIEM_LOG_LEVEL"))
	logger := newConsoleLogger(os.Stdout, level)
	if levelErr != nil {
		logger.Error("Invalid log level", "error", levelErr)
		return 1
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(defaultGoMemoryLimit)
	}
	// Ingestion can take minutes; stop it cleanly on SIGINT or SIGTERM
	// rather than being killed with temporary files in place.
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	dataDir := envOrDefault("STRIEM_DATA_DIR", "./data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		logger.Error("Could not create data directory", "error", err)
		return 1
	}
	if err := ingest.SetTemporaryDirectory(dataDir); err != nil {
		logger.Error("Could not prepare the data directory for ingestion", "error", err)
		return 1
	}
	if _, err := ingest.ConfiguredMaxInputBytes(); err != nil {
		logger.Error("Invalid STRIEM_MAX_INPUT_BYTES", "error", err)
		return 1
	}
	secureCookies, err := envBool("STRIEM_SECURE_COOKIES")
	if err != nil {
		logger.Error("Invalid STRIEM_SECURE_COOKIES", "error", err)
		return 1
	}

	store, err := database.Open(filepath.Join(dataDir, "striem.db"))
	if err != nil {
		logger.Error("Could not open database", "error", err)
		return 1
	}
	defer store.Close()
	if value := os.Getenv("STRIEM_SQLITE_MEMORY_LIMIT"); value != "" {
		limit, err := strconv.ParseInt(value, 10, 64)
		if err == nil {
			err = store.LimitMemory(ctx, limit)
		}
		if err != nil {
			logger.Error("STRIEM_SQLITE_MEMORY_LIMIT must be a positive number of bytes", "error", err)
			return 1
		}
	}

	manifestPath := os.Getenv("STRIEM_CONFIG")
	apiServer := api.New(store, logger)
	apiServer.SetClientIPHeader(os.Getenv("STRIEM_CLIENT_IP_HEADER"))
	apiServer.SetSecureCookies(secureCookies)
	accessKey := os.Getenv("STRIEM_ACCESS_KEY")
	if err := apiServer.SetAccessKey(accessKey); err != nil {
		logger.Error("Invalid STRIEM_ACCESS_KEY", "error", err)
		return 1
	}
	nativeKusto, err := nativeKustoFromEnv()
	if err == nil && nativeKusto.AllowManagement && manifestPath != "" {
		// Management commands run with the service principal's rights; in a
		// challenge every player could change or drop the cluster's data.
		if hasQuestions, readErr := deployment.HasQuestions(manifestPath); readErr == nil && hasQuestions {
			err = errors.New("STRIEM_KUSTO_MANAGEMENT cannot be enabled for a deployment with challenge questions")
		}
	}
	if err == nil {
		err = apiServer.SetNativeKusto(nativeKusto)
	}
	if err != nil {
		logger.Error("Could not configure native Kusto", "error", err)
		return 1
	}
	if manifestPath != "" {
		if challengeName, err := deployment.ReadChallengeName(manifestPath); err == nil {
			apiServer.SetChallengeName(challengeName)
		}
	}
	apiServer.SetLoading()
	server := &http.Server{
		Addr:              envOrDefault("STRIEM_ADDR", ":8080"),
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverFailed := make(chan error, 1)
	logger.Info("Server listening", "address", server.Addr)
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverFailed <- err
		}
	}()
	shutdown := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("Could not shut down server cleanly", "error", err)
		}
	}

	if err := prepareDeployment(ctx, logger, store, apiServer, manifestPath, accessKey); err != nil {
		shutdown()
		if ctx.Err() != nil {
			logger.Info("Stopped during startup")
			return 0
		}
		// Exit so the container's restart policy retries a transient
		// failure, and the failure is visible to orchestration.
		logger.Error("Startup failed", "error", err)
		return 1
	}

	select {
	case <-ctx.Done():
		logger.Info("Shutting down")
		shutdown()
		return 0
	case err := <-serverFailed:
		logger.Error("Server stopped unexpectedly", "error", err)
		return 1
	}
}

// prepareDeployment ingests the manifest's datasets and publishes them.
func prepareDeployment(ctx context.Context, logger *slog.Logger, store *database.Store, apiServer *api.Server, manifestPath, accessKey string) error {
	if manifestPath != "" {
		datasets, err := deployment.Load(ctx, store, manifestPath)
		if err != nil {
			return fmt.Errorf("load deployment: %w", err)
		}
		var eventCount int64
		for _, dataset := range datasets {
			eventCount += dataset.EventCount
			if dataset.SkippedEvents > 0 {
				logger.Warn("Skipped records with invalid timestamps", "dataset", dataset.Name, "skipped", dataset.SkippedEvents)
			}
		}
		logger.Info("Deployment loaded", "datasets", len(datasets), "events", eventCount)
		if state, err := store.ChallengeState(ctx); err == nil && state.Total > 0 && accessKey == "" {
			logger.Warn("Challenge questions are configured without STRIEM_ACCESS_KEY; anyone who can reach this deployment shares its progress and can read the flag once it is solved")
		}
	} else {
		logger.Warn("STRIEM_CONFIG is not set; serving previously ingested datasets without challenge questions")
	}
	if _, err := store.DB().ExecContext(ctx, "PRAGMA analysis_limit = 400; PRAGMA optimize;"); err != nil {
		return fmt.Errorf("optimize database: %w", err)
	}
	reclaimed, err := store.Compact(ctx)
	if err != nil {
		return err
	}
	if reclaimed > 0 {
		logger.Info("Reclaimed disk space from replaced datasets", "bytes", reclaimed)
	}
	if err := apiServer.RefreshCatalog(ctx); err != nil {
		return fmt.Errorf("publish ingested deployment: %w", err)
	}
	logger.Info("Web interface ready")
	return nil
}

func envBool(name string) (bool, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return false, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false, got %q", name, value)
	}
	return parsed, nil
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
