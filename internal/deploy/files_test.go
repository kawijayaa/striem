package deploy

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFiles(t *testing.T) {
	// Wildcard characters in a chosen file's name mean themselves.
	path := filepath.Join(t.TempDir(), "a[1]*.json")
	if err := os.WriteFile(path, []byte(`{"n":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	lock, err := LockDir(t.Context(), dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	options := Options{DataDir: dataDir, Locked: true, KeepUnused: true}
	set := Dataset{Name: "a", Table: "A", Path: path}
	first, err := LoadFiles(t.Context(), "one", []Dataset{set}, options)
	if err != nil {
		t.Fatal(err)
	}
	set.TimestampPath, set.InvalidTimestamps = "n", "skip"
	second, err := LoadFiles(t.Context(), "two", []Dataset{set}, options)
	if err != nil {
		t.Fatal(err)
	}
	if first.Datasets[0].Rows != 1 || second.Manifest.ChallengeName != "two" {
		t.Errorf("%+v %+v", first.Datasets, second.Manifest)
	}
	if err := first.Close(); err != nil {
		t.Error(err)
	}
	for _, d := range []*Deployment{first, second} {
		if _, err := os.Stat(d.Segments[0].Dir); err != nil {
			t.Error(err)
		}
	}
	RemoveUnused(dataDir, second.Segments, slog.New(slog.DiscardHandler))
	if _, err := os.Stat(first.Segments[0].Dir); !os.IsNotExist(err) {
		t.Errorf("the unused segment is still there: %v", err)
	}
	if _, err := os.Stat(second.Segments[0].Dir); err != nil {
		t.Error(err)
	}
	set.Path = "a.json"
	if _, err := LoadFiles(t.Context(), "", []Dataset{set}, options); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("relative path: %v", err)
	}
}
