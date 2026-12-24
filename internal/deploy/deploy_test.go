package deploy

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/engine"
	"github.com/kawijayaa/striem/internal/value"
)

const records = `{"ts":"2026-08-04T08:00:00Z","user":"a","Event":{"Id":4624}}
{"ts":"2026-08-04T09:00:00Z","user":"b","Event":{"Id":4625}}
`

func setup(t *testing.T, manifest string, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, filepath.Join(t.TempDir(), "data")
}

const base = `challengeName: Test
datasets:
  - name: logs
    table: Logs
    path: logs.json
    timestampPath: ts
`

func TestLoadAndQuery(t *testing.T) {
	manifest, data := setup(t, base+`  - name: more
    table: Logs
    path: sub/more.json
    timestampPath: ts
    source: second
`, map[string]string{"logs.json": records, "sub/more.json": records})
	d, err := Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Datasets) != 2 || d.Datasets[0].Rows != 2 {
		t.Fatalf("datasets %+v", d.Datasets)
	}
	r, err := engine.Run(context.Background(), d.Catalog, `logs | summarize count() by Source, id = toint(Event.Id) | sort by Source asc, id asc`, engine.Options{ResultRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Rows) != 4 || r.Rows[2][0] != "second" || r.Rows[3][1] != int64(4625) {
		t.Fatalf("rows %v", r.Rows)
	}
	r, err = engine.Run(context.Background(), d.Catalog, `Events | take 1 | project RawData`, engine.Options{ResultRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := value.JSON(r.Rows[0][0]); got != `{"Event":{"Id":4624},"ts":"2026-08-04T08:00:00Z","user":"a"}` {
		t.Fatalf("RawData %s", got)
	}

	// A second load reuses the segments; a changed file rebuilds one and
	// removes the old one.
	entries, _ := os.ReadDir(filepath.Join(data, "segments"))
	if len(entries) != 2 {
		t.Fatalf("segments: %d", len(entries))
	}
	os.WriteFile(filepath.Join(filepath.Dir(manifest), "logs.json"), []byte(records+records), 0o644)
	d.Close()
	d, err = Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil || d.Datasets[0].Rows != 4 {
		t.Fatalf("reload: %v %+v", err, d)
	}
	entries, _ = os.ReadDir(filepath.Join(data, "segments"))
	if len(entries) != 2 {
		t.Fatalf("segments after change: %d", len(entries))
	}
}

func TestRejects(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.json")
	os.WriteFile(outside, []byte(records), 0o644)
	cases := map[string]struct {
		manifest string
		files    map[string]string
		want     string
	}{
		"escape":        {strings.Replace(base, "logs.json", "../logs.json", 1), nil, "escapes"},
		"absolute":      {strings.Replace(base, "logs.json", outside, 1), nil, "escapes"},
		"manifest":      {strings.Replace(base, "logs.json", "manifest.yaml", 1), nil, "manifest"},
		"events table":  {strings.Replace(base, "table: Logs", "table: events", 1), map[string]string{"logs.json": records}, "Events"},
		"bad table":     {strings.Replace(base, "table: Logs", "table: 'a b'", 1), map[string]string{"logs.json": records}, "identifier"},
		"unknown key":   {base + "    colour: red\n", map[string]string{"logs.json": records}, "colour"},
		"no datasets":   {"challengeName: x\n", nil, "no datasets"},
		"missing file":  {base, nil, "stat dataset"},
		"directory":     {strings.Replace(base, "logs.json", "sub", 1), map[string]string{"sub/x": ""}, "regular file"},
		"flag only":     {"flag: x\n" + base, map[string]string{"logs.json": records}, "flag is set"},
		"no flag":       {"questions:\n  - id: a\n    title: t\n    prompt: p\n    acceptedAnswers: [x]\n" + base, map[string]string{"logs.json": records}, "flag is required"},
		"bad id":        {"flag: f\nquestions:\n  - id: A!\n    title: t\n    prompt: p\n    acceptedAnswers: [x]\n" + base, map[string]string{"logs.json": records}, "id must match"},
		"dup answers":   {"flag: f\nquestions:\n  - id: a\n    title: t\n    prompt: p\n    acceptedAnswers: [x, ' X ']\n" + base, map[string]string{"logs.json": records}, "duplicate"},
		"casing":        {base + "  - name: b\n    table: logs\n    path: logs.json\n", map[string]string{"logs.json": records}, "casing"},
		"bad timestamp": {base, map[string]string{"logs.json": `{"ts":"nope"}`}, "timestamp"},
	}
	for name, c := range cases {
		manifest, data := setup(t, c.manifest, c.files)
		_, err := Load(context.Background(), manifest, Options{DataDir: data})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.want)
		}
	}
}

func TestSymlinkEscape(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.json")
	os.WriteFile(outside, []byte(records), 0o644)
	manifest, data := setup(t, base, nil)
	if err := os.Symlink(outside, filepath.Join(filepath.Dir(manifest), "logs.json")); err != nil {
		t.Skip(err)
	}
	if _, err := Load(context.Background(), manifest, Options{DataDir: data}); err == nil {
		t.Fatal("a symlink out of the manifest directory must be refused")
	}
}

func TestTextSearchFilters(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 9000; i++ {
		b.WriteString(`{"ts":"2026-08-04T08:00:00Z","msg":"noise","d":{"v":1,"a":{"z":[1,{"y":2,"b":3}]}}}` + "\n")
	}
	tricky := []string{
		`{"ts":"2026-08-04T08:00:00Z","msg":"x","d":{"cmd":"\u004dimikatz.exe"}}`,
		`{"ts":"2026-08-04T08:00:00Z","msg":"x","d":{"n":1e3, "f":2.50}}`,
		`{"ts":"2026-08-04T08:00:00Z","msg":"x","d":{"SecretKey":true}}`,
		`{"ts":"2026-08-04T08:00:00Z","msg":"C:\\Tools\\PsExec.exe","port":4444}`,
	}
	for _, r := range tricky {
		b.WriteString(r + "\n")
	}
	manifest, data := setup(t, base, map[string]string{"logs.json": b.String()})
	d, err := Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]int64{
		`Logs | where RawData has "mimikatz" | count`:            1,
		`Logs | where d has "mimikatz.exe" | count`:              1,
		`Logs | where RawData has "1000" | count`:                1,
		`Logs | where RawData has "2.5" | count`:                 1,
		`Logs | where RawData has "secretkey" | count`:           1,
		`Logs | where RawData contains "ecretK" | count`:         1,
		`Logs | where msg has "psexec" | count`:                  1,
		`Logs | where RawData has "4444" | count`:                1,
		`search "mimikatz" | count`:                              1,
		`search "psexec.exe" | count`:                            1,
		`search "4444" | count`:                                  1,
		`Logs | where RawData !has "mimikatz" | count`:           9003,
		`Logs | where RawData has "noise" | count`:               9000,
		`Logs | where tostring(d.cmd) startswith "MIMI" | count`: 1,
		// tostring of stored JSON reads its text; it must equal decoding.
		`Logs | where tostring(RawData) != tostring(pack_array(RawData)[0]) | count`: 0,
		`Logs | where tostring(d) != tostring(pack_array(d)[0]) | count`:             0,
		`Logs | where tostring(RawData) has "mimikatz.exe" | count`:                  1,
	}
	for q, want := range cases {
		r, err := engine.Run(context.Background(), d.Catalog, q, engine.Options{ResultRows: 1})
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got := r.Rows[0][0]; got != want {
			t.Errorf("%s: %v, want %d", q, got, want)
		}
	}
}

func TestDataDirectoryLock(t *testing.T) {
	defer func(wait, retry time.Duration) { lockWait, lockRetry = wait, retry }(lockWait, lockRetry)
	lockWait, lockRetry = 300*time.Millisecond, 10*time.Millisecond
	manifest, data := setup(t, base, map[string]string{"logs.json": records})
	first, err := Load(context.Background(), manifest, Options{DataDir: data, SchemaOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), manifest, Options{DataDir: data, SchemaOnly: true}); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("second server: %v", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { first.Close() })
	lockWait = 10 * time.Second
	second, err := Load(context.Background(), manifest, Options{DataDir: data, SchemaOnly: true})
	if err != nil {
		t.Fatalf("after the first closed: %v", err)
	}
	second.Close()
	// A failed load releases the lock.
	os.WriteFile(filepath.Join(filepath.Dir(manifest), "logs.json"), []byte("nope"), 0o644)
	if _, err := Load(context.Background(), manifest, Options{DataDir: data, SchemaOnly: true}); err == nil {
		t.Fatal("bad data loaded")
	}
	f, err := lockDataDir(context.Background(), data, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestDamagedSegmentIsRebuilt(t *testing.T) {
	manifest, data := setup(t, base, map[string]string{"logs.json": records})
	d, err := Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	path := filepath.Join(d.Segments[0].Dir, "c1.dat")
	content, _ := os.ReadFile(path)
	if err := os.WriteFile(path, make([]byte, len(content)), 0o640); err != nil {
		t.Fatal(err)
	}
	d, err = Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got, _ := os.ReadFile(path); string(got) != string(content) {
		t.Fatalf("not rebuilt: %q, want %q", got, content)
	}
	c, err := OpenCatalog(d.Segments)
	if err != nil {
		t.Fatal(err)
	}
	r, err := engine.Run(context.Background(), c, `Logs | where user == "b" | count`, engine.Options{ResultRows: 1})
	if err != nil || r.Rows[0][0] != int64(1) {
		t.Fatalf("segments opened again: %v %v", r, err)
	}
}

func TestInvalidRecords(t *testing.T) {
	bad := records + `{"ts":"2026-08-04T10:00:00Z","user":"a` + "\t" + `b"}` + "\n"
	manifest, data := setup(t, base, map[string]string{"logs.json": bad})
	_, err := Load(context.Background(), manifest, Options{DataDir: data})
	for _, want := range []string{`"logs"`, "line 3", `"user"`, "invalidRecords: skip"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
	manifest, data = setup(t, base+"    invalidRecords: skip\n", map[string]string{"logs.json": bad})
	for _, pass := range []string{"import", "cached"} {
		var log strings.Builder
		d, err := Load(context.Background(), manifest, Options{DataDir: data, Logger: slog.New(slog.NewTextHandler(&log, nil))})
		if err != nil {
			t.Fatal(err)
		}
		if d.Datasets[0].Rows != 2 || d.Datasets[0].Invalid != 1 || !strings.Contains(log.String(), "level=WARN") {
			t.Errorf("%s: %+v\n%s", pass, d.Datasets, log.String())
		}
		d.Close()
	}
}
