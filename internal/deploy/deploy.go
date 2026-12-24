package deploy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kawijayaa/striem/internal/catalog"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/store"
)

// formatVersion changes when ingestion changes what it stores, so cached
// segments are rebuilt.
const formatVersion = 2

// Options configures Load.
type Options struct {
	DataDir       string
	MaxInputBytes int64
	Logger        *slog.Logger
}

// DatasetInfo describes a loaded dataset.
type DatasetInfo struct {
	Name  string `json:"name"`
	Table string `json:"table"`
	Rows  int    `json:"rows"`
	// Skipped counts records left out for their timestamps, and Invalid
	// malformed or damaged ones.
	Skipped int `json:"skipped"`
	Invalid int `json:"invalid"`
}

// Segment locates a dataset's stored columns, for processes that read a
// loaded deployment.
type Segment struct {
	Name   string `json:"name"`
	Table  string `json:"table"`
	Source string `json:"source"`
	Dir    string `json:"dir"`
}

// Deployment is a loaded manifest.
type Deployment struct {
	Manifest Manifest
	Catalog  *catalog.Catalog
	Datasets []DatasetInfo
	Segments []Segment
	lock     *os.File
}

// Close releases the data directory for other servers. The catalog stays
// readable.
func (d *Deployment) Close() error {
	if d.lock == nil {
		return nil
	}
	err := d.lock.Close()
	d.lock = nil
	return err
}

// OpenCatalog opens the segments of a loaded deployment.
func OpenCatalog(segments []Segment) (*catalog.Catalog, error) {
	parts := make([]catalog.Dataset, len(segments))
	for k, s := range segments {
		segment, err := store.Open(s.Dir)
		if err != nil {
			return nil, fmt.Errorf("open dataset %q: %w", s.Name, err)
		}
		parts[k] = catalog.Dataset{Name: s.Name, Table: s.Table, Source: s.Source, Segment: segment}
	}
	return catalog.New(parts), nil
}

type prepared struct {
	config    Dataset
	mapping   ingest.Mapping
	files     []inputFile
	signature string
}

// inputFile is a dataset's file, by its path in the manifest directory.
type inputFile struct{ path, format string }

// Load validates the manifest at path and builds or reuses each dataset's
// segment under DataDir/segments. It locks DataDir until the deployment is
// closed or the process ends.
func Load(ctx context.Context, manifestPath string, options Options) (loaded *Deployment, err error) {
	logger := options.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	manifest, err := ReadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	if _, err := manifest.Challenge(); err != nil {
		return nil, err
	}
	datasets, root, err := prepare(manifest, manifestPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	segmentsDir := filepath.Join(options.DataDir, "segments")
	if err := os.MkdirAll(segmentsDir, 0o750); err != nil {
		return nil, fmt.Errorf("create segment directory: %w", err)
	}
	lock, err := lockDataDir(ctx, options.DataDir, logger)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	keep := map[string]bool{}
	var parts []catalog.Dataset
	var segments []Segment
	var infos []DatasetInfo
	for _, d := range datasets {
		keep[d.signature] = true
		dir := filepath.Join(segmentsDir, d.signature)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := store.Verify(dir); err != nil {
			if _, statErr := os.Stat(dir); statErr == nil {
				logger.Warn("rebuilding damaged segment", "dataset", d.config.Name, "error", err)
				if err := os.RemoveAll(dir); err != nil {
					return nil, fmt.Errorf("remove segment of dataset %q: %w", d.config.Name, err)
				}
			}
			started := time.Now()
			if err := build(ctx, root, d, segmentsDir, options.MaxInputBytes); err != nil {
				return nil, fmt.Errorf("import dataset %q: %w", d.config.Name, err)
			}
			logger.Info("imported dataset", "dataset", d.config.Name, "table", d.config.Table, "duration", time.Since(started).Round(time.Millisecond))
		}
		segment, err := store.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open dataset %q: %w", d.config.Name, err)
		}
		meta := segment.Meta
		logger.Info("dataset ready", "dataset", d.config.Name, "table", d.config.Table, "rows", meta.Rows, "skipped", meta.Skipped, "invalid", meta.Invalid)
		if meta.Invalid > 0 {
			logger.Warn("left out malformed or damaged records, as invalidRecords: skip asks", "dataset", d.config.Name, "invalid", meta.Invalid)
		}
		parts = append(parts, catalog.Dataset{Name: d.config.Name, Table: d.config.Table, Source: d.config.Source, Segment: segment})
		segments = append(segments, Segment{Name: d.config.Name, Table: d.config.Table, Source: d.config.Source, Dir: dir})
		infos = append(infos, DatasetInfo{Name: d.config.Name, Table: d.config.Table, Rows: meta.Rows, Skipped: meta.Skipped, Invalid: meta.Invalid})
	}
	removeUnused(segmentsDir, keep, logger)
	return &Deployment{Manifest: manifest, Catalog: catalog.New(parts), Datasets: infos, Segments: segments, lock: lock}, nil
}

func prepare(manifest Manifest, manifestPath string) ([]prepared, *os.Root, error) {
	if len(manifest.Datasets) == 0 {
		return nil, nil, fmt.Errorf("deployment manifest contains no datasets")
	}
	base, err := filepath.Abs(filepath.Dir(manifestPath))
	if err != nil {
		return nil, nil, fmt.Errorf("resolve manifest directory: %w", err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, nil, fmt.Errorf("open manifest directory: %w", err)
	}
	manifestInfo, err := os.Stat(manifestPath)
	if err != nil {
		root.Close()
		return nil, nil, fmt.Errorf("stat deployment manifest: %w", err)
	}
	fail := func(format string, args ...any) ([]prepared, *os.Root, error) {
		root.Close()
		return nil, nil, fmt.Errorf(format, args...)
	}
	names := map[string]bool{}
	tables := map[string]string{}
	var out []prepared
	for index, d := range manifest.Datasets {
		if strings.TrimSpace(d.Name) == "" {
			return fail("dataset %d has no name", index+1)
		}
		if names[d.Name] {
			return fail("dataset name %q is configured more than once", d.Name)
		}
		names[d.Name] = true
		if strings.TrimSpace(d.Table) == "" {
			return fail("dataset %q has no table", d.Name)
		}
		if !ValidTableName(d.Table) {
			return fail("dataset %q table %q must be a KQL identifier other than Events, which names every dataset together", d.Name, d.Table)
		}
		key := strings.ToLower(d.Table)
		if spelling, ok := tables[key]; ok && spelling != d.Table {
			return fail("table %q uses inconsistent casing; use %q", d.Table, spelling)
		}
		tables[key] = d.Table
		if strings.TrimSpace(d.Path) == "" {
			return fail("dataset %q has no path", d.Name)
		}
		switch d.InvalidTimestamps {
		case "", "fail", "skip":
		default:
			return fail("dataset %q invalidTimestamps must be fail or skip", d.Name)
		}
		switch d.InvalidRecords {
		case "", "fail", "skip":
		default:
			return fail("dataset %q invalidRecords must be fail or skip", d.Name)
		}
		path := d.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(base, path)
		}
		relative, err := filepath.Rel(base, filepath.Clean(path))
		if err != nil || !filepath.IsLocal(relative) {
			return fail("dataset %q path %q escapes the base directory", d.Name, d.Path)
		}
		paths, several, err := expand(root, relative)
		if err != nil {
			return fail("dataset %q path %q: %v", d.Name, d.Path, err)
		}
		mapping, err := d.mapping()
		if err != nil {
			return fail("dataset %q: %v", d.Name, err)
		}
		var files []inputFile
		for _, path := range paths {
			// Root.Stat refuses symlinks that leave the directory.
			info, err := root.Stat(path)
			if err != nil {
				return fail("stat dataset %q: %v", d.Name, err)
			}
			if several && info.IsDir() {
				continue
			}
			if !info.Mode().IsRegular() {
				return fail("dataset %q must be a regular file", d.Name)
			}
			// Ingesting the manifest would publish the flag and answers.
			if os.SameFile(info, manifestInfo) {
				return fail("dataset %q path is the deployment manifest", d.Name)
			}
			format, err := d.formatOf(path)
			if err != nil {
				return fail("dataset %q: %v", d.Name, err)
			}
			files = append(files, inputFile{path, format})
		}
		if len(files) == 0 {
			return fail("dataset %q path %q matches no files", d.Name, d.Path)
		}
		signature, err := sign(d, root, files, several)
		if err != nil {
			return fail("read dataset %q: %v", d.Name, err)
		}
		out = append(out, prepared{config: d, mapping: mapping, files: files, signature: signature})
	}
	return out, root, nil
}

// expand returns the files path names. A path that exists is itself, even
// with a wildcard's characters in it; several reports that it was a pattern.
func expand(root *os.Root, path string) (paths []string, several bool, err error) {
	if _, err := root.Stat(path); err == nil || !strings.ContainsAny(path, "*?[") {
		return []string{path}, false, nil
	}
	paths, err = fs.Glob(root.FS(), filepath.ToSlash(path))
	if err != nil {
		return nil, true, err
	}
	slices.Sort(paths)
	return paths, true, nil
}

// signedFile identifies one file of several.
type signedFile struct {
	Format  string `json:"format"`
	Size    int64  `json:"size"`
	Content string `json:"content"`
}

func signFile(root *os.Root, file inputFile) (signedFile, error) {
	input, err := root.Open(file.path)
	if err != nil {
		return signedFile{}, err
	}
	defer input.Close()
	content := sha256.New()
	size, err := io.Copy(content, input)
	return signedFile{file.format, size, hex.EncodeToString(content.Sum(nil))}, err
}

// sign identifies a dataset's configuration and content, so an edited
// file or mapping rebuilds its segment.
func sign(d Dataset, root *os.Root, files []inputFile, several bool) (string, error) {
	signed := make([]signedFile, len(files))
	for i, file := range files {
		var err error
		if signed[i], err = signFile(root, file); err != nil {
			return "", err
		}
	}
	// A single file is written as it was before patterns existed, which
	// keeps the segments imported then.
	var one signedFile
	if !several {
		one, signed = signed[0], nil
	}
	payload, err := json.Marshal(struct {
		Version         int    `json:"version"`
		StoreVersion    int    `json:"storeVersion"`
		Format          string `json:"format"`
		Source          string `json:"source"`
		SourcePath      string `json:"sourcePath"`
		TimestampPath   string `json:"timestampPath"`
		TimestampFormat string `json:"timestampFormat"`
		Invalid         string `json:"invalidTimestamps"`
		InvalidRecords  string `json:"invalidRecords"`
		Size            int64  `json:"size"`
		Content         string `json:"content"`

		Files         []signedFile `json:"files,omitempty"`
		Timezone      string       `json:"timezone,omitempty"`
		TimestampYear int          `json:"timestampYear,omitempty"`
		Pattern       string       `json:"pattern,omitempty"`
		Delimiter     string       `json:"delimiter,omitempty"`
		RecordsPath   string       `json:"recordsPath,omitempty"`
	}{formatVersion, store.FormatVersion, one.Format, d.Source, d.SourcePath, d.TimestampPath, d.TimestampFormat, d.InvalidTimestamps, d.InvalidRecords, one.Size, one.Content,
		signed, d.Timezone, d.TimestampYear, d.Pattern, d.Delimiter, d.RecordsPath})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

// build imports a dataset into a temporary directory and renames it into
// place, so a crash never leaves a partial segment under its final name.
func build(ctx context.Context, root *os.Root, d prepared, segmentsDir string, maxInput int64) (err error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := filepath.Join(segmentsDir, ".tmp-"+hex.EncodeToString(suffix[:]))
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
	files := make([]ingest.File, len(d.files))
	for i, file := range d.files {
		files[i] = ingest.File{Name: file.path, Format: file.format, Open: func() (io.ReadCloser, error) { return root.Open(file.path) }}
	}
	mapping := d.mapping
	mapping.MaxInputBytes = maxInput
	if _, err := ingest.ImportFiles(ctx, files, mapping, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(segmentsDir, d.signature)); err != nil {
		return err
	}
	return store.SyncDir(segmentsDir)
}

// removeUnused deletes segments no dataset uses and abandoned builds.
func removeUnused(segmentsDir string, keep map[string]bool, logger *slog.Logger) {
	entries, err := os.ReadDir(segmentsDir)
	if err != nil {
		logger.Warn("list segments", "error", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if keep[name] || !entry.IsDir() || !(strings.HasPrefix(name, ".tmp-") || isSignature(name)) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(segmentsDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Warn("remove unused segment", "segment", name, "error", err)
		}
	}
}

func isSignature(name string) bool {
	if len(name) != 64 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}
