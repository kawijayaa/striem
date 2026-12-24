package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
)

const (
	// maxRecent is how many workspaces are kept to open again.
	maxRecent = 10
	// maxProblems bounds the left out records listed for a file.
	maxProblems = 100
)

// recentWorkspace is a set of files that was opened. Its ID stays while files are
// added and removed; the page keeps saved queries under it.
type recentWorkspace struct {
	ID     string       `json:"id"`
	Name   string       `json:"name"`
	Opened time.Time    `json:"opened"`
	Files  []recentFile `json:"files"`
}

type recentFile struct {
	Path     string   `json:"path"`
	Settings settings `json:"settings"`
	// Segment names the stored columns.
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

// recentList is stored in a file, most recent first.
type recentList struct {
	path string
	mu   sync.Mutex
	list []recentWorkspace
}

func openRecent(path string) (*recentList, error) {
	r := &recentList{path: path}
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

func (r *recentList) All() []recentWorkspace {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}

func (r *recentList) Get(id string) (recentWorkspace, bool) {
	for _, w := range r.All() {
		if w.ID == id {
			return w, true
		}
	}
	return recentWorkspace{}, false
}

// IDFor returns the ID of the workspace with exactly these files.
func (r *recentList) IDFor(paths []string) string {
	wanted := slices.Sorted(slices.Values(paths))
	for _, w := range r.All() {
		have := make([]string, len(w.Files))
		for i, f := range w.Files {
			have[i] = f.Path
		}
		slices.Sort(have)
		if slices.Equal(have, wanted) {
			return w.ID
		}
	}
	return ""
}

// Problems returns the records left out when a segment was imported.
func (r *recentList) Problems(segment string) []string {
	for _, w := range r.All() {
		for _, f := range w.Files {
			if f.Segment == segment {
				return f.Problems
			}
		}
	}
	return nil
}

// Put makes w the most recent workspace.
func (r *recentList) Put(w recentWorkspace) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = slices.DeleteFunc(r.list, func(x recentWorkspace) bool { return x.ID == w.ID })
	r.list = slices.Insert(r.list, 0, w)
	r.list = r.list[:min(len(r.list), maxRecent)]
	return r.save()
}

func (r *recentList) Forget(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = slices.DeleteFunc(r.list, func(x recentWorkspace) bool { return x.ID == id })
	return r.save()
}

func (r *recentList) save() error {
	data, err := json.MarshalIndent(r.list, "", "  ")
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
	return os.Rename(temporary, r.path)
}

// Segments lists the stored columns the workspaces use.
func (r *recentList) Segments() []deploy.Segment {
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
