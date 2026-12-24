package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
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
	saved, err := openLibrary(filepath.Join(t.TempDir(), "config", "workspaces.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := &desktop{workspace: w, library: saved, pick: func() ([]string, error) { return nil, nil }}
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
	previews := c.files()
	files := make([]openFile, len(previews))
	for i, p := range previews {
		files[i] = openFile{p.ID, p.Settings, p.Idle}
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

func (c *client) files() []preview {
	c.t.Helper()
	var previews []preview
	c.call("GET", "/api/desktop/files", nil, &previews)
	return previews
}

func (c *client) close() {
	c.t.Helper()
	if code, body := c.call("POST", "/api/desktop/close", nil, nil); code != http.StatusNoContent {
		c.t.Fatal(code, body)
	}
}

func (c *client) workspaces(act, id, name string, into any) (int, string) {
	c.t.Helper()
	return c.call("POST", "/api/desktop/workspaces/"+act, map[string]string{"id": id, "name": name}, into)
}

func (c *client) workspaceID() string {
	c.t.Helper()
	var ready struct{ Desktop struct{ Workspace string } }
	c.call("GET", "/api/ready", nil, &ready)
	return ready.Desktop.Workspace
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
	c.close()
	files = c.choose(write(t, "auth.json", record), write(t, "auth.json", record+record+record))
	files[1].Settings.Table = "AUTH"
	if code, body := c.open(files); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if rows := c.query(`Auth | count`); rows != "[[4]]" {
		t.Error(rows)
	}
	if n := c.segments(); n != 3 {
		t.Errorf("%d segments are kept, want those of both workspaces", n)
	}

	// A file that cannot be imported leaves the open ones.
	bad := write(t, "bad.json", record+"{broken\n"+record)
	files = c.choose(bad)
	code, body := c.open(files)
	var r refusal
	json.Unmarshal([]byte(body), &r)
	if code != http.StatusUnprocessableEntity || !strings.HasPrefix(r.Error, "bad.json, record 2 (line 2): ") || strings.Contains(body, "invalidRecords") || r.File != files[2].ID || r.Skip != "records" {
		t.Error(code, body)
	}
	if rows := c.query(`Auth | count`); rows != "[[4]]" {
		t.Error(rows)
	}
	files[2].Settings.SkipInvalidRecords = true
	if code, body := c.open(files); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if rows := c.query(`Bad | count`); rows != "[[2]]" {
		t.Error(rows)
	}
	if rows := c.query(`Auth | count`); rows != "[[4]]" {
		t.Error("the files open before are gone:", rows)
	}
	last := c.files()[2]
	if !last.Open || last.Imported.Rows != 2 || last.Imported.LeftOut != 1 || len(last.Imported.Problems) != 1 || !strings.HasPrefix(last.Imported.Problems[0], "record 2 (line 2): ") {
		t.Errorf("%+v", last)
	}
	if body := ready(); !strings.Contains(body, `"leftOut":1`) {
		t.Error(body)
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
	change := openFile{ID: files[0].ID, Settings: files[0].Settings}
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
	if code, body := c.open(files); code == http.StatusNoContent || !strings.Contains(body, "cancelled") {
		t.Error(code, body)
	}
}

func TestReopen(t *testing.T) {
	c := newClient(t)
	const record = `{"time":"2024-01-01T00:00:00Z"}` + "\n"
	one, two := write(t, "one.json", record+"{broken\n"), write(t, "two.json", record+record)
	must := func(files []openFile) {
		t.Helper()
		if code, body := c.open(files); code != http.StatusNoContent {
			t.Fatal(code, body)
		}
	}
	files := c.choose(one)
	files[0].Settings.SkipInvalidRecords = true
	files[0].Settings.Table = "First"
	must(files)
	id := c.workspaceID()

	// Adding and removing files keeps the workspace and what is known of
	// the others.
	must(c.choose(two))
	if c.workspaceID() != id {
		t.Error("adding a file changed the workspace")
	}
	if rows := c.query("union First, Two | count"); rows != "[[3]]" {
		t.Error(rows)
	}
	if problems := c.files()[0].Imported.Problems; len(problems) != 1 {
		t.Errorf("left out records after a reload from the store: %q", problems)
	}
	open := c.choose()
	must(open[:1])
	if rows := c.query("Events | count"); rows != "[[1]]" || c.workspaceID() != id {
		t.Error(rows, c.workspaceID())
	}
	if n := c.segments(); n != 1 {
		t.Errorf("%d segments are kept, want 1", n)
	}

	// Closed files refuse queries, and open again as they were.
	c.close()
	if code, _ := c.call("POST", "/api/query", map[string]string{"query": "First"}, nil); code == http.StatusOK {
		t.Error("a query ran on closed files")
	}
	if len(c.files()) != 0 || c.workspaceID() != "" {
		t.Error("files are still open")
	}
	var restored []preview
	if code, body := c.workspaces("enter", id, "", &restored); code != http.StatusOK || len(restored) != 1 || restored[0].Settings.Table != "First" || restored[0].Open || restored[0].Fresh {
		t.Fatal(code, body)
	}
	c.d.dismiss()
	if len(c.files()) != 1 || c.workspaceID() != id {
		t.Error("cancelling lost the workspace's files")
	}
	c.close()
	// Choosing the same files finds the same workspace.
	files = c.choose(one)
	files[0].Settings.SkipInvalidRecords = true
	must(files)
	if c.workspaceID() != id {
		t.Error("the same files got another workspace")
	}

	// The list outlives the process; deleting removes what is stored.
	again, err := openLibrary(c.d.library.path)
	if err != nil || len(again.All()) != 1 || again.All()[0].Files[0].LeftOut != 1 {
		t.Fatalf("%+v, %v", again, err)
	}
	if code, _ := c.workspaces("delete", id, "", nil); code == http.StatusNoContent {
		t.Error("an open workspace was deleted")
	}
	c.close()
	if code, body := c.workspaces("delete", id, "", nil); code != http.StatusNoContent {
		t.Error(code, body)
	}
	if n := c.segments(); n != 0 || len(c.d.library.All()) != 0 {
		t.Errorf("%d segments remain", n)
	}
}

func TestLeftOutTimes(t *testing.T) {
	c := newClient(t)
	files := c.choose(write(t, "a.json", `{"time":"2024-01-01"}{"time":"never"}`))
	files[0].Settings.TimestampPath = "time"
	_, body := c.open(files)
	var r refusal
	json.Unmarshal([]byte(body), &r)
	if r.Skip != "times" || !strings.HasPrefix(r.Error, "a.json, record 2: timestamp") {
		t.Error(body)
	}
	files[0].Settings.SkipInvalidTimes = true
	if code, body := c.open(files); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if got := c.files()[0].Imported; got.LeftOut != 1 || len(got.Problems) != 1 || !strings.HasPrefix(got.Problems[0], "record 2: ") {
		t.Errorf("%+v", got)
	}
}

func TestCancelImport(t *testing.T) {
	c := newClient(t)
	small := write(t, "small.json", `{"a":1}`)
	if code, body := c.open(c.choose(small)); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	big := write(t, "big.json", strings.Repeat(`{"a":1,"text":"`+strings.Repeat("words ", 20)+`"}`+"\n", 400_000))
	files := c.choose(big)
	type result struct {
		code int
		body string
	}
	done := make(chan result)
	go func() {
		code, body := c.open(files)
		done <- result{code, body}
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		var p deploy.Progress
		c.call("GET", "/api/desktop/progress", nil, &p)
		if p.Importing && p.Dataset == "big.json" && p.Read > 0 {
			if p.Count != 2 || p.Index != 1 || p.Size < p.Read {
				t.Errorf("%+v", p)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the import did not report progress")
		}
	}
	c.call("POST", "/api/desktop/cancel", nil, nil)
	if r := <-done; r.code != http.StatusUnprocessableEntity || !strings.Contains(r.body, "cancelled") {
		t.Error(r)
	}
	if rows := c.query("Small | count"); rows != "[[1]]" {
		t.Error(rows)
	}
	if n := c.segments(); n != 1 {
		t.Errorf("%d segments, want 1: the cancelled import left some", n)
	}
}

func TestDamagedLibrary(t *testing.T) {
	path := write(t, "workspaces.json", "{")
	r, err := openLibrary(path)
	if err != nil || len(r.All()) != 0 {
		t.Fatal(r, err)
	}
	if _, err := os.Stat(path + ".damaged"); err != nil {
		t.Error(err)
	}
}
