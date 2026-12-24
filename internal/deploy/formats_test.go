package deploy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dataset(settings string) string {
	return "challengeName: Test\ndatasets:\n  - name: logs\n    table: Logs\n" + settings
}

func TestSeveralFiles(t *testing.T) {
	trail := func(name string) string {
		return `{"Records":[{"eventTime":"2024-01-01T00:00:00Z","eventName":"` + name + `"}]}`
	}
	manifest, data := setup(t, dataset("    path: trail/*\n    recordsPath: Records\n    timestampPath: eventTime\n"),
		map[string]string{"trail/a.json": trail("A"), "trail/b.json": trail("B"), "trail/sub/c.json": trail("C")})
	load := func() int {
		t.Helper()
		loaded, err := Load(context.Background(), manifest, Options{DataDir: data})
		if err != nil {
			t.Fatal(err)
		}
		defer loaded.Close()
		return loaded.Datasets[0].Rows
	}
	segment := func() string {
		t.Helper()
		entries, _ := os.ReadDir(filepath.Join(data, "segments"))
		if len(entries) != 1 {
			t.Fatalf("%d segments", len(entries))
		}
		return entries[0].Name()
	}
	if rows := load(); rows != 2 {
		t.Fatalf("%d rows, want the 2 files' and none of the directory's", rows)
	}
	first := segment()
	if load(); segment() != first {
		t.Error("unchanged files were imported again")
	}
	os.WriteFile(filepath.Join(filepath.Dir(manifest), "trail", "d.json"), []byte(trail("D")), 0o644)
	if rows := load(); rows != 3 || segment() == first {
		t.Errorf("a new file: %d rows", rows)
	}

	// A pattern may not reach outside, not even by a link.
	outside := filepath.Join(t.TempDir(), "secret.json")
	os.WriteFile(outside, []byte(trail("secret")), 0o644)
	if err := os.Symlink(outside, filepath.Join(filepath.Dir(manifest), "trail", "e.json")); err != nil {
		t.Skip(err)
	}
	if _, err := Load(context.Background(), manifest, Options{DataDir: data}); err == nil {
		t.Error("a symlink out of the manifest directory must be refused")
	}
}

func TestPathWithWildcardCharacters(t *testing.T) {
	manifest, data := setup(t, dataset("    path: 'log[1].json'\n"), map[string]string{"log[1].json": `{"a":1}`, "log1.json": "broken"})
	loaded, err := Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	loaded.Close()
}

func TestTextLogSettings(t *testing.T) {
	manifest, data := setup(t, dataset(`    path: auth.log*
    pattern: '^(?P<time>\w{3} [ \d]\d [\d:]{8}) (?P<host>\S+) (?P<text>.*)$'
    timestampPath: time
    timestampFormat: Jan _2 15:04:05
    timestampYear: 2024
    timezone: UTC
`), map[string]string{"auth.log": "Jan  2 00:00:00 web b\n", "auth.log.1": "Jan  1 00:00:00 web a\n"})
	loaded, err := Load(context.Background(), manifest, Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if loaded.Datasets[0].Rows != 2 {
		t.Errorf("%d rows", loaded.Datasets[0].Rows)
	}
}

func TestRejectsSettings(t *testing.T) {
	files := map[string]string{"a.json": `{"a":1}`, "a.csv": "a\n1\n", "a.log": "x\n", "sub/x/y": ""}
	for name, c := range map[string]struct{ settings, want string }{
		"no match":            {"    path: '*.evtx'\n", "matches no files"},
		"only directories":    {"    path: 'sub/*'\n", "matches no files"},
		"bad wildcard":        {"    path: '[a'\n", "syntax error"},
		"wildcard manifest":   {"    path: '*.yaml'\n", "deployment manifest"},
		"wildcard escape":     {"    path: '../*'\n", "escapes"},
		"bad pattern":         {"    path: a.log\n    pattern: '('\n", "pattern"},
		"pattern on json":     {"    path: a.json\n    pattern: '(?P<a>.)'\n", "pattern is for format text"},
		"delimiter on json":   {"    path: a.json\n    delimiter: ';'\n", "delimiter is for format csv"},
		"records on csv":      {"    path: a.csv\n    recordsPath: x\n", "recordsPath is for format json"},
		"long delimiter":      {"    path: a.csv\n    delimiter: '||'\n", "delimiter must be"},
		"quote delimiter":     {"    path: a.csv\n    delimiter: '\"'\n", "delimiter must be"},
		"zone":                {"    path: a.log\n    timestampFormat: Jan _2\n    timezone: Mars/Base\n", "IANA"},
		"year without layout": {"    path: a.log\n    timestampYear: 2024\n", "timestampFormat layout"},
	} {
		manifest, data := setup(t, dataset(c.settings), files)
		_, err := Load(context.Background(), manifest, Options{DataDir: data})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.want)
		}
	}
}
