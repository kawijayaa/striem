package engine

import (
	"container/heap"
	"sort"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// grouping assigns rows to groups of equal keys.
type grouping struct {
	rowGroup []int32
	first    []int32
	keys     []table.Vector
}

func (x *executor) group(t *table.Table, keys []assignment) *grouping {
	g := &grouping{rowGroup: make([]int32, t.Rows)}
	x.charge(t.Rows / 4)
	if len(keys) == 0 {
		if t.Rows > 0 {
			g.first = []int32{0}
		}
		return g
	}
	evals := make([]evalFn, len(keys))
	stringKey := make([]bool, len(keys))
	for k, a := range keys {
		evals[k] = a.expr.eval
		stringKey[k] = a.expr.typ == value.String
	}
	values := make([]table.Slice, len(keys))
	index := map[string]int32{}
	var key []byte
	row := make([]any, len(keys))
	for i := 0; i < t.Rows; i++ {
		x.check()
		key = key[:0]
		for k, f := range evals {
			v := f(i)
			if v == nil && stringKey[k] {
				v = ""
			}
			row[k] = v
			key = value.HashKey(key, v)
		}
		id, ok := index[string(key)]
		if !ok {
			id = int32(len(g.first))
			index[string(key)] = id
			g.first = append(g.first, int32(i))
			for k := range keys {
				values[k] = append(values[k], row[k])
			}
			x.charge(len(keys) + 2)
		}
		g.rowGroup[i] = id
	}
	g.keys = make([]table.Vector, len(keys))
	for k := range keys {
		if values[k] == nil {
			values[k] = table.Slice{}
		}
		if keys[k].expr.typ == value.Real {
			for i, v := range values[k] {
				if n, ok := v.(int64); ok {
					values[k][i] = float64(n)
				}
			}
		}
		g.keys[k] = values[k]
	}
	return g
}

func (x *executor) summarize(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec := op.Body.(syntax.SummarizeSpec)
	by, err := x.assignments(spec.By, e)
	if err != nil {
		return nil, err
	}
	collector := &aggCollector{}
	aggEnv := &env{x: x, scope: e.scope, aggs: collector, inner: t}
	type output struct {
		names []string
		expr  *cexpr
		node  syntax.Expression
		tuple *aggItem
	}
	var outputs []output
	for _, item := range spec.Aggregates {
		var names []string
		node := item
		switch n := item.(type) {
		case *syntax.NamedExpression:
			names, node = []string{unquoteName(n.Name)}, n.Value
		case *syntax.CompoundNamedExpression:
			for _, name := range n.Names {
				names = append(names, unquoteName(name))
			}
			node = n.Value
		}
		before := len(collector.items)
		c, err := x.compile(node, aggEnv)
		if err != nil {
			return nil, err
		}
		if c.agg == nil {
			return nil, errorAt(node, "summarize needs an aggregation such as count() or sum()")
		}
		o := output{names: names, expr: c, node: node}
		// A bare tuple aggregation, such as arg_max(x, *), produces
		// several columns.
		if len(collector.items) == before+1 {
			item := collector.items[before]
			if call, ok := node.(*syntax.CallExpression); ok && call == item.call {
				switch item.name {
				case "arg_max", "argmax", "arg_min", "argmin", "take_any", "any", "take_anyif", "anyif", "percentiles", "percentilesw":
					o.tuple = item
				}
			}
		}
		outputs = append(outputs, o)
	}
	groups := x.group(t, by)
	ngroups := len(groups.first)
	if len(by) == 0 && ngroups == 0 {
		ngroups = 1
		groups.first = []int32{-1}
	}
	// Accumulate.
	states := make([][]aggregator, len(collector.items))
	for k, item := range collector.items {
		states[k] = make([]aggregator, ngroups)
		for g := range states[k] {
			states[k][g] = item.factory()
		}
	}
	x.charge(ngroups * len(collector.items))
	for i := 0; i < t.Rows; i++ {
		x.check()
		g := groups.rowGroup[i]
		for k := range states {
			states[k][g].add(i)
		}
	}
	collector.results = make([][]any, len(states))
	for k := range states {
		results := make([]any, ngroups)
		for g, s := range states[k] {
			results[g] = s.result()
		}
		collector.results[k] = results
		states[k] = nil
	}
	out := &table.Table{Rows: ngroups}
	names := newNamer(nil)
	for k, a := range by {
		name := a.name
		if name == "" {
			name = names.column()
		} else {
			name = names.unique(name)
		}
		out.Columns = append(out.Columns, table.Column{Name: name, Type: outputType(a.expr.typ)})
		out.Vectors = append(out.Vectors, groups.keys[k])
	}
	byNames := map[string]bool{}
	for _, c := range out.Columns {
		byNames[c.Name] = true
	}
	for _, o := range outputs {
		if o.tuple != nil {
			results := collector.results[indexOf(collector.items, o.tuple)]
			columns := o.tuple.columns
			if strings.HasPrefix(o.tuple.name, "percentiles") {
				args := o.tuple.call.Args
				columns = nil
				base := "percentile_" + o.expr.name
				if first, ok := args[0].(*syntax.NameExpression); ok {
					base = "percentile_" + unquoteName(first.Name)
				} else if c, err := x.compile(args[0], e); err == nil && c.name != "" {
					base = "percentile_" + c.name
				}
				typ := value.Real
				if c, err := x.compile(args[0], e); err == nil {
					typ = c.typ
				}
				from := 1
				if o.tuple.name == "percentilesw" {
					from = 2 // after the weight
				}
				for _, a := range args[from:] {
					columns = append(columns, table.Column{Name: base + "_" + strings.ReplaceAll(syntaxText(a), ".", "_"), Type: typ})
				}
			}
			star := hasStar(o.tuple.call)
			emitted := map[string]bool{}
			for c, column := range columns {
				name := column.Name
				if c < len(o.names) {
					name = o.names[c]
				} else if star && (byNames[name] || emitted[name]) {
					// * repeats the by columns and the arguments.
					continue
				}
				emitted[name] = true
				vector := make(table.Slice, ngroups)
				for g := range vector {
					if tuple, ok := results[g].([]any); ok && c < len(tuple) {
						vector[g] = tuple[c]
					}
				}
				out.Columns = append(out.Columns, table.Column{Name: names.unique(name), Type: outputType(column.Type)})
				out.Vectors = append(out.Vectors, vector)
			}
			continue
		}
		name := o.expr.name
		if len(o.names) > 0 {
			name = o.names[0]
		}
		if name == "" {
			name = names.column()
		} else {
			name = names.unique(name)
		}
		vector := make(table.Slice, ngroups)
		for g := range vector {
			vector[g] = o.expr.eval(g)
		}
		if o.expr.typ == value.Real {
			for g, v := range vector {
				if n, ok := v.(int64); ok {
					vector[g] = float64(n)
				}
			}
		}
		out.Columns = append(out.Columns, table.Column{Name: name, Type: outputType(o.expr.typ)})
		out.Vectors = append(out.Vectors, vector)
	}
	return out, nil
}

func hasStar(call *syntax.CallExpression) bool {
	for _, a := range call.Args {
		if _, ok := a.(*syntax.StarExpression); ok {
			return true
		}
	}
	return false
}

func indexOf(items []*aggItem, item *aggItem) int {
	for k, candidate := range items {
		if candidate == item {
			return k
		}
	}
	return -1
}

// syntaxText renders a literal argument for a column name.
func syntaxText(e syntax.Expression) string {
	if l, ok := e.(*syntax.LiteralExpression); ok {
		return l.Text
	}
	return "x"
}

// sortKey is one compiled sort expression.
type sortKey struct {
	values     table.Slice
	descending bool
	nullsFirst bool
	stringy    bool
}

func (x *executor) sortKeys(t *table.Table, items []syntax.OrderedExpression, e *env) ([]sortKey, error) {
	keys := make([]sortKey, len(items))
	for k, item := range items {
		c, err := x.compile(item.Expression, e)
		if err != nil {
			return nil, err
		}
		if c.agg != nil {
			return nil, errorAt(item.Expression, "aggregations are only allowed in summarize")
		}
		keys[k] = sortKey{
			values:     table.Materialize(x.materialize(c, t.Rows)),
			descending: !strings.HasSuffix(item.Direction, "asc"),
			nullsFirst: item.Nulls == "first",
			stringy:    c.typ == value.String,
		}
	}
	return keys, nil
}

func compareRows(keys []sortKey, a, b int32) int {
	for _, k := range keys {
		va, vb := k.values[a], k.values[b]
		if k.stringy {
			if va == nil {
				va = ""
			}
			if vb == nil {
				vb = ""
			}
		}
		if va == nil || vb == nil {
			if va == nil && vb == nil {
				continue
			}
			if (va == nil) == k.nullsFirst {
				return -1
			}
			return 1
		}
		c := value.Compare(va, vb)
		if c == 0 {
			continue
		}
		if k.descending {
			return -c
		}
		return c
	}
	return 0
}

// sort orders rows; limit >= 0 keeps only the first rows, as top does.
func (x *executor) sort(t *table.Table, items []syntax.OrderedExpression, e *env, limit int) (*table.Table, error) {
	keys, err := x.sortKeys(t, items, e)
	if err != nil {
		return nil, err
	}
	if limit >= 0 && limit < t.Rows/4 {
		h := &rowHeap{keys: keys}
		for i := 0; i < t.Rows; i++ {
			x.check()
			if h.Len() < limit {
				heap.Push(h, int32(i))
			} else if limit > 0 && compareRows(keys, int32(i), h.rows[0]) < 0 {
				h.rows[0] = int32(i)
				heap.Fix(h, 0)
			}
		}
		rows := h.rows
		sort.SliceStable(rows, func(a, b int) bool {
			c := compareRows(keys, rows[a], rows[b])
			return c < 0 || (c == 0 && rows[a] < rows[b])
		})
		return table.SelectTable(t, rows), nil
	}
	order := make([]int32, t.Rows)
	for i := range order {
		order[i] = int32(i)
	}
	x.charge(t.Rows / 2)
	sort.SliceStable(order, func(a, b int) bool {
		x.check()
		return compareRows(keys, order[a], order[b]) < 0
	})
	if limit >= 0 && limit < len(order) {
		order = order[:limit]
	}
	return table.SelectTable(t, order), nil
}

// rowHeap is a max-heap of the rows kept by top: its root is the row that
// sorts last.
type rowHeap struct {
	keys []sortKey
	rows []int32
}

func (h *rowHeap) Len() int { return len(h.rows) }
func (h *rowHeap) Less(a, b int) bool {
	c := compareRows(h.keys, h.rows[a], h.rows[b])
	return c > 0 || (c == 0 && h.rows[a] > h.rows[b])
}
func (h *rowHeap) Swap(a, b int) { h.rows[a], h.rows[b] = h.rows[b], h.rows[a] }
func (h *rowHeap) Push(v any)    { h.rows = append(h.rows, v.(int32)) }
func (h *rowHeap) Pop() any {
	v := h.rows[len(h.rows)-1]
	h.rows = h.rows[:len(h.rows)-1]
	return v
}
