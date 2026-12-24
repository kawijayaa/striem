package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// client calls the application as its page does.
type client struct {
	t *testing.T
	d *desktop
	h http.Handler
}

func newClient(t *testing.T) *client {
	t.Helper()
	w, err := newWorkspace(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	d := &desktop{workspace: w, pick: func() ([]string, error) { return nil, nil }}
	return &client{t: t, d: d, h: d.Handler()(http.NotFoundHandler())}
}

func (c *client) call(method, path string, body, into any) (int, string) {
	c.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		c.t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("X-Striem-Request", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if into != nil && w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			c.t.Fatal(err)
		}
	}
	return w.Code, w.Body.String()
}

// choose adds files and returns them as the dialog would open them.
func (c *client) choose(paths ...string) []openFile {
	c.t.Helper()
	if err := c.d.Add(paths); err != nil {
		c.t.Fatal(err)
	}
	var previews []preview
	c.call("GET", "/api/desktop/files", nil, &previews)
	files := make([]openFile, len(previews))
	for i, p := range previews {
		files[i] = openFile{p.ID, p.Settings}
	}
	return files
}

func (c *client) open(files []openFile) (int, string) {
	c.t.Helper()
	return c.call("POST", "/api/desktop/open", map[string]any{"files": files}, nil)
}

func (c *client) query(text string) string {
	c.t.Helper()
	var result struct {
		Rows [][]any `json:"rows"`
	}
	if code, body := c.call("POST", "/api/query", map[string]string{"query": text}, &result); code != http.StatusOK {
		c.t.Fatalf("%s: %d %s", text, code, body)
	}
	rows, _ := json.Marshal(result.Rows)
	return string(rows)
}

func (c *client) segments() int {
	entries, _ := os.ReadDir(filepath.Join(c.d.workspace.dataDir, "segments"))
	return len(entries)
}

func TestOpenFiles(t *testing.T) {
	c := newClient(t)
	ready := func() string { _, body := c.call("GET", "/api/ready", nil, nil); return body }
	if body := ready(); !strings.Contains(body, `"status":"empty"`) {
		t.Fatal(body)
	}
	const record = `{"time":"2024-01-01T00:00:00Z","user":"a"}` + "\n"
	first := write(t, "auth.json", record+record)
	files := c.choose(first, first)
	if len(files) != 1 {
		t.Fatalf("a file chosen twice is listed %d times", len(files))
	}
	if code, body := c.open(files); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if body := ready(); !strings.Contains(body, `"status":"ok"`) || !strings.Contains(body, "auth.json") {
		t.Error(body)
	}
	if rows := c.query(`Auth | where TimeGenerated == datetime(2024-01-01) | count`); rows != "[[2]]" {
		t.Error(rows)
	}

	// Files with one name, in tables that differ only in case, replace it.
	files = c.choose(write(t, "auth.json", record), write(t, "auth.json", record+record+record))
	files[1].Settings.Table = "AUTH"
	if code, body := c.open(files); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if rows := c.query(`Auth | count`); rows != "[[4]]" {
		t.Error(rows)
	}
	if n := c.segments(); n != 2 {
		t.Errorf("%d segments are kept, want 2", n)
	}

	// A file that cannot be imported leaves the open ones.
	bad := write(t, "bad.json", record+"{broken\n"+record)
	files = c.choose(bad)
	code, body := c.open(files)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "bad.json") || !strings.Contains(body, "line 2") || !strings.Contains(body, "Leave out unreadable") || strings.Contains(body, "invalidRecords") {
		t.Error(code, body)
	}
	if rows := c.query(`Auth | count`); rows != "[[4]]" {
		t.Error(rows)
	}
	files[0].Settings.SkipInvalidRecords = true
	if code, body := c.open(files); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if rows := c.query(`Bad | count`); rows != "[[2]]" {
		t.Error(rows)
	}
	if text, _ := os.ReadFile(bad); string(text) != record+"{broken\n"+record {
		t.Error("the log was changed")
	}
}

func TestPreview(t *testing.T) {
	c := newClient(t)
	path := write(t, "app.csv", "when,who\n2024-01-01,a\nlater,"+strings.Repeat("é", 200)+"\n")
	if err := c.d.Add([]string{path, filepath.Dir(path), path + ".missing"}); err != nil {
		t.Fatal(err)
	}
	var files []preview
	c.call("GET", "/api/desktop/files", nil, &files)
	if len(files) != 3 || files[0].Error != "" || !strings.Contains(files[1].Error, "folder") || files[2].Error == "" {
		t.Fatalf("%+v", files)
	}
	if files[0].Settings.Table != "App" || files[0].Settings.Format != "csv" || len(files[0].Rows) != 2 || !strings.HasSuffix(files[0].Rows[1][1], "é…") {
		t.Errorf("%+v", files[0])
	}
	change := openFile{files[0].ID, files[0].Settings}
	change.Settings.TimestampPath = "when"
	var p preview
	c.call("POST", "/api/desktop/preview", change, &p)
	if len(p.Times) != 2 || !strings.HasPrefix(p.Times[0], "2024-01-01T00:00") || p.Times[1] != "" || !strings.Contains(p.TimeError, "Record 2") {
		t.Errorf("times %q, error %q", p.Times, p.TimeError)
	}
	change.Settings.Table = "no table"
	c.call("POST", "/api/desktop/preview", change, &p)
	if p.Error != tableRule {
		t.Errorf("error %q", p.Error)
	}
	if code, _ := c.call("POST", "/api/desktop/preview", openFile{ID: 99}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("a file that was not chosen: %d", code)
	}
}

func TestRequestsNeedTheirHeader(t *testing.T) {
	c := newClient(t)
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, httptest.NewRequest("POST", "/api/desktop/pick", nil))
	if w.Code != http.StatusForbidden {
		t.Error(w.Code)
	}
}

func TestSecondWorkspace(t *testing.T) {
	c := newClient(t)
	if _, err := newWorkspace(c.d.workspace.dataDir, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "already open") {
		t.Errorf("error %v", err)
	}
}

func TestCloseEndsImport(t *testing.T) {
	c := newClient(t)
	c.d.workspace.close()
	files := c.choose(write(t, "a.json", `{"a":1}`))
	if code, body := c.open(files); code == http.StatusNoContent || !strings.Contains(body, context.Canceled.Error()) {
		t.Error(code, body)
	}
}
