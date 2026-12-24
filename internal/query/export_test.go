package query

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kawijayaa/striem/internal/catalog"
)

func TestExport(t *testing.T) {
	runner := NewRunner(catalog.New(nil), 0)
	path := filepath.Join(t.TempDir(), "out")
	export := func(text, format string) (Response, string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("what was there before, which is longer than the result"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := runner.Run(t.Context(), Request{Query: text, Export: &Export{Path: path, Format: format}})
		out, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return r, string(out)
	}

	const row = `print ['a,b'] = 'say "hi",\nthen go', n = long(9007199254740993), t = datetime(2024-01-02 03:04:05), d = 90m, none = long(null), empty = '', bag = dynamic({"k":[1,"x"]}), yes = true, real = 1.5, pad = ' x'`
	r, text := export(row, "csv")
	if r.Outcome != OK || r.Rows != 1 {
		t.Fatalf("%+v", r)
	}
	records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"a,b", "n", "t", "d", "none", "empty", "bag", "yes", "real", "pad"},
		{"say \"hi\",\nthen go", "9007199254740993", "2024-01-02T03:04:05Z", "01:30:00", "", "", `{"k":[1,"x"]}`, "true", "1.5", " x"},
	}
	if !reflect.DeepEqual(records, want) {
		t.Errorf("got  %q\nwant %q", records, want)
	}

	_, text = export(row, "json")
	if !json.Valid([]byte(text)) || !strings.Contains(text, `"n":9007199254740993,`) || !strings.Contains(text, `"none":null,"empty":"","bag":{"k":[1,"x"]}`) {
		t.Error(text)
	}

	// Every row goes out, not only as many as are shown.
	for format, lines := range map[string]int{"csv": 5001, "json": 5002} {
		r, text = export("range n from 1 to 5000 step 1", format)
		if r.Rows != 5000 || strings.Count(text, "\n") != lines {
			t.Errorf("%s: %+v, %d lines", format, r, strings.Count(text, "\n"))
		}
		if format == "json" && !json.Valid([]byte(text)) {
			t.Error("not JSON")
		}
	}
	if _, text = export("print n = 1 | take 0", "json"); text != "[]\n" {
		t.Errorf("no rows: %q", text)
	}
	if _, text = export("print n = ''", "csv"); text != "n\n\"\"\n" {
		t.Errorf("an empty row: %q", text)
	}
	if r, _ = export("nothing", "csv"); r.Outcome != Invalid {
		t.Errorf("%+v", r)
	}
	if r = runner.Run(t.Context(), Request{Query: "print 1", Export: &Export{Path: path + ".missing", Format: "csv"}}); r.Outcome == OK {
		t.Error("wrote to a file that did not exist")
	}
}
