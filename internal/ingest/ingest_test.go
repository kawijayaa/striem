package ingest

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kawijayaa/striem/internal/store"
	"github.com/kawijayaa/striem/internal/value"
)

func importText(t *testing.T, input []byte, mapping Mapping) (*store.Segment, Result, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "seg")
	result, err := Import(context.Background(), bytes.NewReader(input), mapping, dir)
	if err != nil {
		return nil, result, err
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, result, nil
}

func column(s *store.Segment, name string) *store.StoredColumn {
	for _, c := range s.Columns() {
		if c.Meta.Name == name {
			return c
		}
	}
	return nil
}

func TestImportFormats(t *testing.T) {
	ndjson := `{"ts":"2026-08-04T08:00:00Z","user":"a","n":1}
{"ts":"2026-08-04T09:00:00Z","user":"b","n":2,"extra":{"k":"v"}}
`
	array := `[{"ts":"2026-08-04T08:00:00Z","user":"a","n":1},{"ts":"2026-08-04T09:00:00Z","user":"b","n":2,"extra":{"k":"v"}}]`
	csv := "\ufeffts,user,n,extra\n2026-08-04T08:00:00Z,a,1,\n2026-08-04T09:00:00Z,b,2,\"{\"\"k\"\":\"\"v\"\"}\"\n"
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(ndjson))
	zw.Close()
	cases := []struct {
		name   string
		input  []byte
		format string
	}{
		{"ndjson", []byte(ndjson), FormatJSON},
		{"array", []byte(array), FormatJSON},
		{"csv", []byte(csv), FormatCSV},
		{"gzip", gz.Bytes(), FormatJSON},
	}
	for _, c := range cases {
		s, _, err := importText(t, c.input, Mapping{Format: c.format, TimestampPath: "ts", TimestampFormat: "rfc3339"})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if s.Rows() != 2 {
			t.Fatalf("%s: %d rows", c.name, s.Rows())
		}
		if got := value.FormatDatetime(value.DatetimeValue(s.Time(1))); got != "2026-08-04T09:00:00Z" {
			t.Errorf("%s: time %s", c.name, got)
		}
		if v := column(s, "user").GetAs(1, value.String); v != "b" {
			t.Errorf("%s: user %#v", c.name, v)
		}
		// Embedded JSON strings in CSV decode to dynamic values.
		if v := column(s, "extra").GetAs(1, value.Dynamic); value.JSON(v) != `{"k":"v"}` {
			t.Errorf("%s: extra %s", c.name, value.JSON(v))
		}
	}
}

func TestTimestamps(t *testing.T) {
	cases := []struct {
		format, input, want string
	}{
		{"unix", `{"t":1700000000}`, "2023-11-14T22:13:20Z"},
		{"unix_ms", `{"t":1700000000123}`, "2023-11-14T22:13:20.1230000Z"},
		{"2/01/2006 3:04:05 PM", `{"t":"4/08/2026 8:11:00 AM"}`, "2026-08-04T08:11:00Z"},
		{"auto", `{"t":"2026-08-04 08:00:00"}`, "2026-08-04T08:00:00Z"},
		// Auto Unix time by magnitude: seconds, ms (also before 2001), µs, ns.
		{"auto", `{"t":1700000000}`, "2023-11-14T22:13:20Z"},
		{"auto", `{"t":946684800000}`, "2000-01-01T00:00:00Z"},
		{"auto", `{"t":1700000000123456}`, "2023-11-14T22:13:20.1234560Z"},
		{"auto", `{"t":1700000000123456789}`, "2023-11-14T22:13:20.1234567Z"},
		{"auto", `{"t":"1700000000"}`, "2023-11-14T22:13:20Z"},
		// A repeated key keeps its first value, like the stored column.
		{"auto", `{"t":"2024-01-01T00:00:00Z","t":"2025-01-01T00:00:00Z"}`, "2024-01-01T00:00:00Z"},
		{"csv", "t,a\n1700000000,x\n", "2023-11-14T22:13:20Z"},
	}
	for _, c := range cases {
		mapping := Mapping{TimestampPath: "t", TimestampFormat: c.format}
		if c.format == "csv" {
			mapping = Mapping{TimestampPath: "t", Format: FormatCSV}
		}
		s, _, err := importText(t, []byte(c.input), mapping)
		if err != nil {
			t.Fatalf("%s: %v", c.format, err)
		}
		if got := value.FormatDatetime(value.DatetimeValue(s.Time(0))); got != c.want {
			t.Errorf("%s: got %s want %s", c.format, got, c.want)
		}
	}
}

func TestNestedTimestampAndSource(t *testing.T) {
	input := `{"Event":{"System":{"Time":"2026-01-01T00:00:00Z","Host":"h1"}}}
{"Event":{"System":{"Time":"2026-01-02T00:00:00Z"}}}`
	s, _, err := importText(t, []byte(input), Mapping{TimestampPath: "Event.System.Time", SourcePath: "Event.System.Host", Source: "fallback"})
	if err != nil {
		t.Fatal(err)
	}
	src := column(s, SourceColumn)
	if src == nil || src.GetAs(0, value.String) != "h1" || src.GetAs(1, value.String) != "fallback" {
		t.Fatal("source path")
	}
}

func TestInvalidTimestamps(t *testing.T) {
	input := []byte(`{"t":"2026-01-01T00:00:00Z"}` + "\n" + `{"t":"garbage"}` + "\n" + `{}`)
	if _, _, err := importText(t, input, Mapping{TimestampPath: "t"}); err == nil || !strings.Contains(err.Error(), "record 2") {
		t.Fatalf("got %v, want a record 2 error", err)
	}
	s, result, err := importText(t, input, Mapping{TimestampPath: "t", SkipInvalidTimestamps: true})
	if err != nil || s.Rows() != 1 || result.Skipped != 2 {
		t.Fatalf("skip: %v rows=%v skipped=%d", err, s, result.Skipped)
	}
}

func TestRejectsBadInput(t *testing.T) {
	for name, input := range map[string]string{
		"not object":  `[1, 2]`,
		"broken json": `{"a":`,
		"bad csv":     "a,b\n1,2,3\n",
		"after array": `[{"a":1}] [{"a":2}]`,
		"array, line": "[{\"a\":1}]\n{\"a\":2}\n",
	} {
		format := FormatJSON
		if strings.Contains(name, "csv") {
			format = FormatCSV
		}
		if _, _, err := importText(t, []byte(input), Mapping{Format: format}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	big := `{"a":"` + strings.Repeat("x", 100) + `"}`
	if _, _, err := importText(t, []byte(big), Mapping{MaxInputBytes: 50}); err == nil {
		t.Error("input over the limit must fail")
	}
}

func TestFormatFor(t *testing.T) {
	cases := map[string]string{"a.csv": FormatCSV, "a.CSV.gz": FormatCSV, "a.evtx": FormatEVTX, "a.json": FormatJSON, "a.ndjson.gz": FormatJSON}
	for path, want := range cases {
		if got, err := FormatFor(path, ""); err != nil || got != want {
			t.Errorf("%s: %s %v", path, got, err)
		}
	}
	if _, err := FormatFor("a.txt", "xml"); err == nil {
		t.Error("unknown format")
	}
}

func TestSplitPath(t *testing.T) {
	for path, want := range map[string][]string{
		"":                   nil,
		"ts":                 {"ts"},
		"System.TimeCreated": {"System", "TimeCreated"},
		`host\.name`:         {"host.name"},
		`a.b\.c.d`:           {"a", "b.c", "d"},
		`C:\Windows`:         {`C:\Windows`},
	} {
		if got := splitPath(path); !slices.Equal(got, want) {
			t.Errorf("%q: %q", path, got)
		}
	}
}

func TestEVTXEventIDIsANumber(t *testing.T) {
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Skip("go env:", err)
	}
	path := filepath.Join(strings.TrimSpace(string(out)), "www.velocidex.com/golang/evtx@v0.2.0/testdata/Security_1_record.evtx")
	input, err := os.ReadFile(path)
	if err != nil {
		t.Skip("no EVTX test file:", err)
	}
	s, _, err := importText(t, input, Mapping{Format: FormatEVTX, TimestampPath: "Event.System.TimeCreated.SystemTime"})
	if err != nil {
		t.Fatal(err)
	}
	event, _ := column(s, "Event").GetAs(0, value.Dynamic).(value.Bag)
	system, _ := event["System"].(value.Bag)
	if _, ok := system["EventID"].(int64); !ok {
		t.Fatalf("EventID = %#v, want a number", system["EventID"])
	}
}

func TestReservedNamesAndTimestamps(t *testing.T) {
	// A key starting with a NUL cannot set the per-record source.
	s, _, err := importText(t, []byte(`{"\u0000Source":"evil","x":1}`), Mapping{Format: FormatJSON, Source: "def", SourcePath: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if c := column(s, SourceColumn); c == nil || c.GetAs(0, value.Dynamic) == "evil" {
		t.Errorf("source column: %v", c)
	}
	if column(s, "�\x00Source") == nil {
		t.Error("the record's own key is kept, escaped")
	}
	cases := map[string]string{
		`{"t":"20231105"}`:               "2023-11-05T00:00:00Z",
		`{"t":1700000000}`:               "2023-11-14T22:13:20Z",
		`{"t":-9223372036854775808}`:     "",
		`{"t":-90000000000}`:             "",
		`{"t":"0000-06-01T00:00:00Z"}`:   "",
		`{"t":"2016-12-31T23:59:59.5Z"}`: "2016-12-31T23:59:59.5000000Z",
	}
	for input, want := range cases {
		s, _, err := importText(t, []byte(input), Mapping{Format: FormatJSON, TimestampPath: "t"})
		if want == "" {
			if err == nil {
				t.Errorf("%s: imported, want an error", input)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", input, err)
			continue
		}
		if got := value.FormatDatetime(value.DatetimeValue(s.Time(0))); got != want {
			t.Errorf("%s: %s, want %s", input, got, want)
		}
	}
	if _, _, err := importText(t, []byte(`{"t":"0000-06-01T00:00:00Z"}`), Mapping{Format: FormatJSON, TimestampPath: "t", TimestampFormat: "rfc3339"}); err == nil {
		t.Error("rfc3339 accepted year 0")
	}
	if _, _, err := importText(t, []byte(`{"t":1700000000000.5}`), Mapping{Format: FormatJSON, TimestampPath: "t", TimestampFormat: "unix_ms"}); err != nil {
		t.Errorf("unix_ms fraction: %v", err)
	}
}
