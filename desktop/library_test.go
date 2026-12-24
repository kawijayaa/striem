package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestWorkspaces(t *testing.T) {
	c := newClient(t)
	must := func(code int, body string) {
		t.Helper()
		if code != http.StatusNoContent && code != http.StatusOK {
			t.Fatal(code, body)
		}
	}
	type listing struct {
		Workspaces []struct {
			ID, Name string
			Paths    []string
			Stored   int64
		}
		Stored int64
	}
	list := func() listing {
		t.Helper()
		var out listing
		must(c.call("GET", "/api/desktop/workspaces", nil, &out))
		return out
	}
	const record = `{"time":"2024-01-01T00:00:00Z"}` + "\n"
	one, two := write(t, "one.json", record), write(t, "two.json", record+record)

	// A new workspace is open and empty, and files go into it.
	must(c.workspaces("create", "", "  Case 1 ", nil))
	first := c.workspaceID()
	if got := list().Workspaces; len(got) != 1 || got[0].Name != "Case 1" || len(got[0].Paths) != 0 {
		t.Fatalf("%+v", got)
	}
	if _, body := c.call("GET", "/api/ready", nil, nil); !strings.Contains(body, `"status":"empty"`) || !strings.Contains(body, "Case 1") {
		t.Error(body)
	}
	must(c.open(c.choose(one, two)))
	if rows := c.query("Events | count"); rows != "[[3]]" || c.workspaceID() != first {
		t.Error(rows, c.workspaceID())
	}

	// Another holds one of the same files, and shares its copy.
	must(c.workspaces("create", "", "Case 2", nil))
	second := c.workspaceID()
	if len(c.files()) != 0 || second == first {
		t.Fatal("the new workspace has the old one's files")
	}
	if code, _ := c.call("POST", "/api/query", map[string]string{"query": "One"}, nil); code == http.StatusOK {
		t.Error("the other workspace's files can still be queried")
	}
	must(c.open(c.choose(one)))
	if n := c.segments(); n != 2 {
		t.Errorf("%d segments, want 2", n)
	}

	// Names are checked.
	for _, name := range []string{"", "  ", "case 1", "a\nb", strings.Repeat("x", 81)} {
		if code, _ := c.workspaces("create", "", name, nil); code != http.StatusUnprocessableEntity {
			t.Errorf("a workspace was named %q", name)
		}
		if code, _ := c.workspaces("rename", second, name, nil); code != http.StatusUnprocessableEntity {
			t.Errorf("a workspace was renamed %q", name)
		}
	}
	if c.workspaceID() != second {
		t.Error("a refused name closed the workspace")
	}
	must(c.workspaces("rename", second, "CASE 2", nil))
	must(c.workspaces("rename", first, "Phishing", nil))
	if got := list().Workspaces; got[0].Name != "CASE 2" || got[1].Name != "Phishing" {
		t.Errorf("%+v", got)
	}

	// Freeing deletes only copies that no workspace uses.
	if code, _ := c.workspaces("free", second, "", nil); code == http.StatusOK {
		t.Error("an open workspace lost its files")
	}
	before := list().Stored
	var freed struct{ Freed int64 }
	must(c.workspaces("free", first, "", &freed))
	after := list()
	if c.segments() != 1 || freed.Freed <= 0 || after.Stored != before-freed.Freed || after.Workspaces[1].Stored != 0 || len(after.Workspaces[1].Paths) != 2 {
		t.Errorf("freed %+v, now %+v", freed, after)
	}
	if rows := c.query("One | count"); rows != "[[1]]" {
		t.Error(rows)
	}

	// Its files wait there until they are imported again.
	must(c.workspaces("enter", first, "", nil))
	files := c.choose()
	if len(files) != 2 || !files[0].Idle || !files[1].Idle {
		t.Fatalf("%+v", files)
	}
	files[1].Idle = false
	must(c.open(files))
	if rows := c.query("Events | count"); rows != "[[2]]" {
		t.Error(rows)
	}
	if got := c.files(); !got[0].Idle || got[0].Stored != 0 || !got[1].Open || got[1].Stored == 0 {
		t.Errorf("%+v", got)
	}

	// Choosing an idle file again wakes it, until the dialog is dismissed.
	if files = c.choose(one); files[0].Idle || !c.files()[0].Fresh {
		t.Errorf("%+v", files)
	}
	c.d.dismiss()
	if got := c.files(); !got[0].Idle || got[0].Fresh {
		t.Errorf("%+v", got[0])
	}

	// The last open file can go too. The workspace and the logs stay.
	files = c.choose()
	files[1].Idle = true
	must(c.open(files))
	if code, _ := c.call("POST", "/api/query", map[string]string{"query": "Two"}, nil); code == http.StatusOK {
		t.Error("a file that was not imported can be queried")
	}
	if c.segments() != 1 || c.workspaceID() != first || len(c.files()) != 2 {
		t.Errorf("%d segments, workspace %s", c.segments(), c.workspaceID())
	}
	must(c.call("POST", "/api/desktop/close", nil, nil))
	must(c.workspaces("delete", second, "", nil))
	if left := list(); c.segments() != 0 || len(left.Workspaces) != 1 || left.Stored != 0 {
		t.Errorf("%+v", left)
	}
	if text, err := os.ReadFile(one); err != nil || string(text) != record {
		t.Error("a log was changed", err)
	}
	if code, _ := c.workspaces("enter", second, "", nil); code != http.StatusUnprocessableEntity {
		t.Error("a deleted workspace opened")
	}
}

func TestMissingLog(t *testing.T) {
	c := newClient(t)
	kept, gone := write(t, "kept.json", `{"a":1}`), write(t, "gone.json", `{"a":1}`)
	if code, body := c.open(c.choose(kept, gone)); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	id := c.workspaceID()
	c.close()
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	c.workspaces("enter", id, "", nil)
	files := c.choose()
	var r refusal
	_, body := c.open(files)
	json.Unmarshal([]byte(body), &r)
	if r.File != files[1].ID || !strings.HasPrefix(r.Error, "gone.json is no longer in ") {
		t.Error(body)
	}
	if code, body := c.open(files[:1]); code != http.StatusNoContent || c.query("Kept | count") != "[[1]]" {
		t.Error(code, body)
	}
}

func TestWorkspaceNamesForDroppedFiles(t *testing.T) {
	c := newClient(t)
	names := func() (out []string) {
		for _, w := range c.d.library.All() {
			out = append(out, w.Name)
		}
		return out
	}
	open := func(name, path string) {
		t.Helper()
		files := c.choose(path)
		if code, body := c.call("POST", "/api/desktop/open", map[string]any{"name": name, "files": files}, nil); code != http.StatusNoContent {
			t.Fatal(code, body)
		}
		c.close()
	}
	log := write(t, "a.json", `{"a":1}`)
	open("", log)
	open("", log) // finds the first
	open("Mine", log)
	open("", log) // still the first, not the one with a name
	open("", write(t, "a.json", `{"a":2}`))
	if got := strings.Join(names(), "|"); got != "a.json 2|a.json|Mine" {
		t.Error(got)
	}
	// More than the ten that were once remembered stay.
	for i := range 12 {
		if _, err := c.d.library.Create(strings.Repeat("n", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	again, err := openLibrary(c.d.library.path)
	if err != nil || len(again.All()) != 15 {
		t.Error(len(again.All()), err)
	}
}
