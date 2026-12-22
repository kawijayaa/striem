package engine

import (
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

func (x *executor) pipeline(p *syntax.Pipeline, sc *scope) (*table.Table, error) {
	x.depth++
	defer func() { x.depth-- }()
	if x.depth > 100 {
		return nil, errorAt(p, "the query is nested too deeply")
	}
	x.check()
	t, err := x.source(&p.Source, sc)
	if err != nil {
		return nil, err
	}
	return x.operators(t, p.Operators, sc)
}

// operators runs operators over t in order.
func (x *executor) operators(t *table.Table, ops []syntax.Operator, sc *scope) (*table.Table, error) {
	var err error
	for k := range ops {
		if t, err = x.operator(t, &ops[k], sc); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// tableByName resolves a let-bound or catalog table.
func (x *executor) tableByName(name string, node syntax.Node, sc *scope) (*table.Table, error) {
	if b := sc.lookup(name); b != nil {
		switch b.kind {
		case bindTabular:
			return x.tabularBinding(b, node)
		case bindFunction:
			if len(b.function.Parameters) == 0 {
				return x.callUserTabular(&syntax.CallExpression{Function: &syntax.NameExpression{Name: name}, Span: node.NodeSpan()}, b, sc, nil)
			}
		case bindScalar, bindExpr:
			return nil, errorAt(node, "%s is a scalar, not a table", name)
		}
	}
	if t, ok := x.catalogTable(name); ok {
		return t, nil
	}
	return nil, errorAt(node, "unknown table '%s'", name)
}

func (x *executor) source(s *syntax.Source, sc *scope) (*table.Table, error) {
	switch s.Kind {
	case "table":
		return x.tableByName(unquoteName(s.Name), s, sc)
	case "print":
		return x.printSource(s, sc)
	case "range":
		return x.rangeSource(s, sc)
	case "datatable":
		return x.datatableSource(s, sc)
	case "union":
		return x.union(nil, s.Union, s, sc)
	case "search":
		return x.searchSource(s, sc)
	case "find":
		return x.find(s, sc)
	case "management":
		return x.management(s)
	case "expression":
		switch e := s.Expr.(type) {
		case *syntax.CallExpression:
			name, _ := callName(e)
			if b := sc.lookup(name); b != nil && b.kind == bindFunction {
				return x.callUserTabular(e, b, sc, nil)
			}
			if strings.EqualFold(name, "materialize") && len(e.Args) == 1 {
				return x.tabularArgument(e.Args[0], sc)
			}
			if strings.EqualFold(name, "table") && len(e.Args) == 1 {
				c, err := x.compile(e.Args[0], &env{x: x, scope: sc})
				if err != nil {
					return nil, err
				}
				return x.tableByName(toStr(c.eval(0)), e, sc)
			}
			if strings.EqualFold(name, "view") {
				return nil, errorAt(e, "view is only allowed in a let statement")
			}
			return nil, errorAt(e, "unknown tabular function %s()", name)
		case *syntax.PipelineExpression:
			return x.pipeline(e.Pipeline, sc)
		}
		return nil, errorAt(s, "expected a table")
	}
	return nil, errorAt(s, "%s is not supported", s.Kind)
}

func (x *executor) printSource(s *syntax.Source, sc *scope) (*table.Table, error) {
	e := &env{x: x, scope: sc}
	var columns []table.Column
	var vectors []table.Vector
	names := newNamer(nil)
	for k, item := range s.Items {
		name := ""
		if n, ok := item.(*syntax.NamedExpression); ok {
			name, item = unquoteName(n.Name), n.Value
		}
		c, err := x.compile(item, e)
		if err != nil {
			return nil, err
		}
		if c.agg != nil {
			return nil, errorAt(item, "aggregations are only allowed in summarize")
		}
		if tuple := tupleNames(item); tuple != nil && name == "" {
			for t, name := range tuple {
				columns = append(columns, table.Column{Name: names.unique(name), Type: value.Dynamic})
				vectors = append(vectors, table.Slice{tupleItem(c, t).eval(0)})
			}
			continue
		}
		if name == "" {
			name = "print_" + strconv.Itoa(k)
		}
		columns = append(columns, table.Column{Name: names.unique(name), Type: outputType(c.typ)})
		vectors = append(vectors, table.Slice{c.eval(0)})
	}
	return newTable(columns, vectors, 1), nil
}

func (x *executor) rangeSource(s *syntax.Source, sc *scope) (*table.Table, error) {
	e := &env{x: x, scope: sc}
	from, err := x.compile(s.From, e)
	if err != nil {
		return nil, err
	}
	to, err := x.compile(s.To, e)
	if err != nil {
		return nil, err
	}
	step, err := x.compile(s.Step, e)
	if err != nil {
		return nil, err
	}
	start, stop, by := from.eval(0), to.eval(0), step.eval(0)
	var values table.Slice
	typ := from.typ
	switch first := start.(type) {
	case int64, float64:
		a, _ := toReal(first)
		b, ok1 := toReal(stop)
		d, ok2 := toReal(by)
		if !ok1 || !ok2 || d == 0 {
			return nil, errorAt(s, "range needs a non-zero step")
		}
		lo, isLong := first.(int64)
		hi, stopLong := stop.(int64)
		st, stepLong := by.(int64)
		if isLong && stepLong && stopLong {
			values, typ = rangeValues(x, lo, hi, st), value.Long
		} else {
			values, typ = rangeValues(x, a, b, d), value.Real
		}
	case value.DatetimeValue:
		end, ok1 := stop.(value.DatetimeValue)
		d, ok2 := by.(value.TimespanValue)
		if !ok1 || !ok2 || d == 0 {
			return nil, errorAt(s, "a datetime range needs a datetime end and a non-zero timespan step")
		}
		values = rangeValues(x, first, end, value.DatetimeValue(d))
	case value.TimespanValue:
		end, ok1 := stop.(value.TimespanValue)
		d, ok2 := by.(value.TimespanValue)
		if !ok1 || !ok2 || d == 0 {
			return nil, errorAt(s, "a timespan range needs a timespan end and a non-zero step")
		}
		values = rangeValues(x, first, end, d)
	default:
		return nil, errorAt(s, "range needs a number, datetime or timespan start")
	}
	return newTable([]table.Column{{Name: unquoteName(s.Name), Type: typ}}, []table.Vector{values}, len(values)), nil
}

// rangeValues steps from from to to, failing past the row limit. It
// stops rather than wrapping when a step would overflow. The length is
// charged before anything is built, so a range too long is refused at once.
func rangeValues[T ~int64 | ~float64](x *executor, from, to, step T) table.Slice {
	var values table.Slice
	if n := (float64(to)-float64(from))/float64(step) + 1; n > float64(x.opts.MaxRows) {
		x.rowLimit(x.opts.MaxRows + 1)
	} else if n >= 1 {
		x.charge(int(n))
		values = make(table.Slice, 0, int(n))
	}
	for v := from; (step > 0 && v <= to) || (step < 0 && v >= to); {
		if len(values) >= x.opts.MaxRows {
			x.rowLimit(x.opts.MaxRows + 1)
		}
		values = append(values, v)
		x.check()
		next := v + step
		if (step > 0 && next <= v) || (step < 0 && next >= v) {
			break
		}
		v = next
	}
	return values
}

func (x *executor) datatableSource(s *syntax.Source, sc *scope) (*table.Table, error) {
	e := &env{x: x, scope: sc}
	columns := make([]table.Column, len(s.Columns))
	slices := make([]table.Slice, len(s.Columns))
	for k, c := range s.Columns {
		t, err := columnType(c.Type, value.Dynamic, s)
		if err != nil {
			return nil, err
		}
		columns[k] = table.Column{Name: unquoteName(c.Name), Type: t}
		slices[k] = make(table.Slice, len(s.Rows))
	}
	for r, row := range s.Rows {
		for k, item := range row {
			c, err := x.compile(item, e)
			if err != nil {
				return nil, err
			}
			if !c.isConst {
				return nil, errorAt(item, "datatable values must be constants")
			}
			v := c.eval(0)
			if v != nil && columns[k].Type != value.Dynamic && c.typ != columns[k].Type {
				converted := value.Convert(v, columns[k].Type)
				if converted == nil {
					return nil, errorAt(item, "expected a %s value", columns[k].Type)
				}
				v = converted
			}
			slices[k][r] = v
		}
	}
	vectors := make([]table.Vector, len(slices))
	for k := range slices {
		vectors[k] = slices[k]
	}
	return newTable(columns, vectors, len(s.Rows)), nil
}

// outputType maps internal types to the types results carry.
func outputType(t value.Type) value.Type {
	switch t {
	case value.Null:
		return value.Dynamic
	case value.Guid:
		return value.String
	case value.Decimal:
		return value.Real
	}
	return t
}

// matchTables expands table names and * patterns, which also match the
// views declared with let.
func (x *executor) matchTables(pattern string, sc *scope) []string {
	if !strings.ContainsAny(pattern, "*?") {
		return []string{pattern}
	}
	var names, views []string
	for current := sc; current != nil; current = current.parent {
		for name, b := range current.vars {
			if ok, _ := path.Match(pattern, name); ok && b.kind == bindFunction && b.function.View && sc.lookup(name) == b {
				views = append(views, name)
			}
		}
	}
	sort.Strings(views)
	names = append(names, views...)
	for _, name := range x.catalog.TableNames() {
		if sc.lookup(name) != nil {
			continue
		}
		if ok, _ := path.Match(pattern, name); ok {
			names = append(names, name)
		}
	}
	return names
}

// namer gives result columns unique names, as Kusto does by appending a
// number to repeated names.
type namer struct {
	used map[string]bool
	next int
}

func newNamer(existing []table.Column) *namer {
	n := &namer{used: map[string]bool{}}
	for _, c := range existing {
		n.used[c.Name] = true
	}
	return n
}

func (n *namer) unique(name string) string {
	if !n.used[name] {
		n.used[name] = true
		return name
	}
	for k := 1; ; k++ {
		candidate := name + strconv.Itoa(k)
		if !n.used[candidate] {
			n.used[candidate] = true
			return candidate
		}
	}
}

// name returns a unique name for a column, or a fresh ColumnN name for a
// column without one.
func (n *namer) name(name string) string {
	if name == "" {
		return n.column()
	}
	return n.unique(name)
}

// column returns a fresh ColumnN name.
func (n *namer) column() string {
	for {
		n.next++
		candidate := "Column" + strconv.Itoa(n.next)
		if !n.used[candidate] {
			n.used[candidate] = true
			return candidate
		}
	}
}

// columnType parses a declared column type as results carry it; an empty
// name gives def.
func columnType(name string, def value.Type, at syntax.Node) (value.Type, error) {
	if name == "" {
		return def, nil
	}
	t, ok := value.ParseType(name)
	if !ok {
		return def, errorAt(at, "unknown type %s", name)
	}
	return outputType(t), nil
}
