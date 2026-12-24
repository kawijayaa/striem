package ingest

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/kawijayaa/striem/internal/store"
	"github.com/kawijayaa/striem/internal/value"
)

// cell returns a stored value as text, or "null".
func cell(t *testing.T, s *store.Segment, name string, row int) string {
	t.Helper()
	c := column(s, name)
	if c == nil {
		return "no column"
	}
	v := c.GetAs(row, value.String)
	if v == nil {
		return "null"
	}
	return value.ToString(v)
}

func times(s *store.Segment) []string {
	out := make([]string, s.Rows())
	for i := range out {
		out[i] = strings.TrimSuffix(value.FormatDatetime(value.DatetimeValue(s.Time(i))), "Z")
	}
	return out
}

const syslogPattern = `^(?P<time>\w{3} [ \d]\d [\d:]{8}) (?P<host>\S+) (?P<process>[^\[:]+)(?:\[(?P<pid>\d+)\])?: (?P<text>.*)$`

func TestText(t *testing.T) {
	log := "Jan  1 00:00:05 web sshd[411]: Failed password for \"root\"\r\n\nJan 12 10:00:00 web kernel: up\n"
	mapping := Mapping{Format: FormatText, Pattern: syslogPattern, TimestampPath: "time", TimestampFormat: "Jan _2 15:04:05", TimestampYear: 2024}
	s, _, err := importText(t, []byte(log), mapping)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(times(s), " "); got != "2024-01-01T00:00:05 2024-01-12T10:00:00" {
		t.Error(got)
	}
	for _, c := range []struct {
		name string
		row  int
		want string
	}{
		{"Message", 0, `Jan  1 00:00:05 web sshd[411]: Failed password for "root"`},
		{"process", 0, "sshd"}, {"pid", 0, "411"}, {"pid", 1, "null"}, {"text", 1, "up"},
	} {
		if got := cell(t, s, c.name, c.row); got != c.want {
			t.Errorf("%s %d: %q", c.name, c.row, got)
		}
	}

	// Without a pattern each line is kept whole.
	if s, _, err = importText(t, []byte("one\n  two"), Mapping{Format: FormatText}); err != nil || s.Rows() != 2 || cell(t, s, "Message", 1) != "  two" {
		t.Errorf("no pattern: %v", err)
	}

	// Lines the pattern does not fit follow the policy for invalid records.
	broken := log + "-- MARK --\n"
	if _, _, err := importText(t, []byte(broken), mapping); err == nil || !strings.Contains(err.Error(), "line 4") {
		t.Errorf("unmatched line: %v", err)
	}
	mapping.SkipInvalidRecords = true
	if s, result, err := importText(t, []byte(broken), mapping); err != nil || s.Rows() != 2 || result.Invalid != 1 {
		t.Errorf("skip: %v %+v", err, result)
	}
}

func TestLongLines(t *testing.T) {
	fits := strings.Repeat("x", MaxRecordSize/2)
	long := strings.Repeat("y", MaxRecordSize+1)
	s, result, err := importText(t, []byte(fits+"\n"+long+"\nend"), Mapping{Format: FormatText, SkipInvalidRecords: true})
	if err != nil || s.Rows() != 2 || result.Invalid != 1 {
		t.Fatalf("%v %+v", err, result)
	}
	if len(cell(t, s, "Message", 0)) != len(fits) || cell(t, s, "Message", 1) != "end" {
		t.Error("the lines around a long one changed")
	}
}

func TestCompilePattern(t *testing.T) {
	for _, bad := range []string{`(`, `\w+`, `(?P<Message>.*)`} {
		if _, err := CompilePattern(bad); err == nil {
			t.Errorf("%s: expected an error", bad)
		}
	}
}

func TestTimestampYearAndZone(t *testing.T) {
	read := func(year int, zone string, lines ...string) (string, error) {
		mapping := Mapping{Format: FormatText, Pattern: `^(?P<t>.*)$`, TimestampPath: "t", TimestampFormat: "Jan _2 15:04", TimestampYear: year}
		if zone != "" {
			location, err := time.LoadLocation(zone)
			if err != nil {
				t.Skip(err)
			}
			mapping.Location = location
		}
		s, _, err := importText(t, []byte(strings.Join(lines, "\n")), mapping)
		if err != nil {
			return "", err
		}
		return strings.Join(times(s), " "), nil
	}
	for _, c := range []struct {
		name, zone string
		lines      []string
		want       string
	}{
		{"new year, with a late record", "", []string{"Dec 31 23:59", "Jan  1 00:01", "Dec 31 23:58", "Jan  1 00:02"},
			"2023-12-31T23:59:00 2024-01-01T00:01:00 2023-12-31T23:58:00 2024-01-01T00:02:00"},
		{"a quiet half year", "", []string{"Jan  5 00:00", "Aug 10 00:00"}, "2023-01-05T00:00:00 2023-08-10T00:00:00"},
		{"summer and winter time", "Europe/Berlin", []string{"Jan  1 12:00", "Jul  1 12:00"}, "2023-01-01T11:00:00 2023-07-01T10:00:00"},
	} {
		if got, err := read(2023, c.zone, c.lines...); err != nil || got != c.want {
			t.Errorf("%s: %s %v", c.name, got, err)
		}
	}
	if got, err := read(2024, "", "Feb 29 00:00"); err != nil || got != "2024-02-29T00:00:00" {
		t.Errorf("leap day: %s %v", got, err)
	}
	if _, err := read(2023, "", "Feb 29 00:00"); err == nil || !strings.Contains(err.Error(), "2023") {
		t.Errorf("no such day: %v", err)
	}
	if _, err := read(0, "", "Feb 28 00:00"); err == nil || !strings.Contains(err.Error(), "timestampYear") {
		t.Errorf("no year: %v", err)
	}
}

func TestDelimiters(t *testing.T) {
	for name, c := range map[string]struct {
		input   string
		mapping Mapping
	}{
		"tsv":       {"a\tb\n1\t\"x\ty\"\n", Mapping{Format: FormatTSV}},
		"semicolon": {"a;b\n1;\"x\ty\"\n", Mapping{Format: FormatCSV, Delimiter: ';'}},
	} {
		s, _, err := importText(t, []byte(c.input), c.mapping)
		if err != nil || cell(t, s, "a", 0) != "1" || cell(t, s, "b", 0) != "x\ty" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestZeek(t *testing.T) {
	log := strings.ReplaceAll(`#separator \x09
#set_separator|,
#empty_field|(empty)
#unset_field|-
#path|conn
#open|2024-01-01-00-00-00
#fields|ts|uid|id.orig_h|id.resp_p|duration|local|tunnels|note|ports
#types|time|string|addr|port|interval|bool|set[string]|string|vector[port]
1704067200.250000|C1|10.0.0.1|443|1.5|T|(empty)|a\x09b\\x|80,-
1704067201.000000|C2|10.0.0.2|-|-|F|x,y\x2cz|(empty)|-
#close|2024-01-01-01-00-00
`, "|", "\t")
	for _, format := range []string{FormatZeek, FormatAuto} {
		s, _, err := importText(t, []byte(log), Mapping{Format: format, TimestampPath: "ts"})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(times(s), " "); got != "2024-01-01T00:00:00.2500000 2024-01-01T00:00:01" {
			t.Error(got)
		}
		for _, c := range []struct {
			name string
			row  int
			want string
		}{
			{"id.orig_h", 0, "10.0.0.1"}, {"id.resp_p", 0, "443"}, {"id.resp_p", 1, "null"},
			{"local", 0, "true"}, {"tunnels", 0, "[]"}, {"tunnels", 1, `["x","y,z"]`},
			{"note", 0, "a\tb\\\\x"}, {"note", 1, ""}, {"ports", 0, "[80,null]"},
		} {
			if got := cell(t, s, c.name, c.row); got != c.want {
				t.Errorf("%s %d: %q, want %q", c.name, c.row, got, c.want)
			}
		}
		if kind := column(s, "id.resp_p").Meta.Type(); kind != value.Long {
			t.Errorf("port is %v", kind)
		}
	}
	for name, bad := range map[string]string{
		"no header": "#separator \\x09\na\tb\n", "short record": "#fields\ta\tb\n1\n", "repeated": "#fields\ta\ta\n",
	} {
		if _, _, err := importText(t, []byte(bad), Mapping{Format: FormatZeek}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestW3C(t *testing.T) {
	log := "#Software: Microsoft Internet Information Services 10.0\r\n#Version: 1.0\r\n#Date: 2024-01-01 00:00:00\r\n" +
		"#Fields: date time cs-method cs(User-Agent) sc-status\r\n2024-01-01 00:00:01 GET Mozilla/5.0+(X11) 200\r\n" +
		"#Fields: date time cs-method cs-username note\r\n2024-01-01 00:00:02 POST - \"a \"\"b\"\"\"\r\n"
	s, _, err := importText(t, []byte(log), Mapping{Format: FormatAuto, TimestampPath: W3CTimestamp})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(times(s), " "); got != "2024-01-01T00:00:01 2024-01-01T00:00:02" {
		t.Error(got)
	}
	if cell(t, s, "cs(User-Agent)", 0) != "Mozilla/5.0+(X11)" || cell(t, s, "sc-status", 0) != "200" || cell(t, s, "note", 1) != `a "b"` || cell(t, s, "cs-username", 1) != "no column" {
		t.Error("values")
	}
	// CloudFront separates values by tabs, which may then hold spaces.
	s, _, err = importText(t, []byte("#Version: 1.0\n#Fields: date time x\n2024-01-01\t00:00:01\ta b\n"), Mapping{Format: FormatAuto, TimestampPath: W3CTimestamp})
	if err != nil || cell(t, s, "x", 0) != "a b" {
		t.Errorf("tabs: %v", err)
	}
	for _, bad := range []string{"a b\n", "#Fields: a b\n1\n", "#Fields: a\n\"x\n", "#Fields:\n"} {
		if _, _, err := importText(t, []byte(bad), Mapping{Format: FormatW3C}); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

func TestRecordsPath(t *testing.T) {
	for name, c := range map[string]struct {
		path, input string
		want        int
	}{
		"cloudtrail":   {"Records", `{"Records":[{"a":1},{"a":2}]}`, 2},
		"around it":    {"Records", `{"x":[{"Records":[1]}],"Records":[{"a":[1]}],"y":{"z":[]}}`, 1},
		"nested":       {"data.items", `{"data":{"n":1,"items":[{"a":1}]}}`, 1},
		"one per line": {"records", "{\"records\":[{\"a\":1}]}\n{\"records\":[]}\n{\"records\":null}\n{\"records\":[{\"a\":2}]}", 2},
		"bom":          {"Records", "\ufeff" + `{"Records":[{"a":1}]}`, 1},
	} {
		s, _, err := importText(t, []byte(c.input), Mapping{RecordsPath: c.path})
		if err != nil || s.Rows() != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, input := range map[string]string{
		"missing": `{"a":1}`, "not an array": `{"Records":{"a":1}}`, "an array": `[{"a":1}]`,
		"ends early": `{"Records":[{"a":1},`, "ends after": `{"Records":[{"a":1}]`, "not objects": `{"Records":[1]}`, "text": `hello`,
	} {
		if _, _, err := importText(t, []byte(input), Mapping{RecordsPath: "Records"}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// Damage is never skipped silently, as what follows cannot be read.
	if _, _, err := importText(t, []byte(`{"Records":[{"a":1},`), Mapping{RecordsPath: "Records", SkipInvalidRecords: true}); err == nil {
		t.Error("a truncated file must fail")
	}
	s, result, err := importText(t, []byte(`{"digest":1}{"Records":[{"a":1},2]}`), Mapping{RecordsPath: "Records", SkipInvalidRecords: true})
	if err != nil || s.Rows() != 1 || result.Invalid != 2 {
		t.Errorf("skip: %v %+v", err, result)
	}
}

func TestUTF16(t *testing.T) {
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		for format, text := range map[string]string{FormatCSV: "a,b\r\n1,é😀\r\n", FormatJSON: `{"b":"é😀"}`, FormatText: "é😀"} {
			var input []byte
			for _, unit := range utf16.Encode([]rune("\ufeff" + text)) {
				input = order.AppendUint16(input, unit)
			}
			name := "b"
			if format == FormatText {
				name = MessageColumn
			}
			s, _, err := importText(t, input, Mapping{Format: format})
			if err != nil || cell(t, s, name, 0) != "é😀" {
				t.Errorf("%v %s: %v", order, format, err)
			}
		}
	}
}

func TestSniff(t *testing.T) {
	for input, want := range map[string]string{
		`{"a":1}`: FormatJSON, "\n [ {": FormatJSON, "[]": FormatJSON,
		"[Mon Jan 01 00:00:00 2024] [error] x": FormatText, "[2024-01-01] x": FormatText,
		"Jan  1 00:00:00 host x": FormatText, "": FormatText, "# a comment": FormatText,
		"#separator \\x09\n": FormatZeek, "#Software: x": FormatW3C, "ElfFile\x00\x00": FormatEVTX,
	} {
		if got, err := sniff([]byte(input)); err != nil || got != want {
			t.Errorf("%q: %s %v", input, got, err)
		}
	}
	if _, err := sniff([]byte("PK\x03\x04\x00")); err == nil {
		t.Error("binary data must be refused")
	}
}

func TestImportFiles(t *testing.T) {
	file := func(name, format, text string) File {
		return File{Name: name, Format: format, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }}
	}
	dir := filepath.Join(t.TempDir(), "seg")
	sample := evtxSample(t)
	result, err := ImportFiles(context.Background(), []File{
		file("a", FormatJSON, `{"a":1}`), file("empty", FormatJSON, ""), file("b", FormatCSV, "a\n2\n"),
		file("c", FormatEVTX, string(sample)), file("d", FormatEVTX, string(sample)),
	}, Mapping{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if s.Rows() < 4 || s.Rows()%2 != 0 || result.Meta.Rows != s.Rows() {
		t.Errorf("%d rows", s.Rows())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".evtx-*")); len(left) > 0 {
		t.Errorf("temporary files left: %v", left)
	}
	_, err = ImportFiles(context.Background(), []File{file("good", FormatJSON, `{}`), file("bad", FormatJSON, "x")}, Mapping{}, filepath.Join(t.TempDir(), "seg"))
	if err == nil || !strings.Contains(err.Error(), "bad: record 1") {
		t.Errorf("got %v, want the file named", err)
	}
	missing := File{Name: "gone", Open: func() (io.ReadCloser, error) { return nil, errors.New("gone") }}
	if _, err := ImportFiles(context.Background(), []File{missing}, Mapping{}, filepath.Join(t.TempDir(), "seg")); err == nil {
		t.Error("a file that does not open must fail")
	}
}
