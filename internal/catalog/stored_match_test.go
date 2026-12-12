package catalog

import (
	"context"
	"math"
	"testing"

	"github.com/kawijayaa/striem/internal/engine"
)

// Store prefilters skip rows without decoding them, so they must never
// rule out a row the full match would accept.
func TestStoredMatchesAgreeWithPlainMatches(t *testing.T) {
	seg := segment(t,
		map[string]any{"a": "İstanbul", "r": math.Inf(1), "o": map[string]any{"p": `C:\Windows\System32`, "c": "whoami\npowershell -enc"}},
		map[string]any{"a": "\u212Aelvin", "r": 2.5, "o": map[string]any{"p": "x"}},
		map[string]any{"a": "foo—bar café naïve", "r": 1.0, "o": map[string]any{"p": "foo—bar", "q": []any{"日本語—テスト"}}},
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
	if n := count(`search "Infinity" | count`); n != 1 {
		t.Errorf("search Infinity: %d rows", n)
	}
}
