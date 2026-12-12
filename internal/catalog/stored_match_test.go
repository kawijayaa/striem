package catalog

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/kawijayaa/striem/internal/engine"
	"github.com/kawijayaa/striem/internal/value"
)

// Store prefilters skip rows without decoding them, so they must never
// rule out a row the full match would accept.
func TestStoredMatchesAgreeWithPlainMatches(t *testing.T) {
	seg := segment(t,
		map[string]any{"a": "İstanbul", "r": math.Inf(1), "o": value.Bag{"p": `C:\Windows\System32`, "c": "whoami\npowershell -enc"}},
		map[string]any{"a": "\u212Aelvin", "r": 2.5, "o": value.Bag{"p": "x"}},
		map[string]any{"a": "foo—bar café naïve", "r": 1.0, "o": value.Bag{"p": "foo—bar", "q": []any{"日本語—テスト"}}},
	)
	c := New([]Dataset{{Name: "d", Table: "T", Source: "s", Segment: seg}})
	count := func(q string) int64 {
		t.Helper()
		r, err := engine.Run(context.Background(), c, q, engine.Options{})
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return r.Table.Vectors[0].Get(0).(int64)
	}
	for _, f := range []string{
		`a contains_cs "İstanbul"`, `a has_cs "İstanbul"`, `a startswith "İst"`, `a has "İstanbul"`,
		`a startswith "\u212Aelvin"`, `a contains_cs "\u212Aelvin"`,
		`r contains "infinity"`, `RawData contains "infinity"`,
		`a has "foo"`, `a has "bar"`, `a has "café"`, `a has "caf"`, `a has "naïve"`, `o has "foo"`, `o has "日本語"`, `RawData has "テスト"`,
		`RawData !startswith "a"`, `RawData startswith "x"`, `RawData endswith "}"`,
		`o has "powershell"`, `o contains @"C:\Windows"`, `o !contains @"C:\Windows"`, `RawData has "powershell"`,
	} {
		stored := count("T | where " + f + " | count")
		plain := count("T | extend RawData = parse_json(tostring(RawData)), a = tostring(a), r = toreal(r), o = parse_json(tostring(o)) | where " + f + " | count")
		if stored != plain {
			t.Errorf("%s: stored %d rows, plain %d", f, stored, plain)
		}
	}
	for _, f := range []string{`o has "powershell"`, `o contains @"C:\Windows"`, `RawData has "テスト"`, `a has "foo"`} {
		if n := count("T | where " + f + " | count"); n != 1 {
			t.Errorf("%s: %d rows, want 1", f, n)
		}
	}
	if n := count(`search "Infinity" | count`); n != 1 {
		t.Errorf("search Infinity: %d rows", n)
	}
}

// A record's own AdditionalFields is an ordinary field, apart from the
// bag that holds keys past the column limit.
func TestRecordAdditionalFieldsIsKept(t *testing.T) {
	wide := map[string]any{"AdditionalFields": value.Bag{"orig": int64(1)}}
	for i := 0; i < 515; i++ {
		wide[fmt.Sprintf("k%03d", i)] = int64(i)
	}
	seg := segment(t, map[string]any{"AdditionalFields": value.Bag{"x": int64(1), "y": "z"}, "y": int64(2)}, wide)
	c := New([]Dataset{{Name: "d", Table: "T", Source: "s", Segment: seg}})
	r, err := engine.Run(context.Background(), c, `T | project a = tostring(RawData.AdditionalFields), y = RawData.y, n = array_length(bag_keys(RawData))`, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Table.Vectors[0].Get(0); got != `{"x":1,"y":"z"}` {
		t.Errorf("row 0 AdditionalFields = %v", got)
	}
	if got := r.Table.Vectors[1].Get(0); got != int64(2) {
		t.Errorf("row 0 y = %v", got)
	}
	if got := r.Table.Vectors[0].Get(1); got != `{"orig":1}` {
		t.Errorf("row 1 AdditionalFields = %v", got)
	}
	if got := r.Table.Vectors[2].Get(1); got != int64(516) {
		t.Errorf("row 1 has %v keys, want 516", got)
	}
}
