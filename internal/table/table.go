// Package table holds tabular results as columns of values.
//
// A column is a Vector, read row by row. Operators avoid copying: a filter
// wraps its input's vectors in a selection, so a column nobody reads is
// never decoded from storage.
package table

import (
	"slices"

	"github.com/kawijayaa/striem/internal/value"
)

// Vector is a column of values.
type Vector interface {
	Len() int
	Get(i int) any
}

// Column names and types one column.
type Column struct {
	Name string
	Type value.Type
}

// Table is a set of equally long columns.
type Table struct {
	Columns []Column
	Vectors []Vector
	Rows    int
}

// Index finds a column by exact name, or returns -1.
func (t *Table) Index(name string) int {
	for i, c := range t.Columns {
		if c.Name == name {
			return i
		}
	}
	return -1
}

// Add appends a column.
func (t *Table) Add(c Column, v Vector) {
	t.Columns = append(t.Columns, c)
	t.Vectors = append(t.Vectors, v)
}

// Set replaces the column named c.Name, or appends c if there is none.
func (t *Table) Set(c Column, v Vector) {
	if k := t.Index(c.Name); k >= 0 {
		t.Columns[k], t.Vectors[k] = c, v
		return
	}
	t.Add(c, v)
}

// Slice is a materialized vector.
type Slice []any

func (s Slice) Len() int      { return len(s) }
func (s Slice) Get(i int) any { return s[i] }

// Const repeats one value.
type Const struct {
	Value any
	N     int
}

func (c Const) Len() int    { return c.N }
func (c Const) Get(int) any { return c.Value }

// Selection reads base at the given row indexes.
type Selection struct {
	Base    Vector
	Indexes []int32
}

func (s *Selection) Len() int { return len(s.Indexes) }
func (s *Selection) Get(i int) any {
	j := s.Indexes[i]
	if j < 0 {
		return nil
	}
	return s.Base.Get(int(j))
}

// Select returns base restricted to indexes; -1 selects null. Nested
// selections are flattened, so reads stay one indirection deep.
func Select(base Vector, indexes []int32) Vector {
	switch b := base.(type) {
	case *Selection:
		composed := make([]int32, len(indexes))
		for i, j := range indexes {
			if j < 0 {
				composed[i] = -1
			} else {
				composed[i] = b.Indexes[j]
			}
		}
		return &Selection{Base: b.Base, Indexes: composed}
	case Const:
		// A -1 index still needs a null, as from an outer join.
		if b.Value == nil || !slices.Contains(indexes, -1) {
			return Const{Value: b.Value, N: len(indexes)}
		}
	}
	return &Selection{Base: base, Indexes: indexes}
}

// SelectTable applies one selection to every column.
func SelectTable(t *Table, indexes []int32) *Table {
	out := &Table{Columns: t.Columns, Vectors: make([]Vector, len(t.Vectors)), Rows: len(indexes)}
	for i, v := range t.Vectors {
		out.Vectors[i] = Select(v, indexes)
	}
	return out
}

// Range reads rows [Start, Start+N) of Base.
type Range struct {
	Base     Vector
	Start, N int
}

func (r Range) Len() int      { return r.N }
func (r Range) Get(i int) any { return r.Base.Get(r.Start + i) }

// Concat reads several vectors end to end.
type Concat struct {
	Parts  []Vector
	starts []int
	n      int
}

// NewConcat joins parts into one vector.
func NewConcat(parts []Vector) Vector {
	if len(parts) == 1 {
		return parts[0]
	}
	c := &Concat{Parts: parts, starts: make([]int, len(parts))}
	for i, p := range parts {
		c.starts[i] = c.n
		c.n += p.Len()
	}
	return c
}

func (c *Concat) Len() int { return c.n }
func (c *Concat) Get(i int) any {
	part, offset := c.Locate(i)
	return c.Parts[part].Get(offset)
}

// Locate returns the part holding row i and the row's index in it.
func (c *Concat) Locate(i int) (part, offset int) {
	lo, hi := 0, len(c.starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if c.starts[mid] <= i {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo, i - c.starts[lo]
}

// Mapped converts each value of Base with Fn on read.
type Mapped struct {
	Base Vector
	Fn   func(any) any
}

func (m Mapped) Len() int      { return m.Base.Len() }
func (m Mapped) Get(i int) any { return m.Fn(m.Base.Get(i)) }

// Materialize copies a vector into a Slice.
func Materialize(v Vector) Slice {
	if s, ok := v.(Slice); ok {
		return s
	}
	out := make(Slice, v.Len())
	for i := range out {
		out[i] = v.Get(i)
	}
	return out
}
