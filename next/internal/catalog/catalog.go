// Package catalog presents stored segments as KQL tables.
package catalog

import (
	"sort"
	"strings"
	"unicode"

	"github.com/kawijayaa/striem/next/internal/ingest"
	"github.com/kawijayaa/striem/next/internal/store"
	"github.com/kawijayaa/striem/next/internal/table"
	"github.com/kawijayaa/striem/next/internal/value"
)

// AllEvents names the table that holds every dataset.
const AllEvents = "Events"

// Dataset is one ingested file.
type Dataset struct {
	Name    string
	Table   string
	Source  string
	Segment *store.Segment
}

// TableInfo describes a table for the schema API.
type TableInfo struct {
	Name     string
	Rows     int
	Datasets []string
	Columns  []table.Column
	MinTime  value.DatetimeValue
	MaxTime  value.DatetimeValue
}

// Catalog is an immutable set of tables.
type Catalog struct {
	tables map[string]*table.Table
	infos  []TableInfo
}

// Table implements engine.Catalog.
func (c *Catalog) Table(name string) (*table.Table, bool) {
	if t, ok := c.tables[name]; ok {
		return t, true
	}
	// Table names resolve case-insensitively, as in v1.
	for key, t := range c.tables {
		if strings.EqualFold(key, name) {
			return t, true
		}
	}
	return nil, false
}

// TableNames implements engine.Catalog.
func (c *Catalog) TableNames() []string {
	names := make([]string, len(c.infos))
	for k, info := range c.infos {
		names[k] = info.Name
	}
	return names
}

// Infos lists the tables, Events first.
func (c *Catalog) Infos() []TableInfo { return c.infos }

// IsFieldName reports whether a stored key becomes a column: an
// identifier other than the reserved TimeGenerated, Source and RawData.
func IsFieldName(name string) bool {
	if name == "" {
		return false
	}
	for k, r := range name {
		if r != '_' && !unicode.IsLetter(r) && (k == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	switch strings.ToLower(name) {
	case "timegenerated", "source", "rawdata":
		return false
	}
	return true
}

// New builds the tables of the datasets.
func New(datasets []Dataset) *Catalog {
	c := &Catalog{tables: map[string]*table.Table{}}
	byTable := map[string][]Dataset{}
	var names []string
	for _, d := range datasets {
		if _, ok := byTable[d.Table]; !ok {
			names = append(names, d.Table)
		}
		byTable[d.Table] = append(byTable[d.Table], d)
	}
	sort.Strings(names)
	all := assemble(AllEvents, datasets)
	c.tables[AllEvents] = all.table
	c.infos = append(c.infos, all.info)
	for _, name := range names {
		if name == AllEvents {
			continue
		}
		t := assemble(name, byTable[name])
		c.tables[name] = t.table
		c.infos = append(c.infos, t.info)
	}
	return c
}

type assembled struct {
	table *table.Table
	info  TableInfo
}

func assemble(name string, datasets []Dataset) assembled {
	type field struct {
		name string
		typ  value.Type
		bad  bool
	}
	fields := map[string]*field{}
	var order []string
	info := TableInfo{Name: name}
	for _, d := range datasets {
		info.Datasets = append(info.Datasets, d.Name)
		info.Rows += d.Segment.Rows()
		if d.Segment.Rows() > 0 {
			lo, hi := value.DatetimeValue(d.Segment.Meta.MinTime), value.DatetimeValue(d.Segment.Meta.MaxTime)
			if info.MinTime == 0 && info.MaxTime == 0 || lo < info.MinTime {
				info.MinTime = lo
			}
			if hi > info.MaxTime {
				info.MaxTime = hi
			}
		}
		for _, column := range d.Segment.Columns() {
			if !IsFieldName(column.Meta.Name) {
				continue
			}
			key := strings.ToLower(column.Meta.Name)
			f, ok := fields[key]
			if !ok {
				fields[key] = &field{name: column.Meta.Name, typ: column.Type}
				order = append(order, key)
				continue
			}
			if f.name != column.Meta.Name {
				// Two spellings differing only in case are ambiguous.
				f.bad = true
				continue
			}
			if f.typ != column.Type {
				if f.typ.Numeric() && column.Type.Numeric() {
					f.typ = value.Real
				} else {
					f.typ = value.Dynamic
				}
			}
		}
	}
	sort.Slice(order, func(a, b int) bool { return order[a] < order[b] })
	t := &table.Table{Rows: info.Rows}
	add := func(column table.Column, part func(d Dataset) table.Vector) {
		parts := make([]table.Vector, len(datasets))
		for k, d := range datasets {
			parts[k] = part(d)
		}
		t.Columns = append(t.Columns, column)
		if len(parts) == 0 {
			t.Vectors = append(t.Vectors, table.Slice{})
		} else {
			t.Vectors = append(t.Vectors, table.NewConcat(parts))
		}
	}
	add(table.Column{Name: "TimeGenerated", Type: value.Datetime}, func(d Dataset) table.Vector { return store.TimeVector{S: d.Segment} })
	add(table.Column{Name: "Source", Type: value.String}, func(d Dataset) table.Vector {
		if c := find(d.Segment, ingest.SourceColumn); c != nil {
			return &Column{c: c, typ: value.String}
		}
		return table.Const{Value: d.Source, N: d.Segment.Rows()}
	})
	add(table.Column{Name: "RawData", Type: value.Dynamic}, func(d Dataset) table.Vector { return &RawData{s: d.Segment} })
	for _, key := range order {
		f := fields[key]
		if f.bad {
			continue
		}
		add(table.Column{Name: f.name, Type: f.typ}, func(d Dataset) table.Vector {
			if c := find(d.Segment, f.name); c != nil {
				return &Column{c: c, typ: f.typ}
			}
			return table.Const{N: d.Segment.Rows()}
		})
	}
	info.Columns = t.Columns
	return assembled{table: t, info: info}
}

func find(s *store.Segment, name string) *store.StoredColumn {
	for _, c := range s.Columns() {
		if c.Meta.Name == name {
			return c
		}
	}
	return nil
}

// Column reads a stored column as a table type.
type Column struct {
	c   *store.StoredColumn
	typ value.Type
}

func (c *Column) Len() int      { return c.c.Len() }
func (c *Column) Get(i int) any { return c.c.GetAs(i, c.typ) }

// Path extracts a dynamic path from each row's stored JSON.
func (c *Column) Path(keys []any) table.Vector {
	return &pathVector{c: c.c, keys: keys}
}

type pathVector struct {
	c    *store.StoredColumn
	keys []any
}

func (p *pathVector) Len() int { return p.c.Len() }
func (p *pathVector) Get(i int) any {
	payload := p.c.JSONPayload(i)
	if payload == nil {
		return nil
	}
	raw, ok := value.LookupJSON(payload, p.keys)
	if !ok {
		return nil
	}
	v, err := value.ParseJSON(raw)
	if err != nil {
		return nil
	}
	return v
}

// RawData rebuilds each record as a bag of its stored fields.
type RawData struct{ s *store.Segment }

func (r *RawData) Len() int { return r.s.Rows() }
func (r *RawData) Get(i int) any {
	bag := value.Bag{}
	for _, c := range r.s.Columns() {
		name := c.Meta.Name
		if name == ingest.SourceColumn {
			continue
		}
		v := c.GetAs(i, value.Dynamic)
		if v == nil && len(c.Raw(i)) == 0 {
			continue
		}
		if name == store.OverflowColumn {
			if extra, ok := v.(value.Bag); ok {
				for k, item := range extra {
					bag[k] = item
				}
				continue
			}
		}
		// Strings are copied: a bag may outlive the query.
		if s, ok := v.(string); ok {
			v = strings.Clone(s)
		}
		bag[name] = v
	}
	return bag
}

// Path reads RawData.Key... from the stored column for Key.
func (r *RawData) Path(keys []any) table.Vector {
	first, ok := keys[0].(string)
	if !ok {
		return nil
	}
	c := find(r.s, first)
	if c == nil {
		// Keys past the column limit live in the overflow bag.
		if overflow := find(r.s, store.OverflowColumn); overflow != nil {
			return &pathVector{c: overflow, keys: keys}
		}
		return table.Const{N: r.s.Rows()}
	}
	if len(keys) == 1 {
		return &Column{c: c, typ: value.Dynamic}
	}
	return &pathVector{c: c, keys: keys[1:]}
}

// Empty returns a catalog with the same tables and columns but no rows.
// Running a query against it finds name and type errors cheaply.
func (c *Catalog) Empty() *Catalog {
	out := &Catalog{tables: map[string]*table.Table{}, infos: c.infos}
	for name, t := range c.tables {
		vectors := make([]table.Vector, len(t.Columns))
		for k := range vectors {
			vectors[k] = table.Slice{}
		}
		out.tables[name] = &table.Table{Columns: t.Columns, Vectors: vectors}
	}
	return out
}
