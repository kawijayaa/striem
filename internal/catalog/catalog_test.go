package catalog

import (
	"path/filepath"
	"testing"

	"github.com/kawijayaa/striem/internal/store"
	"github.com/kawijayaa/striem/internal/value"
)

func segment(t *testing.T, rows ...map[string]any) *store.Segment {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "s")
	w, err := store.NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		var fields []store.Field
		for k, v := range r {
			fields = append(fields, store.Field{Name: k, Encoded: store.EncodeJSONValue(nil, v)})
		}
		w.Append(store.Row{Time: int64(i), Fields: fields})
	}
	if _, err := w.Close(0); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestAssemble(t *testing.T) {
	a := segment(t, map[string]any{"n": int64(1), "s": "x", "Name": "a", "bad key": "z", "source": "spoof"})
	b := segment(t, map[string]any{"n": 2.5, "s": int64(3), "name": "b"})
	c := New([]Dataset{{Name: "a", Table: "A", Source: "one", Segment: a}, {Name: "b", Table: "B", Source: "two", Segment: b}})
	events, ok := c.Table("events")
	if !ok {
		t.Fatal("table names resolve case-insensitively")
	}
	types := map[string]value.Type{}
	for _, col := range events.Columns {
		types[col.Name] = col.Type
	}
	if types["n"] != value.Real || types["s"] != value.Dynamic {
		t.Errorf("unified types: %v", types)
	}
	if _, ok := types["Name"]; ok {
		t.Error("fields differing only in case are ambiguous")
	}
	if _, ok := types["bad key"]; ok {
		t.Error("non-identifier keys are not columns")
	}
	if events.Columns[1].Name != "Source" || events.Vectors[1].Get(0) != "one" || events.Vectors[1].Get(1) != "two" {
		t.Error("Source comes from the dataset, not the record")
	}
	raw := events.Vectors[2].Get(0).(value.Bag)
	if raw["source"] != "spoof" || raw["bad key"] != "z" {
		t.Errorf("RawData keeps every key: %v", raw)
	}
	if names := c.TableNames(); len(names) != 3 || names[0] != "Events" {
		t.Errorf("names %v", names)
	}
	empty := c.Empty()
	if e, _ := empty.Table("A"); e.Rows != 0 || len(e.Columns) == 0 {
		t.Error("empty catalog keeps columns")
	}
}
