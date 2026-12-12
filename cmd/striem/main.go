// Command striem serves the investigation workspace.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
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
	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/progress"
	"github.com/kawijayaa/striem/web"
)

// defaultGoMemoryLimit is the heap's soft limit when GOMEMLIMIT is unset.
// Segments are memory-mapped, so they count against the page cache, not
// this limit.
const defaultGoMemoryLimit = 2 << 30

func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(envOr("STRIEM_ADDR", ":8080")))
	}
	os.Exit(run())
}

// healthcheck asks the local server whether it is ready, for container
// health checks in images without a shell or HTTP client.
func healthcheck(addr string) int {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid STRIEM_ADDR:", err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	// A bare HTTP/1.0 request keeps the HTTP client out of the binary.
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 3*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := fmt.Fprintf(conn, "GET /api/ready HTTP/1.0\r\nHost: %s\r\n\r\n", net.JoinHostPort(host, port)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if fields := strings.Fields(status); len(fields) < 2 || fields[1] != "200" {
		fmt.Fprintln(os.Stderr, "not ready:", strings.TrimSpace(status))
		return 1
	}
	return 0
}

func run() int {
	level, err := parseLogLevel(os.Getenv("STRIEM_LOG_LEVEL"))
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	if err != nil {
		logger.Error("invalid log level", "error", err)
		return 1
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(defaultGoMemoryLimit)
	}
	// Ingestion can take minutes; stop cleanly on SIGINT or SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	manifestPath := os.Getenv("STRIEM_CONFIG")
	if manifestPath == "" {
		logger.Error("STRIEM_CONFIG must name the deployment manifest")
		return 1
	}
	dataDir := envOr("STRIEM_DATA_DIR", "./data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		logger.Error("could not create data directory", "error", err)
		return 1
	}
	maxInput, err := ingest.MaxInputBytesFromEnv()
	if err != nil {
		logger.Error("invalid STRIEM_MAX_INPUT_BYTES", "error", err)
		return 1
	}
	secureCookies, err := envBool("STRIEM_SECURE_COOKIES")
	if err != nil {
		logger.Error("invalid STRIEM_SECURE_COOKIES", "error", err)
		return 1
	}
	// Validate the manifest before listening, so mistakes fail fast.
	manifest, err := deploy.ReadManifest(manifestPath)
	if err == nil {
		_, err = manifest.Challenge()
	}
	if err != nil {
		logger.Error("invalid deployment manifest", "error", err)
		return 1
	}

	server := api.New(logger, web.Dist())
	server.SetChallengeName(manifest.ChallengeName)
	server.SetClientIPHeader(os.Getenv("STRIEM_CLIENT_IP_HEADER"))
	server.SetSecureCookies(secureCookies)
	if text := strings.TrimSpace(os.Getenv("STRIEM_RESULT_BUDGET_MB")); text != "" {
		mb, err := strconv.ParseInt(text, 10, 64)
		if err != nil || mb < 0 || mb > 1<<20 {
			logger.Error("invalid STRIEM_RESULT_BUDGET_MB", "error", "must be a whole number of MiB from 0 (off) to 1048576")
			return 1
		}
		server.SetResultBudget(mb << 20)
	}
	accessKey := os.Getenv("STRIEM_ACCESS_KEY")
	if err := server.SetAccessKey(accessKey); err != nil {
		logger.Error("invalid STRIEM_ACCESS_KEY", "error", err)
		return 1
	}
	httpServer := &http.Server{
		Addr:              envOr("STRIEM_ADDR", ":8080"),
		Handler:           server.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	failed := make(chan error, 1)
	logger.Info("listening", "address", httpServer.Addr)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	shutdown := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("could not shut down cleanly", "error", err)
		}
	}

	loaded, err := load(ctx, logger, manifestPath, dataDir, maxInput)
	if err != nil {
		shutdown()
		if ctx.Err() != nil {
			logger.Info("stopped during startup")
			return 0
		}
		// Exit, so the restart policy retries and orchestration sees it.
		logger.Error("startup failed", "error", err)
		return 1
	}
	if loaded.Progress.State().Total > 0 && accessKey == "" {
		logger.Warn("challenge questions are configured without STRIEM_ACCESS_KEY; anyone who can reach this deployment shares its progress and can read the flag once it is solved")
	}
	server.SetDeployment(loaded)
	logger.Info("ready")

	select {
	case <-ctx.Done():
		logger.Info("shutting down")
		shutdown()
		return 0
	case err := <-failed:
		logger.Error("server stopped unexpectedly", "error", err)
		return 1
	}
}

func load(ctx context.Context, logger *slog.Logger, manifestPath, dataDir string, maxInput int64) (*api.Deployment, error) {
	started := time.Now()
	d, err := deploy.Load(ctx, manifestPath, deploy.Options{DataDir: dataDir, MaxInputBytes: maxInput, Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("load deployment: %w", err)
	}
	rows := 0
	for _, dataset := range d.Datasets {
		rows += dataset.Rows
		if dataset.Skipped > 0 {
			logger.Warn("skipped records with invalid timestamps", "dataset", dataset.Name, "skipped", dataset.Skipped)
		}
	}
	challenge, err := d.Manifest.Challenge()
	if err != nil {
		return nil, err
	}
	store, err := progress.Open(filepath.Join(dataDir, "progress.json"), challenge)
	if err != nil {
		return nil, err
	}
	logger.Info("deployment loaded", "datasets", len(d.Datasets), "rows", rows, "duration", time.Since(started).Round(time.Millisecond))
	return &api.Deployment{ChallengeName: d.Manifest.ChallengeName, Catalog: d.Catalog, Progress: store}, nil
}

// parseLogLevel reads STRIEM_LOG_LEVEL: debug, info, warn or error.
func parseLogLevel(text string) (slog.Level, error) {
	var level slog.Level
	if strings.TrimSpace(text) == "" {
		return slog.LevelInfo, nil
	}
	if err := level.UnmarshalText([]byte(strings.TrimSpace(text))); err != nil {
		return slog.LevelInfo, fmt.Errorf("STRIEM_LOG_LEVEL must be debug, info, warn or error, got %q", text)
	}
	return level, nil
}

func envBool(name string) (bool, error) {
	text := strings.TrimSpace(os.Getenv(name))
	if text == "" {
		return false, nil
	}
	parsed, err := strconv.ParseBool(text)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false, got %q", name, text)
	}
	return parsed, nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
