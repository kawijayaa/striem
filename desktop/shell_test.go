package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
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
	Origin     string            `json:"origin"`
	Tables     string            `json:"tables"`
	Cell       string            `json:"cell"`
	Large      answer            `json:"large"`
	Zone       answer            `json:"zone"`
	Unmarked   int               `json:"unmarked"`
	InlineRan  bool              `json:"inlineRan"`
	Outside    string            `json:"outside"`
	Violations []string          `json:"violations"`
	Fonts      []string          `json:"fonts"`
	Runs       int               `json:"runs"`
	Title      string            `json:"title"`
	Settings   map[string]string `json:"settings"`
	Preview    string            `json:"preview"`
	Refused    string            `json:"refused"`
	Files      string            `json:"files"`
	LeftOut    string            `json:"leftOut"`
	Kept       string            `json:"kept"`
	Recent     string            `json:"recent"`
	Reopened   string            `json:"reopened"`
	Freed      string            `json:"freed"`
	Hunts      []string          `json:"hunts"`
	Name       string            `json:"name"`
	Created    string            `json:"created"`
	Note       string            `json:"note"`
	Row        string            `json:"row"`
	Empty      string            `json:"empty"`
	Again      string            `json:"again"`
	Focus      string            `json:"focus"`
	Buttons    []string          `json:"buttons"`
	Exported   string            `json:"exported"`
	Error      string            `json:"error"`
}

type answer struct {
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
	w, err := newWorkspace(filepath.Join(dir, "data"), logger)
	if err != nil {
		return err
	}
	defer w.Close()
	saved, err := openLibrary(filepath.Join(dir, "workspaces.json"))
	if err != nil {
		return err
	}
	d := &desktop{workspace: w, library: saved}
	if path := os.Getenv("STRIEM_DESKTOP_PROBE_OPEN"); path != "" {
		if err := d.Add([]string{path}); err != nil {
			return err
		}
	}
	var app *application.App
	var window *application.WebviewWindow
	handler := application.ChainMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/probe/drop":
				// From where GTK hands over a dropped file.
				var name string
				if err := json.NewDecoder(r.Body).Decode(&name); err != nil {
					logger.Error("probe drop", "error", err)
				}
				go window.InitiateFrontendDropProcessing([]string{filepath.Join(dir, name)}, 300, 300)
				rw.WriteHeader(http.StatusNoContent)
			case "/probe":
				if err := saveReport(dir, r.Body); err != nil {
					logger.Error("probe report", "error", err)
				}
				rw.WriteHeader(http.StatusNoContent)
				go app.Quit()
			default:
				next.ServeHTTP(rw, r)
			}
		})
	}, d.Handler())
	app = newApp(handler, logger, nil)
	window = newWindow(app, d, probe)
	d.save = func(name string) (string, error) { return filepath.Join(dir, name), nil }
	return app.Run()
}

// saveReport writes the page's report, and which workers run.
func saveReport(dir string, body io.Reader) error {
	report, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	workers, err := childProcesses()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "workers"), []byte(strings.Join(workers, " ")), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "report.json"), report, 0o600)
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
	signins, err := os.ReadFile("testdata/signins.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string][]byte{"signins.ndjson": signins, "bad.json": []byte("{\"a\":1}\n{broken\n")} {
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for run := 1; run <= 2; run++ {
		t.Run(strconv.Itoa(run), func(t *testing.T) { checkShell(t, dir, run) })
	}
}

func checkShell(t *testing.T, dir string, run int) {
	os.Remove(filepath.Join(dir, "report.json"))
	command := exec.CommandContext(t.Context(), os.Args[0])
	command.Env = append(os.Environ(), "STRIEM_DESKTOP_PROBE_DIR="+dir,
		"XDG_DATA_HOME="+filepath.Join(dir, "share"), "XDG_CACHE_HOME="+filepath.Join(dir, "cache"))
	if run > 1 {
		command.Env = append(command.Env, "STRIEM_DESKTOP_PROBE_OPEN="+filepath.Join(dir, "signins.ndjson"))
	}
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
		t.Errorf("origin %q; saved queries are tied to it", report.Origin)
	}
	if !strings.Contains(report.Tables, "Signins") {
		t.Errorf("tables: %q", report.Tables)
	}
	if report.Title != "Drop a log file" {
		t.Errorf("first screen: %q", report.Title)
	}
	if s := report.Settings; s["table"] != "Signins" || s["format"] != "json" || s["timestampPath"] != "timestamp" {
		t.Errorf("suggested settings: %v", s)
	}
	if !strings.Contains(report.Preview, "TimeGenerated") || !strings.Contains(report.Preview, "2026-08-04 08:00:00") {
		t.Errorf("preview: %q", report.Preview)
	}
	if !strings.Contains(report.Refused, "bad.json, record 2 (line 2)") {
		t.Errorf("bad file: %q", report.Refused)
	}
	if !strings.Contains(report.Files, "Files1 left out") || !strings.Contains(report.LeftOut, "record 2 (line 2)") {
		t.Errorf("left out records: %q, %q", report.Files, report.LeftOut)
	}
	if !strings.Contains(report.Kept, "Signins") {
		t.Errorf("the editor lost its text when a file was added: %q", report.Kept)
	}
	if !strings.Contains(report.Recent, "signins.ndjson, bad.json") || !strings.Contains(report.Reopened, "Bad") {
		t.Errorf("reopened: %q, %q", report.Recent, report.Reopened)
	}
	if strings.Contains(report.Freed, "Bad") || !strings.Contains(report.Freed, "Signins") || !strings.Contains(report.Freed, "Not imported") {
		t.Errorf("after freeing a file: %q", report.Freed)
	}
	if want := fmt.Sprintf("Case %d", run); report.Created != want {
		t.Errorf("new workspace %q, want %q", report.Created, want)
	}
	if h := report.Hunts; len(h) != 3 || !strings.Contains(h[0], "SavedFirst five") || strings.Contains(h[1], "First five") || !strings.Contains(h[2], "SavedFirst five") {
		t.Errorf("saved queries of the first, second and first workspace: %q", h)
	}
	if !strings.HasPrefix(report.Note, "Nothing was freed") || !strings.Contains(report.Row, "Not imported") || report.Empty != report.Name {
		t.Errorf("after freeing a workspace: %q, %q, %q", report.Note, report.Row, report.Empty)
	}
	if report.Focus != "table" {
		t.Errorf("the dialog focuses %q, want the table's name", report.Focus)
	}
	if !strings.Contains(report.Again, "Signins") || !strings.Contains(report.Again, "Bad") {
		t.Errorf("after importing again: %q", report.Again)
	}
	if buttons := strings.Join(report.Buttons, "|"); !strings.Contains(buttons, "Files") || strings.Contains(buttons, "Copy link") || strings.Contains(buttons, "Tasks") {
		t.Errorf("buttons: %s", buttons)
	}
	if report.Cell != "12" {
		t.Errorf("failed sign-ins: %q, want 12", report.Cell)
	}
	if report.Exported != "Exported 60 rows to results.csv" {
		t.Errorf("export: %q", report.Exported)
	}
	if csv, err := os.ReadFile(filepath.Join(dir, "results.csv")); err != nil || strings.Count(string(csv), "\n") != 61 {
		t.Errorf("exported file: %v\n%s", err, csv)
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
		// Query workers are gone before the application is. The webview's own
		// processes notice its end, which takes a busy machine a moment.
		started := time.Now()
		for {
			command, err := os.ReadFile("/proc/" + id + "/cmdline")
			if err != nil {
				break
			}
			name := strings.ReplaceAll(strings.TrimRight(string(command), "\x00"), "\x00", " ")
			if strings.HasSuffix(name, " worker") || time.Since(started) > 5*time.Second {
				t.Errorf("process %s outlived the application: %q", id, name)
				break
			}
			t.Logf("process %s is still ending: %.60q", id, name)
			time.Sleep(100 * time.Millisecond)
		}
	}
}
