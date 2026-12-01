package deployment

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/database"
	"github.com/kawijayaa/striem/internal/kql"
)

func TestLoadUsesRelativePathsAndReplacesDataset(t *testing.T) {
	directory := t.TempDir()
	eventsPath := filepath.Join(directory, "events.ndjson")
	manifestPath := filepath.Join(directory, "datasets.yaml")
	if err := os.WriteFile(eventsPath, []byte(`{"ts":"2024-01-01T00:00:00Z","host":"pc-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `challengeName: Operation Northstar
flag: flag{northstar}
submissionCooldown: 2s
questions:
  - id: source-ip
    title: Identify the source
    prompt: Which source IP generated the alert?
    acceptedAnswers:
      - 192.0.2.1
datasets:
  - name: challenge
    table: Challenge
    path: events.ndjson
    source: fixture
    timestampPath: ts
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	challengeName, err := ReadChallengeName(manifestPath)
	if err != nil || challengeName != "Operation Northstar" {
		t.Fatalf("pre-ingestion challenge name = %q, %v", challengeName, err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	first, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO datasets(name,source,timestamp_path,event_count,created_at) VALUES('stale','old','ts',0,'2024-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	second, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if first[0].ID != second[0].ID {
		t.Fatalf("unchanged dataset was reimported: first ID %d, second ID %d", first[0].ID, second[0].ID)
	}
	var datasets, events int
	store.DB().QueryRow("SELECT COUNT(*) FROM datasets").Scan(&datasets)
	store.DB().QueryRow("SELECT COUNT(*) FROM events").Scan(&events)
	if datasets != 1 || events != 1 {
		t.Fatalf("reload produced %d datasets and %d events, want one of each", datasets, events)
	}
	challengeName, err = store.ChallengeName(t.Context())
	if err != nil || challengeName != "Operation Northstar" {
		t.Fatalf("challenge name = %q, %v", challengeName, err)
	}
	challenge, err := store.ChallengeState(t.Context())
	if err != nil || challenge.Total != 1 || challenge.Questions[0].ID != "source-ip" {
		t.Fatalf("challenge state = %#v, %v", challenge, err)
	}
}

func TestLoadReimportsChangedDataset(t *testing.T) {
	directory := t.TempDir()
	eventsPath := filepath.Join(directory, "events.ndjson")
	manifestPath := filepath.Join(directory, "datasets.yaml")
	if err := os.WriteFile(eventsPath, []byte(`{"ts":"2024-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `datasets:
  - name: challenge
    table: Challenge
    path: events.ndjson
    source: fixture
    timestampPath: ts
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(eventsPath, []byte("{\"ts\":\"2024-01-01T00:00:00Z\"}\n{\"ts\":\"2024-01-01T00:01:00Z\"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Signature == second[0].Signature || second[0].EventCount != 2 {
		t.Fatalf("changed dataset was not replaced: first=%#v second=%#v", first[0], second[0])
	}
}

// An edit that keeps the file's size and modification time, as images with
// reproducible timestamps produce, is still detected and re-imported.
func TestLoadReimportsSameSizeEditWithSameModificationTime(t *testing.T) {
	directory := t.TempDir()
	eventsPath := filepath.Join(directory, "events.ndjson")
	manifestPath := filepath.Join(directory, "datasets.yaml")
	stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	write := func(host string) {
		t.Helper()
		if err := os.WriteFile(eventsPath, []byte(`{"ts":"2024-01-01T00:00:00Z","host":"`+host+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(eventsPath, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	write("pc-1")
	if err := os.WriteFile(manifestPath, []byte("datasets:\n  - name: challenge\n    table: Challenge\n    path: events.ndjson\n    source: fixture\n    timestampPath: ts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	write("pc-2")
	second, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Signature == second[0].Signature {
		t.Fatal("same-size edit with the same modification time was not detected")
	}
	var host string
	if err := store.DB().QueryRow(`SELECT json_extract(raw_data, '$.host') FROM events`).Scan(&host); err != nil || host != "pc-2" {
		t.Fatalf("host = %q, %v; want the edited value", host, err)
	}
}

// A table named "events" in any casing would be hidden behind the Events
// union, so it is refused before anything is imported.
func TestLoadRejectsTablesNamedEvents(t *testing.T) {
	for _, table := range []string{"Events", "events", "EVENTS"} {
		directory := t.TempDir()
		if err := os.WriteFile(filepath.Join(directory, "events.ndjson"), []byte(`{"ts":"2024-01-01T00:00:00Z"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(directory, "datasets.yaml")
		if err := os.WriteFile(manifestPath, []byte("datasets:\n  - name: challenge\n    table: "+table+"\n    path: events.ndjson\n    source: fixture\n    timestampPath: ts\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := database.Open(filepath.Join(directory, "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Load(t.Context(), store, manifestPath)
		store.Close()
		if err == nil || !strings.Contains(err.Error(), "other than Events") {
			t.Errorf("table %q: err = %v", table, err)
		}
	}
}

func TestLoadDetectsCSVAndGzip(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		name := "csv"
		if compressed {
			name = "csv gzip"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			fileName := "events.csv"
			content := []byte("ts,host\n2024-01-01T00:00:00Z,pc-1\n")
			if compressed {
				fileName += ".gz"
				var buffer bytes.Buffer
				writer := gzip.NewWriter(&buffer)
				if _, err := writer.Write(content); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				content = buffer.Bytes()
			}
			if err := os.WriteFile(filepath.Join(directory, fileName), content, 0o600); err != nil {
				t.Fatal(err)
			}
			manifest := `datasets:
  - name: csv
    table: CSV
    path: PLACEHOLDER
    source: fixture
    timestampPath: ts
`
			manifest = strings.Replace(manifest, "PLACEHOLDER", fileName, 1)
			manifestPath := filepath.Join(directory, "datasets.yaml")
			if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			store, err := database.Open(filepath.Join(directory, "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			loaded, err := Load(t.Context(), store, manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			if len(loaded) != 1 || loaded[0].EventCount != 1 {
				t.Fatalf("loaded datasets = %#v", loaded)
			}
		})
	}
}

func TestLoadRejectsUnsupportedFormat(t *testing.T) {
	directory := t.TempDir()
	manifestPath := filepath.Join(directory, "datasets.yaml")
	manifest := `datasets:
  - name: bad
    table: Bad
    path: events.tsv
    format: tsv
    source: fixture
    timestampPath: ts
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := Load(t.Context(), store, manifestPath); err == nil || !strings.Contains(err.Error(), "unsupported format") {
		t.Fatalf("Load() error = %v, want unsupported format", err)
	}
	var indexes int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_events_time'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 1 {
		t.Fatal("event indexes were not restored after failed deployment")
	}
}

func TestDatasetFormatDetectsEVTX(t *testing.T) {
	for _, test := range []struct {
		path       string
		configured string
		want       string
	}{
		{path: "security.evtx", want: "evtx"},
		{path: "security.EVTX", configured: "auto", want: "evtx"},
		{path: "security.evtx.gz", want: "evtx"},
		{path: "security.EVTX.GZ", want: "evtx"},
		{path: "security.bin", configured: "EVTX", want: "evtx"},
	} {
		t.Run(test.path+test.configured, func(t *testing.T) {
			got, err := datasetFormat(test.path, test.configured)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("datasetFormat(%q, %q) = %q, want %q", test.path, test.configured, got, test.want)
			}
		})
	}
}

func TestLoadCombinesDatasetsInSharedTable(t *testing.T) {
	directory := t.TempDir()
	manifestPath := filepath.Join(directory, "datasets.yaml")
	if err := os.WriteFile(filepath.Join(directory, "one.json"), []byte(`{"ts":"2024-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "two.json"), []byte(`{"ts":"2024-01-02T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `datasets:
  - name: one
    table: Shared
    path: one.json
    source: one
    timestampPath: ts
  - name: two
    table: Shared
    path: two.json
    source: two
    timestampPath: ts
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 2 || loaded[0].Table != "Shared" || loaded[1].Table != "Shared" {
		t.Fatalf("loaded datasets = %#v", loaded)
	}
	compiled, err := kql.Compile(`Shared | project Source | order by Source asc`, time.Now(), kql.TableCatalog{
		"Shared": {IDs: []int64{loaded[0].ID, loaded[1].ID}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().QueryContext(t.Context(), compiled.SQL, compiled.Args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sources []string
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, source)
	}
	if strings.Join(sources, ",") != "one,two" {
		t.Fatalf("shared table sources = %v, want [one two]", sources)
	}
}

func TestLoadRejectsInvalidQuestions(t *testing.T) {
	directory := t.TempDir()
	manifestPath := filepath.Join(directory, "datasets.yaml")
	manifest := `questions:
  - id: source-ip
    title: Source
    prompt: Which source?
    acceptedAnswers: [192.0.2.1]
datasets:
  - name: one
    table: One
    path: one.json
    source: one
    timestampPath: ts
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := Load(t.Context(), store, manifestPath); err == nil || !strings.Contains(err.Error(), "flag is required") {
		t.Fatalf("Load() error = %v, want required flag", err)
	}
}

func TestValidateChallengeAllowsNormalWorkspaceWithoutQuestions(t *testing.T) {
	challenge, err := validateChallenge(Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if challenge.Flag != "" || len(challenge.Questions) != 0 {
		t.Fatalf("challenge = %#v, want an empty optional challenge", challenge)
	}
}

// A flag without questions could never be revealed, so it is refused.
func TestValidateChallengeRejectsFlagWithoutQuestions(t *testing.T) {
	if _, err := validateChallenge(Manifest{Flag: "flag{x}"}); err == nil {
		t.Fatal("a flag without questions was accepted")
	}
}

func TestLoadUnionsIndexedPathsAndQueryUsesExpressionIndex(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "one.json"), []byte(`{"ts":"2024-01-01T00:00:00Z","src_ip":"198.51.100.77","alert":{"signature_id":42}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "two.json"), []byte(`{"ts":"2024-01-01T00:00:00Z","dest_ip":"192.0.2.4"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `datasets:
  - name: one
    table: One
    path: one.json
    source: fixture
    timestampPath: ts
    indexedPaths: [src_ip, alert.signature_id]
  - name: two
    table: Two
    path: two.json
    source: fixture
    timestampPath: ts
    indexedPaths: [dest_ip, src_ip]
`
	manifestPath := filepath.Join(directory, "datasets.yaml")
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err := Load(t.Context(), store, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var indexCount int
	if err := store.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name GLOB 'idx_events_json_*'`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 3 {
		t.Fatalf("expression index count = %d, want 3", indexCount)
	}

	compiled, err := kql.Compile(`One | where src_ip == "198.51.100.77" | project RawData`, time.Now(), kql.TableCatalog{"One": {ID: loaded[0].ID, Fields: []kql.Field{{Name: "src_ip", Type: "string"}}}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+compiled.SQL, compiled.Args...)
	if err != nil {
		t.Fatalf("explain query: %v\nSQL: %s", err, compiled.SQL)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "\n")
	if !strings.Contains(joined, "USING INDEX idx_events_json_2") {
		t.Fatalf("query plan does not use src_ip expression index:\n%s\nSQL: %s", joined, compiled.SQL)
	}
	if strings.Contains(joined, "SCAN events") {
		t.Fatalf("query plan scans events:\n%s", joined)
	}
}

func TestLoadRejectsInvalidIndexedPathBeforeImport(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "events.json"), []byte(`{"ts":"2024-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(directory, "datasets.yaml")
	manifest := `datasets:
  - name: invalid
    table: Invalid
    path: events.json
    source: fixture
    timestampPath: ts
    indexedPaths: [alert.signature-id]
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := Load(t.Context(), store, manifestPath); err == nil || !strings.Contains(err.Error(), "not a KQL identifier") {
		t.Fatalf("Load() error = %v, want indexed path validation", err)
	}
	var datasets int
	if err := store.DB().QueryRow(`SELECT count(*) FROM datasets`).Scan(&datasets); err != nil {
		t.Fatal(err)
	}
	if datasets != 0 {
		t.Fatalf("datasets imported before validation = %d", datasets)
	}
}

func TestLoadConfinesDatasetPaths(t *testing.T) {
	for _, kind := range []string{"outside symlink", "outside directory symlink", "directory", "inside symlink"} {
		t.Run(kind, func(t *testing.T) {
			directory := t.TempDir()
			outside := t.TempDir()
			data := []byte(`{"ts":"2024-01-01T00:00:00Z"}`)
			for _, base := range []string{directory, outside} {
				if err := os.WriteFile(filepath.Join(base, "events.ndjson"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path := "link.ndjson"
			switch kind {
			case "outside symlink":
				if err := os.Symlink(filepath.Join(outside, "events.ndjson"), filepath.Join(directory, path)); err != nil {
					t.Fatal(err)
				}
			case "outside directory symlink":
				if err := os.Symlink(outside, filepath.Join(directory, "linked")); err != nil {
					t.Fatal(err)
				}
				path = "linked/events.ndjson"
			case "directory":
				path = "."
			case "inside symlink":
				if err := os.Symlink("events.ndjson", filepath.Join(directory, path)); err != nil {
					t.Fatal(err)
				}
			}
			manifestPath := filepath.Join(directory, "datasets.yaml")
			manifest := "datasets:\n  - name: test\n    table: Test\n    path: " + path + "\n    source: fixture\n    timestampPath: ts\n"
			if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			store, err := database.Open(filepath.Join(directory, "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			loaded, err := Load(t.Context(), store, manifestPath)
			if kind == "inside symlink" {
				if err != nil || len(loaded) != 1 || loaded[0].EventCount != 1 {
					t.Fatalf("internal symlink: loaded=%v, err=%v", loaded, err)
				}
			} else if err == nil {
				t.Fatal("expected unsafe dataset path to be rejected")
			}
		})
	}
}

// A dataset cannot ingest the manifest, directly or through a link, since
// that would make the flag and accepted answers queryable.
func TestLoadRejectsManifestAsDataset(t *testing.T) {
	for _, path := range []string{"challenge.yaml", "./challenge.yaml", "manifest-link.csv"} {
		t.Run(path, func(t *testing.T) {
			directory := t.TempDir()
			manifestPath := filepath.Join(directory, "challenge.yaml")
			manifest := "flag: striem{secret}\nquestions:\n  - id: q\n    title: T\n    prompt: P\n    acceptedAnswers: [secret]\n" +
				"datasets:\n  - name: test\n    table: Test\n    path: " + path + "\n    format: csv\n    source: fixture\n    timestampPath: ts\n"
			if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("challenge.yaml", filepath.Join(directory, "manifest-link.csv")); err != nil {
				t.Fatal(err)
			}
			store, err := database.Open(filepath.Join(directory, "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := Load(t.Context(), store, manifestPath); err == nil || !strings.Contains(err.Error(), "is the deployment manifest") {
				t.Fatalf("Load error = %v, want the manifest to be rejected", err)
			}
		})
	}
}

func TestChallengeLimitsCountUnicodeCharacters(t *testing.T) {
	manifest := Manifest{Flag: strings.Repeat("界", 512), Questions: []Question{{ID: "unicode", Title: strings.Repeat("界", 120), Prompt: strings.Repeat("界", 8192), AcceptedAnswers: []string{strings.Repeat("界", 512)}}}}
	if _, err := validateChallenge(manifest); err != nil {
		t.Fatalf("valid Unicode challenge rejected: %v", err)
	}
	manifest.Questions[0].AcceptedAnswers[0] += "界"
	if _, err := validateChallenge(manifest); err == nil {
		t.Fatal("513 character answer accepted")
	}
}

func TestValidateChallengeMaxSubmissionCooldown(t *testing.T) {
	question := Question{ID: "q", Title: "T", Prompt: "P", AcceptedAnswers: []string{"a"}}
	defaults, err := validateChallenge(Manifest{Flag: "f", Questions: []Question{question}})
	if err != nil || defaults.Cooldown != 3*time.Second || defaults.MaxCooldown != 2*time.Minute {
		t.Fatalf("default cooldowns = %v..%v, %v", defaults.Cooldown, defaults.MaxCooldown, err)
	}
	configured, err := validateChallenge(Manifest{Flag: "f", SubmissionCooldown: "5s", MaxSubmissionCooldown: "10m", Questions: []Question{question}})
	if err != nil || configured.MaxCooldown != 10*time.Minute {
		t.Fatalf("configured cap = %v, %v", configured.MaxCooldown, err)
	}
	for _, value := range []string{"2s", "2h", "soon"} {
		if _, err := validateChallenge(Manifest{Flag: "f", SubmissionCooldown: "5s", MaxSubmissionCooldown: value, Questions: []Question{question}}); err == nil {
			t.Errorf("maxSubmissionCooldown %q was accepted", value)
		}
	}
}

func TestLoadRejectsUnknownInvalidTimestampsMode(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "events.ndjson"), []byte(`{"ts":"2024-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(directory, "datasets.yaml")
	if err := os.WriteFile(manifestPath, []byte("datasets:\n  - name: challenge\n    table: Challenge\n    path: events.ndjson\n    source: fixture\n    timestampPath: ts\n    invalidTimestamps: ignore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(directory, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := Load(t.Context(), store, manifestPath); err == nil || !strings.Contains(err.Error(), "invalidTimestamps must be fail or skip") {
		t.Fatalf("err = %v", err)
	}
}
