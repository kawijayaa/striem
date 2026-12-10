// Package catalog presents stored segments as KQL tables.
package catalog

import (
	"sort"
	"strings"
	"unicode"

	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/store"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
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

// IsIdentifier reports whether name is a KQL identifier: letters, digits
// and underscores, not starting with a digit.
func IsIdentifier(name string) bool {
	for k, r := range name {
		if r != '_' && !unicode.IsLetter(r) && (k == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return name != ""
}

// isFieldName reports whether a stored key becomes a column: an
// identifier other than the reserved TimeGenerated, Source and RawData.
func isFieldName(name string) bool {
	switch strings.ToLower(name) {
	case "timegenerated", "source", "rawdata":
		return false
	}
	return IsIdentifier(name)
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
			if !isFieldName(column.Meta.Name) {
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
	add(table.Column{Name: "RawData", Type: value.Dynamic}, func(d Dataset) table.Vector { return newRawData(d.Segment) })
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

// JSONText appends row i's object or array text as tostring writes it.
func (c *Column) JSONText(i int, b []byte) ([]byte, bool) {
	payload := c.c.JSONPayload(i)
	if payload == nil || !value.SortedJSON(payload) {
		return b, false
	}
	return append(b, payload...), true
}

// SegmentKey identifies the segment the column's rows come from.
func (c *Column) SegmentKey() any { return c.c.Segment() }

// MayContainFold rules out rows whose block lacks one of terms or whose
// stored bytes lack the needle.
func (c *Column) MayContainFold(i int, lowerNeedle string, terms []uint64) bool {
	return c.c.Segment().MayHaveTerms(i, terms) && c.c.MayContainFold(i, lowerNeedle)
}

// MatchText applies match to row i's value text.
func (c *Column) MatchText(i int, match func(string) bool) bool {
	return c.c.MatchText(i, match)
}

// Path extracts a dynamic path from each row's stored JSON.
func (c *Column) Path(keys []any) table.Vector {
	return &pathVector{c: c.c, keys: keys}
}

type pathVector struct {
	c    *store.StoredColumn
	keys []any
}

func (p *pathVector) Len() int { return p.c.Len() }

// MayContainFold checks the whole stored value, which holds the path's.
func (p *pathVector) MayContainFold(i int, lowerNeedle string, terms []uint64) bool {
	return p.c.Segment().MayHaveTerms(i, terms) && p.c.MayContainFold(i, lowerNeedle)
}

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
type RawData struct {
	s *store.Segment
	// sorted holds the record columns in key order, for JSONText.
	sorted   []*store.StoredColumn
	overflow *store.StoredColumn
}

func newRawData(s *store.Segment) *RawData {
	r := &RawData{s: s}
	for _, c := range s.Columns() {
		switch c.Meta.Name {
		case ingest.SourceColumn:
		case store.OverflowColumn:
			r.overflow = c
		default:
			r.sorted = append(r.sorted, c)
		}
	}
	sort.Slice(r.sorted, func(a, b int) bool { return r.sorted[a].Meta.Name < r.sorted[b].Meta.Name })
	return r
}

// JSONText appends row i's record as tostring writes it, reading stored
// text directly. It reports false when that needs the decoded record.
func (r *RawData) JSONText(i int, b []byte) ([]byte, bool) {
	if r.overflow != nil && len(r.overflow.Raw(i)) > 0 {
		return b, false
	}
	b = append(b, '{')
	first := true
	for _, c := range r.sorted {
		if len(c.Raw(i)) == 0 {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = value.AppendQuoted(b, c.Meta.Name)
		b = append(b, ':')
		if payload := c.JSONPayload(i); payload != nil {
			if !value.SortedJSON(payload) {
				return b, false
			}
			b = append(b, payload...)
			continue
		}
		b = value.AppendJSON(b, c.GetAs(i, value.Dynamic))
	}
	return append(b, '}'), true
}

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

// MayContainFold checks every stored key and value of row i.
func (r *RawData) MayContainFold(i int, lowerNeedle string, terms []uint64) bool {
	return r.s.MayHaveTerms(i, terms) && r.anyStored(i, func(c *store.StoredColumn, raw []byte) bool {
		return store.IndexFold([]byte(c.Meta.Name), lowerNeedle) >= 0 || store.EncodedMayContainFold(raw, lowerNeedle)
	})
}

// anyStored reports whether match accepts any of row i's stored values,
// other than its source, with the column holding it.
func (r *RawData) anyStored(i int, match func(c *store.StoredColumn, raw []byte) bool) bool {
	for _, c := range r.s.Columns() {
		if raw := c.Raw(i); len(raw) > 0 && c.Meta.Name != ingest.SourceColumn && match(c, raw) {
			return true
		}
	}
	return false
}

// SegmentKey identifies the segment the record's rows come from.
func (r *RawData) SegmentKey() any { return r.s }

// Covers reports that RawData's text holds every stored column's text.
func (r *RawData) Covers() bool { return true }

// MatchText applies match to each stored key and value of row i, which
// for a needle within one token equals matching the record's JSON text.
func (r *RawData) MatchText(i int, match func(string) bool) bool {
	return r.anyStored(i, func(c *store.StoredColumn, raw []byte) bool {
		return (c.Meta.Name != store.OverflowColumn && match(c.Meta.Name)) || store.EncodedMatchText(raw, match)
	})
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
