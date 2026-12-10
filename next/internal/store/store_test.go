package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kawijayaa/striem/next/internal/value"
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
	_, dir := writeSegmentDir(t, []Row{{Time: 1, Fields: []Field{field("a", "x")}}})
	if err := os.Truncate(filepath.Join(dir, "time.bin"), 3); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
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
