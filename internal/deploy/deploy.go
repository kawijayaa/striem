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
	// Locked says that the caller holds the lock on DataDir, from LockDir,
	// as one does that loads again while a deployment is open.
	Locked bool
	// KeepUnused leaves the segments of other datasets in place, for the
	// caller to remove with RemoveUnused.
	KeepUnused bool
	// SchemaOnly leaves the catalog without rows and the segments closed, for
	// a process that has others query them.
	SchemaOnly bool
	// Progress, if set, is told often how far LoadFiles has come.
	Progress func(Progress)
	// LeftOut, if set, is told of the records an import leaves out. A
	// dataset that is stored already is not imported again.
	LeftOut func(dataset, where string, n int, reason error)
}

// Progress is how far a file has been read.
type Progress struct {
	// Dataset is the one being read, the Index-th of Count from 0.
	Dataset string `json:"dataset"`
	Index   int    `json:"index"`
	Count   int    `json:"count"`
	// Importing is false while the file is only compared with what is
	// stored, which comes first for every dataset.
	Importing bool  `json:"importing"`
	Read      int64 `json:"read"`
	Size      int64 `json:"size"`
}

// ImportError is a failure to import one dataset.
type ImportError struct {
	Dataset string
	Err     error
}

func (e *ImportError) Error() string { return fmt.Sprintf("import dataset %q: %v", e.Dataset, e.Err) }
func (e *ImportError) Unwrap() error { return e.Err }

// files opens datasets: from a manifest's directory, which they must not
// leave, or from anywhere for those the user chose one by one.
type files interface {
	Open(path string) (io.ReadCloser, error)
	Stat(path string) (os.FileInfo, error)
	// begin says what the files opened next are read for.
	begin(p Progress)
}

type rootFiles struct{ *os.Root }

func (r rootFiles) Open(path string) (io.ReadCloser, error) { return r.Root.Open(path) }
func (rootFiles) begin(Progress)                            {}

// chosenFiles reads files anywhere, until ctx ends, and reports how far.
type chosenFiles struct {
	ctx    context.Context
	report func(Progress)
	now    Progress
}

func (c *chosenFiles) Stat(path string) (os.FileInfo, error) { return os.Stat(path) }

func (c *chosenFiles) begin(p Progress) {
	c.now = p
	if c.report != nil {
		c.report(p)
	}
}

func (c *chosenFiles) Open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err == nil {
		c.now.Size = info.Size()
	}
	return &chosenFile{f, c}, nil
}

type chosenFile struct {
	*os.File
	files *chosenFiles
}

// Read hides the file's own shortcuts for copying, which would not stop.
func (f *chosenFile) Read(b []byte) (int, error) {
	if err := f.files.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := f.File.Read(b)
	f.files.now.Read += int64(n)
	if f.files.report != nil {
		f.files.report(f.files.now)
	}
	return n, err
}

// WriteTo keeps io.Copy from using the file's, which would not stop or
// report either.
func (f *chosenFile) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, struct{ io.Reader }{f})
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
func Load(ctx context.Context, manifestPath string, options Options) (*Deployment, error) {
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
	return load(ctx, manifest, datasets, rootFiles{root}, options)
}

// LoadFiles loads datasets without a manifest. Their paths name one file
// each, anywhere, and have no wildcards.
func LoadFiles(ctx context.Context, name string, datasets []Dataset, options Options) (*Deployment, error) {
	chosen := &chosenFiles{ctx: ctx, report: options.Progress}
	prepared, err := check(datasets, chosen, nil, func(d Dataset) ([]string, bool, error) {
		if !filepath.IsAbs(d.Path) {
			return nil, false, fmt.Errorf("dataset %q path %q is not absolute", d.Name, d.Path)
		}
		return []string{d.Path}, false, nil
	})
	if err != nil {
		return nil, err
	}
	return load(ctx, Manifest{ChallengeName: name, Datasets: datasets}, prepared, chosen, options)
}

// Sample reads the first limit records of the file at d.Path, which is
// taken as LoadFiles takes it.
func Sample(ctx context.Context, d Dataset, limit int, maxInput int64) (ingest.Sampled, ingest.Mapping, error) {
	mapping, err := d.mapping()
	if err != nil {
		return ingest.Sampled{}, mapping, err
	}
	mapping.MaxInputBytes = maxInput
	format, err := d.formatOf(d.Path)
	if err != nil {
		return ingest.Sampled{}, mapping, err
	}
	sampled, err := ingest.Sample(ctx, ingest.File{
		Name: d.Path, Format: format, Open: func() (io.ReadCloser, error) { return os.Open(d.Path) },
	}, mapping, limit)
	return sampled, mapping, err
}

// LockDir locks dir for this process until the file is closed.
func LockDir(ctx context.Context, dir string, logger *slog.Logger) (*os.File, error) {
	return lockDataDir(ctx, dir, logger)
}

// RemoveUnused deletes the segments in dataDir that are not among used.
func RemoveUnused(dataDir string, used []Segment, logger *slog.Logger) {
	keep := map[string]bool{}
	for _, s := range used {
		keep[filepath.Base(s.Dir)] = true
	}
	removeUnused(filepath.Join(dataDir, "segments"), keep, logger)
}

func load(ctx context.Context, manifest Manifest, datasets []prepared, root files, options Options) (loaded *Deployment, err error) {
	logger := options.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	segmentsDir := filepath.Join(options.DataDir, "segments")
	if err := os.MkdirAll(segmentsDir, 0o750); err != nil {
		return nil, fmt.Errorf("create segment directory: %w", err)
	}
	var lock *os.File
	if !options.Locked {
		if lock, err = lockDataDir(ctx, options.DataDir, logger); err != nil {
			return nil, err
		}
		defer func() {
			if err != nil {
				lock.Close()
			}
		}()
	}
	keep := map[string]bool{}
	var parts []catalog.Dataset
	defer func() {
		if err != nil || options.SchemaOnly {
			for _, part := range parts {
				part.Segment.Close()
			}
		}
	}()
	var segments []Segment
	var infos []DatasetInfo
	for index, d := range datasets {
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
			root.begin(Progress{Dataset: d.config.Name, Index: index, Count: len(datasets), Importing: true})
			if err := build(ctx, root, d, segmentsDir, options); err != nil {
				return nil, &ImportError{d.config.Name, err}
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
	if !options.KeepUnused {
		removeUnused(segmentsDir, keep, logger)
	}
	tables := catalog.New(parts)
	if options.SchemaOnly {
		tables = tables.Empty()
	}
	return &Deployment{Manifest: manifest, Catalog: tables, Datasets: infos, Segments: segments, lock: lock}, nil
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
	datasets, err := check(manifest.Datasets, rootFiles{root}, manifestInfo, func(d Dataset) ([]string, bool, error) {
		path := d.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(base, path)
		}
		relative, err := filepath.Rel(base, filepath.Clean(path))
		if err != nil || !filepath.IsLocal(relative) {
			return nil, false, fmt.Errorf("dataset %q path %q escapes the base directory", d.Name, d.Path)
		}
		paths, several, err := expand(root, relative)
		if err != nil {
			return nil, false, fmt.Errorf("dataset %q path %q: %v", d.Name, d.Path, err)
		}
		return paths, several, nil
	})
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	return datasets, root, nil
}

// check validates datasets and identifies their content. resolve returns
// the files a dataset's path names, for root to open, and whether it is a
// pattern. None of them may be the manifest, if there is one.
func check(datasets []Dataset, root files, manifest os.FileInfo, resolve func(Dataset) ([]string, bool, error)) ([]prepared, error) {
	fail := func(format string, args ...any) ([]prepared, error) {
		return nil, fmt.Errorf(format, args...)
	}
	names := map[string]bool{}
	tables := map[string]string{}
	var out []prepared
	for index, d := range datasets {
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
		paths, several, err := resolve(d)
		if err != nil {
			return nil, err
		}
		mapping, err := d.mapping()
		if err != nil {
			return fail("dataset %q: %v", d.Name, err)
		}
		var inputs []inputFile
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
			if manifest != nil && os.SameFile(info, manifest) {
				return fail("dataset %q path is the deployment manifest", d.Name)
			}
			format, err := d.formatOf(path)
			if err != nil {
				return fail("dataset %q: %v", d.Name, err)
			}
			inputs = append(inputs, inputFile{path, format})
		}
		if len(inputs) == 0 {
			return fail("dataset %q path %q matches no files", d.Name, d.Path)
		}
		root.begin(Progress{Dataset: d.Name, Index: index, Count: len(datasets)})
		signature, err := sign(d, root, inputs, several)
		if err != nil {
			return fail("read dataset %q: %w", d.Name, err)
		}
		out = append(out, prepared{config: d, mapping: mapping, files: inputs, signature: signature})
	}
	return out, nil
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

func signFile(root files, file inputFile) (signedFile, error) {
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
func sign(d Dataset, root files, inputs []inputFile, several bool) (string, error) {
	signed := make([]signedFile, len(inputs))
	for i, file := range inputs {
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
func build(ctx context.Context, root files, d prepared, segmentsDir string, options Options) (err error) {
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
	inputs := make([]ingest.File, len(d.files))
	for i, file := range d.files {
		inputs[i] = ingest.File{Name: file.path, Format: file.format, Open: func() (io.ReadCloser, error) { return root.Open(file.path) }}
	}
	mapping := d.mapping
	mapping.MaxInputBytes = options.MaxInputBytes
	if options.LeftOut != nil {
		mapping.LeftOut = func(where string, n int, reason error) { options.LeftOut(d.config.Name, where, n, reason) }
	}
	if _, err := ingest.ImportFiles(ctx, inputs, mapping, tmp); err != nil {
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
