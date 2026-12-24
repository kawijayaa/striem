package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kawijayaa/striem/internal/value"
)

func writeSegment(t *testing.T, rows []Row) *Segment {
	t.Helper()
	s, _ := writeSegmentDir(t, rows)
	return s
}

func writeSegmentDir(t *testing.T, rows []Row) (*Segment, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "seg")
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if err := w.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Close(0); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, dir
}

func field(name string, v any) Field { return Field{Name: name, Encoded: EncodeJSONValue(nil, v)} }

func TestRoundTrip(t *testing.T) {
	s := writeSegment(t, []Row{
		{Time: 10, Fields: []Field{field("a", int64(1)), field("b", "x"), field("c", value.Bag{"k": []any{int64(1)}})}},
		{Time: 5, Fields: []Field{field("b", ""), field("d", true)}},
		{Time: 20, Fields: []Field{field("a", 2.5)}},
	})
	if s.Rows() != 3 || s.Meta.MinTime != 5 || s.Meta.MaxTime != 20 {
		t.Fatalf("meta %+v", s.Meta)
	}
	if s.Time(1) != 5 {
		t.Fatal("time")
	}
	columns := map[string]*StoredColumn{}
	for _, c := range s.Columns() {
		columns[c.Meta.Name] = c
	}
	if got := columns["a"].Type; got != value.Real {
		t.Errorf("a: %v, want real from long and real", got)
	}
	if got := columns["b"].Type; got != value.String {
		t.Errorf("b: %v", got)
	}
	if v := columns["a"].GetAs(0, value.Real); v != 1.0 {
		t.Errorf("a[0] as real: %#v", v)
	}
	if v := columns["a"].GetAs(1, value.Real); v != nil {
		t.Errorf("a[1] missing: %#v", v)
	}
	if v := columns["b"].GetAs(1, value.String); v != "" {
		t.Errorf("b[1] empty string: %#v", v)
	}
	if v := columns["c"].GetAs(0, value.Dynamic); value.JSON(v) != `{"k":[1]}` {
		t.Errorf("c[0]: %s", value.JSON(v))
	}
	if v := columns["d"].GetAs(2, value.Bool); v != nil {
		t.Errorf("d[2]: %#v", v)
	}
}

func TestOpenRejectsDamage(t *testing.T) {
	s, dir := writeSegmentDir(t, []Row{{Time: 1, Fields: []Field{field("a", "x")}}})
	s.Close()
	if err := os.Truncate(filepath.Join(dir, "time.bin"), 3); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(dir); err == nil {
		s.Close()
		t.Fatal("a truncated time column must not open")
	}
	if _, err := Open(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing segment must not open")
	}
}

func TestOverflowColumn(t *testing.T) {
	fields := make([]Field, 0, MaxColumns+10)
	for i := 0; i < MaxColumns+10; i++ {
		fields = append(fields, field("f"+string(rune('a'+i%26))+string(rune('a'+i/26%26)), int64(i)))
	}
	s := writeSegment(t, []Row{{Time: 1, Fields: fields}})
	if len(s.Columns()) > MaxColumns {
		t.Fatalf("%d columns", len(s.Columns()))
	}
	var overflow *StoredColumn
	for _, c := range s.Columns() {
		if c.Meta.Name == OverflowColumn {
			overflow = c
		}
	}
	if overflow == nil {
		t.Fatal("no overflow column")
	}
	if bag, ok := overflow.GetAs(0, value.Dynamic).(value.Bag); !ok || len(bag) == 0 {
		t.Fatalf("overflow holds %#v", overflow.GetAs(0, value.Dynamic))
	}
}

func TestIndexFold(t *testing.T) {
	cases := []struct {
		data, needle string
		want         int
	}{
		{"Hello World", "world", 6},
		{"aAaB", "ab", 2},
		{"xyz", "xyzz", -1},
		{"", "a", -1},
		{"123-45", "-4", 3},
		{"WORLD", "world", 0},
	}
	for _, c := range cases {
		if got := IndexFold([]byte(c.data), c.needle); got != c.want {
			t.Errorf("%q in %q: %d want %d", c.needle, c.data, got, c.want)
		}
	}
}

func TestMayContainFold(t *testing.T) {
	cases := []struct {
		v      any
		needle string
		want   bool
	}{
		{"PowerShell.exe", "shell", true},
		{"cmd.exe", "shell", false},
		{int64(4624), "462", true},
		{int64(4624), "999", false},
		{true, "tru", true},
		{value.Bag{"a": "Mimikatz"}, "mimikatz", true},
		{value.Bag{"a": "x"}, "mimikatz", false},
		{nil, "x", false},
	}
	for _, c := range cases {
		if got := EncodedMayContainFold(EncodeJSONValue(nil, c.v), c.needle); got != c.want {
			t.Errorf("%v / %s: %v", c.v, c.needle, got)
		}
	}
	for _, needle := range []string{"a:b", `a"`, "a/b", "", "é"} {
		if value.SafeNeedle(needle) {
			t.Errorf("%q is not safe", needle)
		}
	}
}

func TestTermIndex(t *testing.T) {
	var rows []Row
	for i := 0; i < TermBlockRows*2+10; i++ {
		text := "common"
		if i == TermBlockRows+5 {
			text = "rare needle"
		}
		rows = append(rows, Row{Time: int64(i), Fields: []Field{field("msg", text), field("n", int64(i))}})
	}
	s := writeSegment(t, rows)
	rare := []uint64{value.TermHash([]byte("rare"))}
	if s.MayHaveTerms(0, rare) || !s.MayHaveTerms(TermBlockRows+1, rare) || s.MayHaveTerms(2*TermBlockRows+3, rare) {
		t.Error("blocks")
	}
	if !s.MayHaveTerms(2*TermBlockRows+9, []uint64{value.TermHash([]byte("msg")), value.TermHash([]byte("8200"))}) {
		t.Error("column names and numbers are terms")
	}
	if !s.MayHaveTerms(0, nil) {
		t.Error("no terms rules nothing out")
	}
}

func TestVerifyFindsDamage(t *testing.T) {
	s, dir := writeSegmentDir(t, []Row{{Time: 1, Fields: []Field{field("a", "hello"), field("b", int64(3))}}})
	s.Close()
	if err := Verify(dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		content, _ := os.ReadFile(path)
		changed := append([]byte(nil), content...)
		changed[len(changed)/2] ^= 1
		os.WriteFile(path, changed, 0o640)
		if Verify(dir) == nil {
			t.Errorf("a flipped bit in %s was not found", entry.Name())
		}
		os.WriteFile(path, content[:len(content)-1], 0o640)
		if s, err := Open(dir); err == nil {
			s.Close()
			t.Errorf("%s cut short still opens", entry.Name())
		}
		os.WriteFile(path, content, 0o640)
	}
	if err := Verify(dir); err != nil {
		t.Fatal("restored:", err)
	}
}
