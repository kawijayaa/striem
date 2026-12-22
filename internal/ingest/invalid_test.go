package ingest

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/value"
)

func TestInvalidJSONRecords(t *testing.T) {
	big := strings.Repeat("x", MaxRecordSize)
	cases := []struct {
		name, input string
		rows, lost  int
		want        string // in the error without skipping
	}{
		{"raw tab", "{\"a\":\"x\ty\",\"n\":1}\n{\"n\":2}\n", 1, 1, "line 1"},
		{"bad escape", `{"n":1}` + "\n" + `{"a":"C:\Users\x"}` + "\n", 1, 1, "line 2"},
		{"NaN", `{"a":NaN}` + "\n" + `{"n":1}`, 1, 1, `"a"`},
		{"leading zero", `{"a":01}`, 0, 1, `"a"`},
		{"nested literal", `{"d":{"a":tru}}` + "\n" + `{"d":{"a":true}}`, 1, 1, `"d"`},
		{"nested tab", "{\"d\":{\"a\":\"x\ty\"}}\n", 0, 1, `"d"`},
		{"missing value", `{"a":,"b":1}`, 0, 1, "record 1"},
		{"trailing comma", `{"a":1,}`, 0, 1, "record 1"},
		{"open string", `{"a":"x` + "\n" + `{"n":1}` + "\n", 1, 1, "line 1"},
		{"open brace", `{"a":1` + "\n" + `{"n":1}` + "\n" + `{"n":2}` + "\n", 2, 1, "line 1"},
		{"open array", `{"a":[` + "\n" + `{"n":1}` + "\n" + `{"n":2}`, 2, 1, "line 1"},
		{"text lines", "hello\nworld\n  {\"n\":1}\n", 1, 2, "not a JSON object"},
		{"cut off", `{"n":1}` + "\n" + `{"n":2,"a`, 1, 1, "line 2"},
		{"pretty, broken", "{\n  \"a\": [\n    {\"x\": 1}\n    {\"x\": 2}\n  ]\n}\n{\n  \"n\": 1\n}\n", 1, 1, "line 1"},
		{"too large", `{"a":"` + big + `"}` + "\n" + `{"n":1}` + "\n", 1, 1, "4 MiB"},
		{"element", "[{\"a\":\"x\ty\"},\n{\"n\":1}, 7]", 1, 2, "record 1"},
	}
	for _, c := range cases {
		if _, _, err := importText(t, []byte(c.input), Mapping{}); err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "invalidRecords") {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
		s, result, err := importText(t, []byte(c.input), Mapping{SkipInvalidRecords: true})
		if err != nil {
			t.Errorf("%s: skipping: %v", c.name, err)
			continue
		}
		if s.Rows() != c.rows || result.Invalid != c.lost || s.Meta.Invalid != c.lost {
			t.Errorf("%s: %d rows and %d invalid, want %d and %d", c.name, s.Rows(), result.Invalid, c.rows, c.lost)
		}
	}
	// A damaged array has no line to resume from.
	for _, input := range []string{`[{"a":1},{"b":[}]`, `[{"a":1}`, `[{"a":1} {"b":1}]`, `[{"a":1},]`, `[{"a":1}] x`} {
		if _, _, err := importText(t, []byte(input), Mapping{SkipInvalidRecords: true}); err == nil {
			t.Errorf("%s: imported", input)
		}
	}
}

func TestJSONLayouts(t *testing.T) {
	for name, input := range map[string]string{
		"pretty":       "{\n  \"a\": [1,\n {\"b\": \"}\\\"{\"}],\n\"n\": 1\n}\n\n{\"n\":2}",
		"one line":     `{"n":1}{"n":2} `,
		"pretty array": "\ufeff [\n  {\n \"n\": 1 },\n  {\"n\": 2}\n]\n",
		"CRLF":         "{\"n\":1}\r\n{\"n\":2}\r\n",
		"long line":    strings.Repeat(" ", 100000) + `{"n":1,"a":"` + strings.Repeat(`\"`, 100000) + `"}{"n":2}`,
	} {
		s, _, err := importText(t, []byte(input), Mapping{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if s.Rows() != 2 || column(s, "n").GetAs(1, value.Long) != int64(2) {
			t.Errorf("%s: %d rows", name, s.Rows())
		}
	}
	if s, _, err := importText(t, []byte("[]"), Mapping{}); err != nil || s.Rows() != 0 {
		t.Errorf("empty array: %v", err)
	}
}

// A record of many short lines, and a line of many records, take time in
// proportion to their size.
func TestJSONSplittingIsLinear(t *testing.T) {
	pretty := []byte("{\"a\":[1" + strings.Repeat("\n,1", 1<<20) + "]}\n")
	line := bytes.Repeat([]byte(`{"n":1}`), 1<<19)
	started := time.Now()
	for _, input := range [][]byte{pretty, line} {
		if _, _, err := importText(t, input, Mapping{}); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Errorf("took %v", elapsed)
	}
}

func TestInvalidCSVRecords(t *testing.T) {
	input := "a,b\n1,2\n1,2,3\n4,5\n\"x\"y,6\n7,8\n"
	if _, _, err := importText(t, []byte(input), Mapping{Format: FormatCSV}); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("got %v, want an error on line 3", err)
	}
	s, result, err := importText(t, []byte(input), Mapping{Format: FormatCSV, SkipInvalidRecords: true})
	if err != nil || s.Rows()+result.Invalid < 5 || result.Invalid < 2 {
		t.Fatalf("%v: %v invalid", err, result.Invalid)
	}
}

func evtxSample(t *testing.T) []byte {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Skip("go env:", err)
	}
	input, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "www.velocidex.com/golang/evtx@v0.2.0/testdata/Security.evtx"))
	if err != nil {
		t.Skip("no EVTX test file:", err)
	}
	return input
}

func TestDamagedEVTX(t *testing.T) {
	sample := evtxSample(t)
	mapping := Mapping{Format: FormatEVTX, TimestampPath: "Event.System.TimeCreated.SystemTime"}
	s, _, err := importText(t, sample, mapping)
	if err != nil {
		t.Fatal(err)
	}
	total := s.Rows()
	if total != 739 {
		t.Fatalf("%d events in the intact file", total)
	}
	const chunk = evtxHeaderBlock + 65536 // the second one
	record := func(data []byte, n int) int {
		at := chunk + 512
		for range n {
			at += int(binary.LittleEndian.Uint32(data[at+4:]))
		}
		return at
	}
	cases := []struct {
		name   string
		damage func(data []byte) []byte
		// loss is the most events that may go missing.
		loss int
	}{
		{"chunk magic", func(d []byte) []byte { d[chunk] ^= 1; return d }, 0},
		{"chunk header", func(d []byte) []byte { d[chunk+50] ^= 1; return d }, 0},
		{"record header", func(d []byte) []byte { clear(d[record(d, 20):][:24]); return d }, 0},
		{"record", func(d []byte) []byte { at := record(d, 20); clear(d[at:record(d, 21)]); return d }, 1},
		// Later records use the templates the first ones define.
		{"first record", func(d []byte) []byte { clear(d[chunk+512 : record(d, 1)]); return d }, 100},
		{"record text", func(d []byte) []byte { d[record(d, 21)-20] ^= 1; return d }, 0},
		{"whole chunk", func(d []byte) []byte { clear(d[chunk : chunk+65536]); return d }, 100},
		{"cut off", func(d []byte) []byte { return d[:chunk+30000] }, total},
		{"file header", func(d []byte) []byte { d[0] = 0; return d }, 0},
	}
	for _, c := range cases {
		data := c.damage(bytes.Clone(sample))
		if _, _, err := importText(t, data, mapping); err == nil || !strings.Contains(err.Error(), "invalidRecords") {
			t.Errorf("%s: error %v", c.name, err)
		}
		skip := mapping
		skip.SkipInvalidRecords = true
		s, result, err := importText(t, data, skip)
		if err != nil {
			t.Errorf("%s: skipping: %v", c.name, err)
			continue
		}
		missing := total - s.Rows()
		t.Logf("%s: %d missing, %d counted", c.name, missing, result.Invalid)
		// The sample was copied from a live system, so its header counts
		// too few chunks and a cut-off copy cannot tell all it lost.
		if missing < 0 || missing > c.loss || result.Invalid == 0 || c.name != "cut off" && result.Invalid < missing {
			t.Errorf("%s: %d events missing, %d counted", c.name, missing, result.Invalid)
		}
	}
	if _, _, err := importText(t, []byte("not an event log"), Mapping{Format: FormatEVTX, SkipInvalidRecords: true}); err == nil {
		t.Error("a file that is not EVTX must fail")
	}
}
