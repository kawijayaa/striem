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
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kawijayaa/striem/next/internal/catalog"
	"github.com/kawijayaa/striem/next/internal/ingest"
	"github.com/kawijayaa/striem/next/internal/store"
)

// formatVersion changes when ingestion changes what it stores, so cached
// segments are rebuilt.
const formatVersion = 1

// Options configures Load.
type Options struct {
	DataDir       string
	MaxInputBytes int64
	Logger        *slog.Logger
}

// DatasetInfo describes a loaded dataset.
type DatasetInfo struct {
	Name    string `json:"name"`
	Table   string `json:"table"`
	Rows    int    `json:"rows"`
	Skipped int    `json:"skipped"`
}

// Deployment is a loaded manifest.
type Deployment struct {
	Manifest Manifest
	Catalog  *catalog.Catalog
	Datasets []DatasetInfo
}

type prepared struct {
	config    Dataset
	path      string // relative to the manifest directory
	format    string
	signature string
}

// Load validates the manifest at path and builds or reuses each dataset's
// segment under DataDir/segments.
func Load(ctx context.Context, manifestPath string, options Options) (*Deployment, error) {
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
	keep := map[string]bool{}
	var parts []catalog.Dataset
	var infos []DatasetInfo
	for _, d := range datasets {
		keep[d.signature] = true
		dir := filepath.Join(segmentsDir, d.signature)
		segment, err := store.Open(dir)
		if err != nil {
			if _, statErr := os.Stat(dir); statErr == nil {
				logger.Warn("rebuilding unreadable segment", "dataset", d.config.Name, "error", err)
				if err := os.RemoveAll(dir); err != nil {
					return nil, fmt.Errorf("remove segment of dataset %q: %w", d.config.Name, err)
				}
			}
			started := time.Now()
			if err := build(ctx, root, d, segmentsDir, options.MaxInputBytes); err != nil {
				return nil, fmt.Errorf("import dataset %q: %w", d.config.Name, err)
			}
			if segment, err = store.Open(dir); err != nil {
				return nil, fmt.Errorf("open dataset %q: %w", d.config.Name, err)
			}
			logger.Info("imported dataset", "dataset", d.config.Name, "table", d.config.Table, "rows", segment.Rows(), "skipped", segment.Meta.Skipped, "duration", time.Since(started).Round(time.Millisecond))
		}
		parts = append(parts, catalog.Dataset{Name: d.config.Name, Table: d.config.Table, Source: d.config.Source, Segment: segment})
		infos = append(infos, DatasetInfo{Name: d.config.Name, Table: d.config.Table, Rows: segment.Rows(), Skipped: segment.Meta.Skipped})
	}
	removeUnused(segmentsDir, keep, logger)
	return &Deployment{Manifest: manifest, Catalog: catalog.New(parts), Datasets: infos}, nil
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
		path := d.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(base, path)
		}
		relative, err := filepath.Rel(base, filepath.Clean(path))
		if err != nil || !filepath.IsLocal(relative) {
			return fail("dataset %q path %q escapes the base directory", d.Name, d.Path)
		}
		format, err := ingest.FormatFor(relative, d.Format)
		if err != nil {
			return fail("dataset %q: %v", d.Name, err)
		}
		// Root.Stat refuses symlinks that leave the directory.
		info, err := root.Stat(relative)
		if err != nil {
			return fail("stat dataset %q: %v", d.Name, err)
		}
		if !info.Mode().IsRegular() {
			return fail("dataset %q must be a regular file", d.Name)
		}
		// Ingesting the manifest would publish the flag and answers.
		if os.SameFile(info, manifestInfo) {
			return fail("dataset %q path is the deployment manifest", d.Name)
		}
		signature, err := sign(d, root, relative, format)
		if err != nil {
			return fail("read dataset %q: %v", d.Name, err)
		}
		out = append(out, prepared{config: d, path: relative, format: format, signature: signature})
	}
	return out, root, nil
}

// sign identifies a dataset's configuration and content, so an edited
// file or mapping rebuilds its segment.
func sign(d Dataset, root *os.Root, path, format string) (string, error) {
	input, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer input.Close()
	content := sha256.New()
	size, err := io.Copy(content, input)
	if err != nil {
		return "", err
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
		Size            int64  `json:"size"`
		Content         string `json:"content"`
	}{formatVersion, store.FormatVersion, format, d.Source, d.SourcePath, d.TimestampPath, d.TimestampFormat, d.InvalidTimestamps, size, hex.EncodeToString(content.Sum(nil))})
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
	input, err := root.Open(d.path)
	if err != nil {
		return err
	}
	defer input.Close()
	_, err = ingest.Import(ctx, input, ingest.Mapping{
		Format:                d.format,
		Source:                d.config.Source,
		SourcePath:            d.config.SourcePath,
		TimestampPath:         d.config.TimestampPath,
		TimestampFormat:       d.config.TimestampFormat,
		SkipInvalidTimestamps: d.config.InvalidTimestamps == "skip",
		MaxInputBytes:         maxInput,
	}, tmp)
	if err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(segmentsDir, d.signature))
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
