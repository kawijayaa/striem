package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/deploy"
)

const (
	// maxProblems bounds the left out records listed for a file.
	maxProblems = 100
	// maxName bounds a workspace's name, in characters.
	maxName = 80
)

// savedWorkspace is a named set of files. Its ID stays while its name and files
// change; the page keeps saved queries under it.
type savedWorkspace struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Opened time.Time   `json:"opened"`
	Files  []savedFile `json:"files"`
}

type savedFile struct {
	Path     string   `json:"path"`
	Settings settings `json:"settings"`
	// Segment names the stored columns. It is empty while the file is not
	// imported, which takes no space.
	Segment string `json:"segment"`
	imported
}

// imported is what came of importing a file.
type imported struct {
	Rows    int `json:"rows"`
	LeftOut int `json:"leftOut"`
	// Problems say which records were left out and why, the first of them.
	Problems []string `json:"problems,omitempty"`
}

// library is the saved workspaces, stored in a file, most recent first.
type library struct {
	path string
	mu   sync.Mutex
	list []savedWorkspace
}

func openLibrary(path string) (*library, error) {
	r := &library{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &r.list); err != nil {
		// Set it aside: the logs are untouched, and can be opened anew.
		r.list = nil
		return r, os.Rename(path, path+".damaged")
	}
	return r, nil
}

func (r *library) All() []savedWorkspace {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}

func (r *library) Get(id string) (savedWorkspace, bool) {
	for _, w := range r.All() {
		if w.ID == id {
			return w, true
		}
	}
	return savedWorkspace{}, false
}

// IDFor returns the ID of the workspace with exactly these files that is still
// named after the first of them. One the user named is theirs to choose.
func (r *library) IDFor(paths []string) string {
	wanted := slices.Sorted(slices.Values(paths))
	for _, w := range r.All() {
		have := make([]string, len(w.Files))
		for i, f := range w.Files {
			have[i] = f.Path
		}
		slices.Sort(have)
		if slices.Equal(have, wanted) && strings.HasPrefix(w.Name, filepath.Base(paths[0])) {
			return w.ID
		}
	}
	return ""
}

// Problems returns the records left out when a segment was imported.
func (r *library) Problems(segment string) []string {
	for _, w := range r.All() {
		for _, f := range w.Files {
			if f.Segment == segment && segment != "" {
				return f.Problems
			}
		}
	}
	return nil
}

// Put saves w as the most recent workspace.
func (r *library) Put(w savedWorkspace) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := slices.DeleteFunc(slices.Clone(r.list), func(x savedWorkspace) bool { return x.ID == w.ID })
	return r.save(slices.Insert(list, 0, w))
}

// Create saves a new workspace without files.
func (r *library) Create(name string) (savedWorkspace, error) {
	name, err := r.checkName(name, "")
	if err != nil {
		return savedWorkspace{}, err
	}
	w := savedWorkspace{ID: rand.Text(), Name: name, Opened: time.Now().UTC()}
	return w, r.Put(w)
}

func (r *library) Rename(id, name string) (string, error) {
	name, err := r.checkName(name, id)
	if err != nil {
		return "", err
	}
	return name, r.change(id, func(w *savedWorkspace) { w.Name = name })
}

// Free marks the files of a workspace as not imported.
func (r *library) Free(id string) error {
	return r.change(id, func(w *savedWorkspace) {
		w.Files = slices.Clone(w.Files)
		for i := range w.Files {
			w.Files[i].Segment, w.Files[i].imported = "", imported{}
		}
	})
}

func (r *library) change(id string, change func(*savedWorkspace)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := slices.Clone(r.list)
	i := slices.IndexFunc(list, func(w savedWorkspace) bool { return w.ID == id })
	if i < 0 {
		return errNoWorkspace
	}
	change(&list[i])
	return r.save(list)
}

var errNoWorkspace = errors.New("the workspace no longer exists")

// checkName returns name as the workspace id would have it. Another
// workspace must not have it already.
func (r *library) checkName(name, id string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", errors.New("give the workspace a name")
	case utf8.RuneCountInString(name) > maxName:
		return "", fmt.Errorf("a workspace name has at most %d characters", maxName)
	case strings.ContainsFunc(name, unicode.IsControl):
		return "", errors.New("a workspace name is a single line")
	}
	for _, w := range r.All() {
		if w.ID != id && strings.EqualFold(w.Name, name) {
			return "", fmt.Errorf("there is already a workspace named %s", w.Name)
		}
	}
	return name, nil
}

// freeName is name, with a number if another workspace has it.
func (r *library) freeName(name string) string {
	base := []rune(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, name))
	base = base[:min(len(base), maxName-6)]
	name = string(base)
	for n := 2; ; n++ {
		if _, err := r.checkName(name, ""); err == nil || n > 9999 {
			return name
		}
		name = fmt.Sprintf("%s %d", string(base), n)
	}
}

func (r *library) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.save(slices.DeleteFunc(slices.Clone(r.list), func(x savedWorkspace) bool { return x.ID == id }))
}

// save makes list the saved one, unless it cannot be stored.
func (r *library) save(list []savedWorkspace) error {
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o750); err != nil {
		return err
	}
	temporary := r.path + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temporary, r.path); err != nil {
		return err
	}
	r.list = list
	return nil
}

// Segments lists the stored columns the workspaces use.
func (r *library) Segments() []deploy.Segment {
	var out []deploy.Segment
	for _, w := range r.All() {
		for _, f := range w.Files {
			if strings.TrimSpace(f.Segment) != "" {
				out = append(out, deploy.Segment{Dir: f.Segment})
			}
		}
	}
	return out
}
