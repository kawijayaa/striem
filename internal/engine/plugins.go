package engine

import (
	"net/netip"
	"slices"
	"sort"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// MaxPluginColumns bounds the columns bag_unpack and pivot create.
const MaxPluginColumns = 1000

func (x *executor) evaluate(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec, ok := op.Body.(syntax.EvaluateSpec)
	if !ok {
		return nil, errorAt(op, "evaluate needs a plugin call")
	}
	var out *table.Table
	var err error
	switch spec.Plugin {
	case "bag_unpack":
		out, err = x.bagUnpack(t, spec, op, e)
	case "pivot":
		out, err = x.pivot(t, spec, op, e)
	case "narrow":
		out, err = narrow(t), nil
	case "sequence_detect":
		out, err = x.sequenceDetect(t, spec, op, e)
	case "rows_near":
		out, err = x.rowsNear(t, spec, op, e)
	case "ipv4_lookup":
		out, err = x.ipv4Lookup(t, spec, op, e)
	default:
		return nil, errorAt(op, "the %s plugin is not supported", spec.Plugin)
	}
	if err != nil || !spec.HasSchema {
		return out, err
	}
	// An output schema selects, orders and types the columns.
	shaped := &table.Table{Rows: out.Rows}
	used := map[int]bool{}
	for _, c := range spec.Schema {
		typ, ok := value.ParseType(c.Type)
		if !ok {
			return nil, errorAt(op, "unknown type %s", c.Type)
		}
		typ = outputType(typ)
		name := unquoteName(c.Name)
		k := out.Index(name)
		var vector table.Vector = table.Const{N: out.Rows}
		if k >= 0 {
			used[k] = true
			vector = out.Vectors[k]
			if out.Columns[k].Type != typ {
				vector = table.Mapped{Base: vector, Fn: func(v any) any { return value.Convert(v, typ) }}
			}
		}
		shaped.Columns = append(shaped.Columns, table.Column{Name: name, Type: typ})
		shaped.Vectors = append(shaped.Vectors, vector)
	}
	if spec.Wildcard {
		// * keeps the input columns the plugin passes through, not the
		// ones it creates.
		var rest []table.Column
		var vectors []table.Vector
		for k, c := range out.Columns {
			if !used[k] && shaped.Index(c.Name) < 0 && t.Index(c.Name) >= 0 {
				rest = append(rest, c)
				vectors = append(vectors, out.Vectors[k])
			}
		}
		shaped.Columns = append(rest, shaped.Columns...)
		shaped.Vectors = append(vectors, shaped.Vectors...)
	}
	return shaped, nil
}

// rowsNear keeps the rows matching a predicate and the given numbers of
// rows before and after each.
func (x *executor) rowsNear(t *table.Table, spec syntax.EvaluateSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	if len(spec.Args) < 2 || len(spec.Args) > 3 {
		return nil, errorAt(op, "rows_near takes a predicate and one or two row counts")
	}
	pred, err := x.compile(spec.Args[0], e)
	if err != nil {
		return nil, err
	}
	var counts [2]int64
	for k := range counts {
		c, err := x.compile(spec.Args[min(k+1, len(spec.Args)-1)], e.with(nil))
		if err != nil {
			return nil, err
		}
		if n, ok := toLong(c.eval(0)); ok && n >= 0 {
			counts[k] = n
		} else {
			return nil, errorAt(op, "rows_near needs non-negative row counts")
		}
	}
	keep, last := make([]int32, 0), int64(-1)
	for i := 0; i < t.Rows; i++ {
		x.check()
		if !truthy(pred.eval(i)) {
			continue
		}
		for j := max(int64(i)-counts[0], last+1); j <= min(int64(i)+counts[1], int64(t.Rows)-1); j++ {
			keep = append(keep, int32(j))
			last = j
		}
	}
	return table.SelectTable(t, keep), nil
}

// ipv4Lookup joins each row to the lookup row whose IPv4 network holds
// its address, the longest prefix winning; extra keys must also be equal.
func (x *executor) ipv4Lookup(t *table.Table, spec syntax.EvaluateSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	var keys []syntax.Expression
	unmatched := false
	for _, a := range spec.Args {
		if named, ok := a.(*syntax.NamedExpression); ok && strings.EqualFold(unquoteName(named.Name), "return_unmatched") {
			c, err := x.compile(named.Value, e.with(nil))
			if err != nil {
				return nil, err
			}
			unmatched = truthy(c.eval(0))
		} else {
			keys = append(keys, a)
		}
	}
	if len(keys) < 3 {
		return nil, errorAt(op, "ipv4_lookup needs a lookup table, a source column and a lookup column")
	}
	lookup, err := x.tabularArgument(keys[0], e.scope)
	if err != nil {
		return nil, err
	}
	// The address columns come first; extra keys name a column of both.
	srcKeys := append([]syntax.Expression{keys[1]}, keys[3:]...)
	dstKeys := append([]syntax.Expression{keys[2]}, keys[3:]...)
	src, dst := make([]*cexpr, len(srcKeys)), make([]*cexpr, len(srcKeys))
	for k := range srcKeys {
		if src[k], err = x.compile(srcKeys[k], e); err == nil {
			dst[k], err = x.compile(dstKeys[k], e.with(lookup))
		}
		if err != nil {
			return nil, err
		}
	}
	networks := map[netip.Prefix][]int32{}
	for j := 0; j < lookup.Rows; j++ {
		if p, ok := ipv4(toStr(dst[0].eval(j))); ok {
			networks[p.Masked()] = append(networks[p.Masked()], int32(j))
		}
	}
	var left, right []int32
	for i := 0; i < t.Rows; i++ {
		x.check()
		match := int32(-1)
		if p, ok := ipv4(toStr(src[0].eval(i))); ok {
		search:
			for bits := 32; bits >= 0; bits-- {
				network, _ := p.Addr().Prefix(bits)
				for _, j := range networks[network] {
					equal := true
					for k := 1; k < len(src) && equal; k++ {
						equal = value.Equal(src[k].eval(i), dst[k].eval(int(j)))
					}
					if equal {
						match = j
						break search
					}
				}
			}
		}
		if match >= 0 || unmatched {
			left, right = append(left, int32(i)), append(right, match)
		}
	}
	x.charge(len(left) * (len(t.Columns) + len(lookup.Columns)))
	out := table.SelectTable(t, left)
	out.Columns = slices.Clone(out.Columns)
	for k, c := range lookup.Columns {
		if t.Index(c.Name) < 0 {
			out.Columns = append(out.Columns, c)
			out.Vectors = append(out.Vectors, table.Select(lookup.Vectors[k], right))
		}
	}
	return out, nil
}

func (x *executor) bagUnpack(t *table.Table, spec syntax.EvaluateSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	if len(spec.Args) == 0 {
		return nil, errorAt(op, "bag_unpack needs a dynamic column")
	}
	source, err := x.compile(spec.Args[0], e)
	if err != nil {
		return nil, err
	}
	prefix, conflict := "", "error"
	ignored := map[string]bool{}
	for k, a := range spec.Args[1:] {
		named, isNamed := a.(*syntax.NamedExpression)
		var c *cexpr
		if isNamed {
			c, err = x.compile(named.Value, e.with(nil))
		} else {
			c, err = x.compile(a, e.with(nil))
		}
		if err != nil {
			return nil, err
		}
		name := ""
		if isNamed {
			name = strings.ToLower(unquoteName(named.Name))
		} else {
			name = []string{"outputcolumnprefix", "columnsconflict", "ignoredproperties"}[min(k, 2)]
		}
		switch name {
		case "outputcolumnprefix":
			prefix = toStr(c.eval(0))
		case "columnsconflict":
			conflict = toStr(c.eval(0))
		case "ignoredproperties":
			if array, ok := c.eval(0).([]any); ok {
				for _, v := range array {
					ignored[toStr(v)] = true
				}
			}
		}
	}
	f := source.eval
	bags := make([]value.Bag, t.Rows)
	types := map[string]value.Type{}
	var keys []string
	for i := 0; i < t.Rows; i++ {
		x.check()
		bag, ok := f(i).(value.Bag)
		if !ok {
			continue
		}
		bags[i] = bag
		for k, v := range bag {
			if ignored[k] {
				continue
			}
			typ := value.StaticType(v)
			old, seen := types[k]
			switch {
			case !seen:
				if len(types) >= MaxPluginColumns {
					return nil, errorAt(op, "bag_unpack would create more than %d columns", MaxPluginColumns)
				}
				types[k] = typ
				keys = append(keys, k)
			case old == value.Null:
				types[k] = typ
			case typ != value.Null && old != typ:
				if old.Numeric() && typ.Numeric() {
					types[k] = value.Real
				} else {
					types[k] = value.Dynamic
				}
			}
		}
	}
	sort.Strings(keys)
	out := &table.Table{Rows: t.Rows}
	for k, c := range t.Columns {
		if source.column == k {
			continue
		}
		out.Columns = append(out.Columns, c)
		out.Vectors = append(out.Vectors, t.Vectors[k])
	}
	x.charge(t.Rows * len(keys))
	for _, key := range keys {
		name := prefix + key
		typ := types[key]
		if typ == value.Null {
			typ = value.Dynamic
		}
		values := make(table.Slice, t.Rows)
		for i, bag := range bags {
			if bag != nil {
				v := bag[key]
				if typ == value.Real {
					if n, ok := v.(int64); ok {
						v = float64(n)
					}
				}
				values[i] = v
			}
		}
		if index := out.Index(name); index >= 0 {
			switch conflict {
			case "replace_source":
				out.Columns[index] = table.Column{Name: name, Type: typ}
				out.Vectors[index] = values
			case "keep_source":
			default:
				return nil, errorAt(op, "bag_unpack: column %s already exists; set columnsConflict", name)
			}
			continue
		}
		out.Columns = append(out.Columns, table.Column{Name: name, Type: typ})
		out.Vectors = append(out.Vectors, values)
	}
	return out, nil
}

func (x *executor) pivot(t *table.Table, spec syntax.EvaluateSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	if len(spec.Args) == 0 {
		return nil, errorAt(op, "pivot needs a column")
	}
	pivotExpr, err := x.compile(spec.Args[0], e)
	if err != nil {
		return nil, err
	}
	if pivotExpr.column < 0 {
		return nil, errorAt(spec.Args[0], "pivot needs a column")
	}
	var aggNode syntax.Expression = &syntax.CallExpression{Function: &syntax.NameExpression{Name: "count"}}
	if len(spec.Args) > 1 {
		aggNode = spec.Args[1]
	}
	// Grouping columns: those given, or every column not pivoted or
	// aggregated.
	var byItems []syntax.Expression
	if len(spec.Args) > 2 {
		byItems = spec.Args[2:]
	} else {
		used := map[string]bool{t.Columns[pivotExpr.column].Name: true}
		collectNames(aggNode, used)
		for _, c := range t.Columns {
			if !used[c.Name] {
				byItems = append(byItems, &syntax.NameExpression{Name: c.Name})
			}
		}
	}
	by, err := x.assignments(byItems, e)
	if err != nil {
		return nil, err
	}
	groups := x.group(t, by)
	pivots := x.group(t, []assignment{{expr: pivotExpr}})
	if len(pivots.first) > MaxPluginColumns {
		return nil, errorAt(op, "pivot would create more than %d columns", MaxPluginColumns)
	}
	collector := &aggCollector{}
	agg, err := x.compile(aggNode, &env{x: x, scope: e.scope, aggs: collector, inner: t})
	if err != nil {
		return nil, err
	}
	if agg.agg == nil {
		return nil, errorAt(aggNode, "pivot needs an aggregation")
	}
	np := len(pivots.first)
	cells := len(groups.first) * np
	x.charge(cells * len(collector.items))
	states := make([][]aggregator, len(collector.items))
	for k := range states {
		states[k] = make([]aggregator, cells)
	}
	for i := 0; i < t.Rows; i++ {
		x.check()
		id := int(groups.rowGroup[i])*np + int(pivots.rowGroup[i])
		for k, item := range collector.items {
			if states[k][id] == nil {
				states[k][id] = item.factory()
			}
			states[k][id].add(i)
		}
	}
	collector.results = make([][]any, len(states))
	for k := range states {
		results := make([]any, cells)
		for id, s := range states[k] {
			if s != nil {
				results[id] = s.result()
			}
		}
		collector.results[k] = results
	}
	out := &table.Table{Rows: len(groups.first)}
	names := newNamer(nil)
	for k, a := range by {
		out.Columns = append(out.Columns, table.Column{Name: names.unique(a.name), Type: a.expr.typ})
		out.Vectors = append(out.Vectors, groups.keys[k])
	}
	order := make([]int, np)
	for p := range order {
		order[p] = p
	}
	sort.Slice(order, func(a, b int) bool {
		return value.ToString(pivots.keys[0].Get(order[a])) < value.ToString(pivots.keys[0].Get(order[b]))
	})
	for _, p := range order {
		values := make(table.Slice, len(groups.first))
		for g := range values {
			if v := agg.eval(g*np + p); v != nil {
				values[g] = v
			} else if agg.typ == value.Long {
				values[g] = int64(0)
			}
		}
		name := value.ToString(pivots.keys[0].Get(p))
		out.Columns = append(out.Columns, table.Column{Name: names.unique(name), Type: agg.typ})
		out.Vectors = append(out.Vectors, values)
	}
	return out, nil
}

func collectNames(node syntax.Expression, names map[string]bool) {
	switch n := node.(type) {
	case *syntax.NameExpression:
		names[unquoteName(n.Name)] = true
	case *syntax.CallExpression:
		for _, a := range n.Args {
			collectNames(a, names)
		}
	case *syntax.BinaryExpression:
		collectNames(n.Left, names)
		collectNames(n.Right, names)
	case *syntax.UnaryExpression:
		collectNames(n.Operand, names)
	}
}

func narrow(t *table.Table) *table.Table {
	n := t.Rows * len(t.Columns)
	rows, columns, values := make(table.Slice, 0, n), make(table.Slice, 0, n), make(table.Slice, 0, n)
	for i := 0; i < t.Rows; i++ {
		for k, c := range t.Columns {
			rows = append(rows, int64(i))
			columns = append(columns, c.Name)
			values = append(values, value.ToString(t.Vectors[k].Get(i)))
		}
	}
	return newTable([]table.Column{{Name: "Row", Type: value.Long}, {Name: "Column", Type: value.String}, {Name: "Value", Type: value.String}},
		[]table.Vector{rows, columns, values}, len(rows))
}
