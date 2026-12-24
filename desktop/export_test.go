package main

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestExportResult(t *testing.T) {
	c := newClient(t)
	log := write(t, "log.json", strings.Repeat(`{"time":"2024-01-01T00:00:00Z","n":1}`+"\n", 3000)+`{"time":"2025-01-01T00:00:00Z","n":2}`)
	if code, body := c.open(c.choose(log)); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	original, _ := os.ReadFile(log)
	dir := t.TempDir()
	target := filepath.Join(dir, "out.csv")
	c.d.save = func(string) (string, error) { return target, nil }
	export := func(query string, more map[string]any) (int, string) {
		t.Helper()
		request := map[string]any{"query": query, "format": "csv", "timeRange": nil, "at": "2024-06-01T00:00:00Z"}
		for k, v := range more {
			request[k] = v
		}
		return c.call("POST", "/api/desktop/export", request, nil)
	}
	saved := func() string {
		t.Helper()
		text, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}

	if code, body := export("Log | project n", nil); code != http.StatusOK || !strings.Contains(body, `"rows":3001`) || strings.Count(saved(), "\n") != 3002 {
		t.Error(code, body)
	}
	// The range and the time of the result on screen apply.
	if code, body := export("Log | summarize count(), take_any(now())", map[string]any{"timeRange": map[string]string{"start": "2024-01-01T00:00:00Z", "end": "2024-02-01T00:00:00Z"}}); code != http.StatusOK || !strings.Contains(saved(), "3000,2024-06-01T00:00:00") {
		t.Error(code, body, saved())
	}

	// A failure leaves the file that was there, and nothing else.
	before := saved()
	if code, body := export("Log | nonsense", nil); code != http.StatusUnprocessableEntity || saved() != before {
		t.Error(code, body)
	}
	done := make(chan string)
	go func() {
		_, body := export("range a from 1 to 1500000 step 1 | extend b = strcat('row ', a), c = hash_sha256(tostring(a))", nil)
		done <- body
	}()
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		if parts, _ := filepath.Glob(filepath.Join(dir, ".striem-*")); len(parts) == 1 {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("the export did not start")
		}
	}
	c.call("POST", "/api/desktop/export/cancel", nil, nil)
	if body := <-done; !strings.Contains(body, "cancelled") || saved() != before {
		t.Error(body)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("files left: %v", entries)
	}

	// Logs are never overwritten, not even through a link.
	link := filepath.Join(dir, "link.csv")
	if err := os.Symlink(log, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{log, link} {
		target = path
		if code, body := export("Log", nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "one of your log files") {
			t.Error(code, body)
		}
	}
	if now, _ := os.ReadFile(log); string(now) != string(original) {
		t.Fatal("the log was changed")
	}

	target = filepath.Join(dir, "missing", "out.csv")
	if code, body := export("Log", nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "cannot save there") {
		t.Error(code, body)
	}
	target = ""
	if code, _ := export("Log", nil); code != http.StatusNoContent {
		t.Error("choosing no file is not an error:", code)
	}
	c.close()
	target = filepath.Join(dir, "closed.csv")
	if code, _ := export("Log", nil); code != http.StatusUnprocessableEntity {
		t.Error("exported from closed files:", code)
	}
}

func TestArgumentPaths(t *testing.T) {
	home, logs := t.TempDir(), filepath.Join(t.TempDir(), "b.evtx")
	got := argumentPaths(application.SecondInstanceData{Args: []string{"striem-desktop", "a.json", logs}, WorkingDir: home})
	if want := []string{filepath.Join(home, "a.json"), logs}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
