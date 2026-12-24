package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/worker"
	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed testprobe.js
var probe string

type probeReport struct {
	Origin     string   `json:"origin"`
	Tables     string   `json:"tables"`
	Cell       string   `json:"cell"`
	Large      reply    `json:"large"`
	Zone       reply    `json:"zone"`
	Unmarked   int      `json:"unmarked"`
	InlineRan  bool     `json:"inlineRan"`
	Outside    string   `json:"outside"`
	Violations []string `json:"violations"`
	Fonts      []string `json:"fonts"`
	Runs       int      `json:"runs"`
	Error      string   `json:"error"`
}

type reply struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// TestMain also is the two processes the tests start: a query worker, and
// the application showing its window, which needs the main thread.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "worker" {
		if err := worker.Serve(os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	if dir := os.Getenv("STRIEM_DESKTOP_PROBE_DIR"); dir != "" {
		if err := runProbe(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func runProbe(dir string) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	w, err := openSample(filepath.Join(dir, "data"), logger)
	if err != nil {
		return err
	}
	defer w.Close()
	workers, err := childProcesses()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "workers"), []byte(strings.Join(workers, " ")), 0o600); err != nil {
		return err
	}
	var app *application.App
	handler := application.ChainMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/probe" {
				next.ServeHTTP(rw, r)
				return
			}
			var report json.RawMessage
			err := json.NewDecoder(r.Body).Decode(&report)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, "report.json"), report, 0o600)
			}
			if err != nil {
				logger.Error("probe report", "error", err)
			}
			rw.WriteHeader(http.StatusNoContent)
			go app.Quit()
		})
	}, w.Handler())
	app = newApp(handler, logger)
	options := windowOptions()
	options.JS = probe
	app.Window.NewWithOptions(options)
	return app.Run()
}

// childProcesses lists the process ids of this process's children.
func childProcesses() ([]string, error) {
	tasks, err := filepath.Glob("/proc/self/task/*/children")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, task := range tasks {
		text, err := os.ReadFile(task)
		if err != nil {
			continue
		}
		ids = append(ids, strings.Fields(string(text))...)
	}
	return ids, nil
}

// TestShell runs the interface in the real webview, twice with one profile.
// It opens windows, so it runs only when asked to.
func TestShell(t *testing.T) {
	if os.Getenv("STRIEM_DESKTOP_GUI") == "" {
		t.Skip("set STRIEM_DESKTOP_GUI=1 to open windows")
	}
	dir := t.TempDir()
	for run := 1; run <= 2; run++ {
		t.Run(strconv.Itoa(run), func(t *testing.T) { checkShell(t, dir, run) })
	}
}

func checkShell(t *testing.T, dir string, run int) {
	os.Remove(filepath.Join(dir, "report.json"))
	command := exec.CommandContext(t.Context(), os.Args[0])
	command.Env = append(os.Environ(), "STRIEM_DESKTOP_PROBE_DIR="+dir,
		"XDG_DATA_HOME="+filepath.Join(dir, "share"), "XDG_CACHE_HOME="+filepath.Join(dir, "cache"))
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(40*time.Second, func() { command.Process.Kill() })
	err := command.Wait()
	timer.Stop()
	t.Logf("output:\n%s", output.String())
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("report: %s", text)
	var report probeReport
	if err := json.Unmarshal(text, &report); err != nil {
		t.Fatal(err)
	}
	if report.Error != "" {
		t.Fatal(report.Error)
	}
	if report.Origin != "wails://localhost" {
		t.Errorf("origin %q; saved hunts are tied to it", report.Origin)
	}
	if !strings.Contains(report.Tables, "SignIns") {
		t.Errorf("tables: %q", report.Tables)
	}
	if report.Cell != "12" {
		t.Errorf("failed sign-ins: %q, want 12", report.Cell)
	}
	if report.Large.Status != http.StatusOK || !strings.Contains(report.Large.Body, "30000") {
		t.Errorf("large query: %d %.200s", report.Large.Status, report.Large.Body)
	}
	if report.Zone.Status != http.StatusOK || !strings.Contains(report.Zone.Body, "T17:00") {
		t.Errorf("time zone query: %d %.200s", report.Zone.Status, report.Zone.Body)
	}
	if report.Unmarked != http.StatusForbidden {
		t.Errorf("query without the request header: %d, want 403", report.Unmarked)
	}
	if report.InlineRan || report.Outside != "blocked" || len(report.Violations) != 2 {
		t.Errorf("content security policy: inline ran %v, outside request %s, violations %q", report.InlineRan, report.Outside, report.Violations)
	}
	if !slices.ContainsFunc(report.Fonts, func(f string) bool { return strings.Contains(f, "Inter") }) {
		t.Errorf("fonts: %q", report.Fonts)
	}
	if report.Runs != run {
		t.Errorf("saved run count %d, want %d: page storage did not persist", report.Runs, run)
	}
	workers, err := os.ReadFile(filepath.Join(dir, "workers"))
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(string(workers))) == 0 {
		t.Error("no query workers were started")
	}
	for _, id := range strings.Fields(string(workers)) {
		if _, err := os.Stat("/proc/" + id); err == nil {
			t.Errorf("worker %s outlived the application", id)
		}
	}
}
