package table

import "testing"

func TestSelectComposes(t *testing.T) {
	base := Slice{"a", "b", "c", "d"}
	first := Select(base, []int32{3, 1, 0})
	second := Select(first, []int32{2, -1, 0})
	want := []any{"a", nil, "d"}
	if second.Len() != len(want) {
		t.Fatalf("len %d", second.Len())
	}
	for i, w := range want {
		if got := second.Get(i); got != w {
			t.Errorf("%d: got %v want %v", i, got, w)
		}
	}
	if _, nested := second.(*Selection).Base.(*Selection); nested {
		t.Error("selections should flatten")
	}
}

func TestConcat(t *testing.T) {
	c := NewConcat([]Vector{Slice{1, 2}, Slice{}, Const{Value: 9, N: 2}, Slice{3}})
	want := []any{1, 2, 9, 9, 3}
	if c.Len() != len(want) {
		t.Fatalf("len %d", c.Len())
	}
	for i, w := range want {
		if got := c.Get(i); got != w {
			t.Errorf("%d: got %v want %v", i, got, w)
		}
	}
}

func TestMaterializeAndIndex(t *testing.T) {
	tb := &Table{Columns: []Column{{Name: "a"}, {Name: "b"}}, Vectors: []Vector{Range{Base: Slice{int64(4), int64(5), int64(6), int64(7)}, Start: 1, N: 3}, Const{Value: "x", N: 3}}, Rows: 3}
	if tb.Index("b") != 1 || tb.Index("c") != -1 {
		t.Fatal("Index")
	}
	s := Materialize(tb.Vectors[0])
	if len(s) != 3 || s[2] != int64(7) {
		t.Fatalf("got %v", s)
	}
}
