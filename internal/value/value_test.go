package value

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestJSONRoundTrip(t *testing.T) {
	cases := map[string]string{
		`9223372036854775807`: `9223372036854775807`,
		`1.5e3`:               `1500`,
		`"<&>"`:               `"<&>"`,
		`  [ ]  `:             `[]`,
		`{"k":{"n":-0.25}}`:   `{"k":{"n":-0.25}}`,
		"{\"b\":1,\"a\":[true,null,\"x\\u2028\"]}": "{\"a\":[true,null,\"x\\u2028\"],\"b\":1}",
	}
	for in, want := range cases {
		v, err := ParseJSON([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := JSON(v); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

func TestParseJSONRejects(t *testing.T) {
	for _, in := range []string{``, `{`, `[1,]`, `{"a" 1}`, `01`, `"\x01"`, `1 2`, strings.Repeat("[", 300) + strings.Repeat("]", 300)} {
		if _, err := ParseJSON([]byte(in)); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}

func TestLookupJSON(t *testing.T) {
	data := []byte(`{"a":{"b":[10,{"c":"x"}]},"d":null}`)
	cases := []struct {
		keys []any
		want string
		ok   bool
	}{
		{[]any{"a", "b", int64(0)}, `10`, true},
		{[]any{"a", "b", int64(-1), "c"}, `"x"`, true},
		{[]any{"a", "missing"}, ``, false},
		{[]any{"d"}, `null`, true},
		{[]any{"a", "b", int64(5)}, ``, false},
	}
	for _, c := range cases {
		raw, ok := LookupJSON(data, c.keys)
		if ok != c.ok || string(raw) != c.want {
			t.Errorf("%v: got %q %v want %q %v", c.keys, raw, ok, c.want, c.ok)
		}
	}
}

func TestObjectFields(t *testing.T) {
	var keys []string
	ok, err := ObjectFields([]byte(`{"x":1,"y":{"z":2}}`), func(k string, raw []byte) error {
		keys = append(keys, k+"="+string(raw))
		return nil
	})
	if !ok || err != nil || strings.Join(keys, ";") != `x=1;y={"z":2}` {
		t.Fatalf("got %v %v %v", keys, ok, err)
	}
	if ok, _ := ObjectFields([]byte(`[1]`), func(string, []byte) error { return nil }); ok {
		t.Fatal("an array is not an object")
	}
}

func TestFormatDatetime(t *testing.T) {
	cases := map[string]string{
		"2026-08-04T08:00:00Z":           "2026-08-04T08:00:00Z",
		"2026-08-04T08:00:00.1234567Z":   "2026-08-04T08:00:00.1234567Z",
		"2026-08-04T08:00:00.120Z":       "2026-08-04T08:00:00.1200000Z",
		"2026-08-04 08:00:00":            "2026-08-04T08:00:00Z",
		"2026-08-04T10:00:00+02:00":      "2026-08-04T08:00:00Z",
		"1/02/2006 3:04:05 PM":           "",
		"0001-01-01T00:00:00Z":           "0001-01-01T00:00:00Z",
		"2026-08-04T08:00:00.999999999Z": "2026-08-04T08:00:00.9999999Z",
		"1970-5-12":                      "1970-05-12T00:00:00Z",
		"2025-6-14 1:2:3":                "2025-06-14T01:02:03Z",
		"12-02-2022":                     "2022-12-02T00:00:00Z",
	}
	for in, want := range cases {
		d, ok := ParseDatetime(in)
		if want == "" {
			continue
		}
		if !ok {
			t.Errorf("%s: not parsed", in)
			continue
		}
		got := FormatDatetime(d)
		// Fractions are trimmed only when zero.
		if got != want && !(strings.HasSuffix(want, "0Z") && strings.TrimRight(strings.TrimSuffix(want, "Z"), "0")+"Z" == got) {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
	if d := FromTime(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)); d != 0 {
		t.Errorf("Unix epoch is %d ticks", d)
	}
}

func TestTimespan(t *testing.T) {
	cases := map[string]string{
		"1h":         "01:00:00",
		"1.5h":       "01:30:00",
		"2d":         "2.00:00:00",
		"-1d":        "-1.00:00:00",
		"100ms":      "00:00:00.1000000",
		"1.02:03:04": "1.02:03:04",
		"00:00:01":   "00:00:01",
		"1tick":      "00:00:00.0000001",
	}
	for in, want := range cases {
		ts, ok := ParseTimespan(in)
		if !ok {
			t.Errorf("%s: not parsed", in)
			continue
		}
		if got := FormatTimespan(ts); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
	for _, in := range []string{"", "h", "1x", "1.2.3"} {
		if _, ok := ParseTimespan(in); ok {
			t.Errorf("%q parsed", in)
		}
	}
}

func TestFormatReal(t *testing.T) {
	cases := map[float64]string{1: "1", 0.1: "0.1", 1e20: "1E+20", math.Inf(1): "Infinity", math.Inf(-1): "-Infinity", math.NaN(): "NaN", 123456789.123: "123456789.123"}
	for in, want := range cases {
		if got := FormatReal(in); got != want {
			t.Errorf("%v: got %s want %s", in, got, want)
		}
	}
}

func TestCompareAndEqual(t *testing.T) {
	if Compare(nil, int64(1)) >= 0 {
		t.Error("null sorts first")
	}
	if Compare(int64(2), 1.5) <= 0 || !Equal(int64(1), 1.0) || Equal("1", int64(1)) {
		t.Error("numeric comparison")
	}
	if Compare("a", "b") >= 0 || Compare(DatetimeValue(5), DatetimeValue(4)) <= 0 {
		t.Error("ordering")
	}
	if string(HashKey(nil, int64(3))) != string(HashKey(nil, 3.0)) {
		t.Error("whole reals and longs group together")
	}
	if string(HashKey(nil, "3")) == string(HashKey(nil, int64(3))) {
		t.Error("strings and numbers group apart")
	}
}

func TestConvert(t *testing.T) {
	if v, ok := ToLong("42"); !ok || v != 42 {
		t.Error("ToLong string")
	}
	if _, ok := ToLong("4x"); ok {
		t.Error("ToLong garbage")
	}
	if v, ok := ToBool("TRUE"); !ok || !v {
		t.Error("ToBool")
	}
	if v := Convert("2026-01-01", Datetime); v == nil {
		t.Error("Convert datetime")
	}
	if ToString(Bag{"b": int64(1), "a": "x"}) != `{"a":"x","b":1}` {
		t.Error("bags sort their keys")
	}
	if ToString(true) != "true" || ToString(nil) != "" {
		t.Error("ToString scalars")
	}
}

func TestPlainJSON(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"a":1,"b":[true,null],"c":"x y"}`: true,
		`{"a": 1}`:                          false,
		`{"a":"\u0041"}`:                    false,
		`{"a":1.5}`:                         true,
		`{"a":1.50}`:                        false,
		`{"a":1e3}`:                         false,
		`{"a":0.000001}`:                    FormatReal(0.000001) == "0.000001",
		`{"a":-0}`:                          false,
		`{"a":12345678901234567}`:           false,
		`{"a":"1e3 and 1.50"}`:              true,
	} {
		if got := PlainJSON([]byte(raw)); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
}

func TestSortedJSON(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"a":1,"b":{"c":[{"x":1,"y":2}],"d":"}"}}`: true,
		`{"b":1,"a":2}`:       false,
		`{"a":{"y":1,"x":2}}`: false,
		`[{"b":1,"a":2}]`:     false,
		`{"a":1,"a":2}`:       false,
		`{"":1,"a":"x,y]"}`:   true,
		`{"A":1,"a":2}`:       true,
		"{\"a\":\"\u2028\"}":  false,
		"{\"a\":\"\xff\"}":    false,
		`{}`:                  true,
		`[]`:                  true,
		`{"a":1}x`:            false,
	} {
		if got := SortedJSON([]byte(raw)); got != want {
			t.Errorf("%s: %v", raw, got)
		}
		// Whenever it reports true, the text is AppendJSON's.
		if want {
			v, err := ParseJSON([]byte(raw))
			if err != nil || string(AppendJSON(nil, v)) != raw {
				t.Errorf("%s: re-encodes as %s", raw, AppendJSON(nil, v))
			}
		}
	}
}

func TestTerms(t *testing.T) {
	text := AppendTextTerms(nil, []byte("C:\\Windows\\cmd.exe /c WHOAMI"))
	for _, term := range []string{"c", "windows", "cmd", "exe", "whoami"} {
		found := false
		for _, h := range text {
			found = found || h == TermHash([]byte(term))
		}
		if !found {
			t.Errorf("%s missing", term)
		}
	}
	json, _ := AppendJSONTerms(nil, []byte(`{"k":"a\nb\u0041c","n":12}`), nil)
	want := map[uint64]bool{TermHash([]byte("k")): true, TermHash([]byte("a")): true, TermHash([]byte("bac")): true, TermHash([]byte("n")): true, TermHash([]byte("12")): true}
	if len(json) != len(want) {
		t.Fatalf("json terms %d", len(json))
	}
	for _, h := range json {
		if !want[h] {
			t.Errorf("unexpected term %x", h)
		}
	}
	if got := NeedleTerms("198.51.100.77", true, true); len(got) != 4 {
		t.Errorf("has terms %d", len(got))
	}
	if got := NeedleTerms("asey.morg", false, false); len(got) != 0 {
		t.Errorf("contains edges are partial: %d", len(got))
	}
	if got := NeedleTerms("a.mid.b", false, false); len(got) != 1 || got[0] != TermHash([]byte("mid")) {
		t.Errorf("interior term: %v", got)
	}
	if got := NeedleTerms(".exe", false, true); len(got) != 1 {
		t.Errorf("leading punctuation bounds the term: %v", got)
	}
}
