package engine

import (
	"github.com/kawijayaa/striem/next/internal/syntax"
	"github.com/kawijayaa/striem/next/internal/table"
	"github.com/kawijayaa/striem/next/internal/value"
)

type expansion struct {
	name string
	expr *cexpr
	typ  value.Type
}

func (x *executor) expansions(items []syntax.MvExpansion, e *env) ([]expansion, error) {
	var out []expansion
	for _, item := range items {
		c, err := x.compile(item.Expression, e)
		if err != nil {
			return nil, err
		}
		name := unquoteName(item.Name)
		if name == "" {
			name = c.name
		}
		if name == "" {
			return nil, errorAt(item.Expression, "name the expanded column: Name = expression")
		}
		typ := value.Dynamic
		if item.Type != "" {
			t, ok := value.ParseType(item.Type)
			if !ok {
				return nil, errorAt(item.Expression, "unknown type %s", item.Type)
			}
			typ = outputType(t)
		}
		out = append(out, expansion{name: name, expr: c, typ: typ})
	}
	return out, nil
}

// elements lists the values one row expands into.
func elements(v any, bagAsArray bool) []any {
	switch x := v.(type) {
	case []any:
		return x
	case value.Bag:
		keys := x.Keys()
		out := make([]any, len(keys))
		for k, key := range keys {
			if bagAsArray {
				out[k] = []any{key, x[key]}
			} else {
				out[k] = value.Bag{key: x[key]}
			}
		}
		return out
	case nil:
		return []any{nil}
	}
	return []any{v}
}

func (x *executor) mvExpand(t *table.Table, spec syntax.MvExpandSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	items, err := x.expansions(spec.Items, e)
	if err != nil {
		return nil, err
	}
	limit := int64(-1)
	if spec.Limit != nil {
		c, err := x.compile(spec.Limit, e.with(nil))
		if err != nil {
			return nil, err
		}
		limit, _ = toLong(c.eval(0))
	}
	bagAsArray := spec.Kind == "array"
	var rows []int32
	expanded := make([]table.Slice, len(items))
	var indexes table.Slice
	for i := 0; i < t.Rows; i++ {
		x.check()
		lists := make([][]any, len(items))
		longest := 0
		for k, item := range items {
			lists[k] = elements(item.expr.eval(i), bagAsArray)
			longest = max(longest, len(lists[k]))
		}
		if limit >= 0 && int64(longest) > limit {
			longest = int(limit)
		}
		for j := 0; j < longest; j++ {
			rows = append(rows, int32(i))
			for k := range items {
				var v any
				if j < len(lists[k]) {
					v = lists[k][j]
				}
				if items[k].typ != value.Dynamic {
					v = value.Convert(v, items[k].typ)
				}
				expanded[k] = append(expanded[k], v)
			}
			if spec.ItemIndex != "" {
				indexes = append(indexes, int64(j))
			}
		}
		if len(rows) > 0 && len(rows)%65536 == 0 {
			x.rowLimit(len(rows))
			x.charge(65536 * (len(items) + 1))
		}
	}
	x.rowLimit(len(rows))
	out := table.SelectTable(t, rows)
	out.Columns = append([]table.Column(nil), out.Columns...)
	for k, item := range items {
		vector := table.Vector(expanded[k])
		if expanded[k] == nil {
			vector = table.Slice{}
		}
		if index := out.Index(item.name); index >= 0 {
			out.Columns[index] = table.Column{Name: item.name, Type: item.typ}
			out.Vectors[index] = vector
		} else {
			out.Columns = append(out.Columns, table.Column{Name: item.name, Type: item.typ})
			out.Vectors = append(out.Vectors, vector)
		}
	}
	if spec.ItemIndex != "" {
		if indexes == nil {
			indexes = table.Slice{}
		}
		out.Columns = append(out.Columns, table.Column{Name: unquoteName(spec.ItemIndex), Type: value.Long})
		out.Vectors = append(out.Vectors, indexes)
	}
	return out, nil
}

func (x *executor) mvApply(t *table.Table, spec syntax.MvApplySpec, op *syntax.Operator, e *env) (*table.Table, error) {
	items, err := x.expansions(spec.Items, e)
	if err != nil {
		return nil, err
	}
	limit := int64(-1)
	if spec.Limit != nil {
		c, err := x.compile(spec.Limit, e.with(nil))
		if err != nil {
			return nil, err
		}
		limit, _ = toLong(c.eval(0))
	}
	var results []*table.Table
	var outerRows []int32
	for i := 0; i < t.Rows; i++ {
		x.check()
		lists := make([][]any, len(items))
		longest := 0
		for k, item := range items {
			lists[k] = elements(item.expr.eval(i), false)
			if v := item.expr.eval(i); v == nil {
				lists[k] = nil
			}
			longest = max(longest, len(lists[k]))
		}
		if limit >= 0 && int64(longest) > limit {
			longest = int(limit)
		}
		sub := &table.Table{Rows: longest}
		for k, c := range t.Columns {
			if itemNamed(items, c.Name) {
				continue
			}
			sub.Columns = append(sub.Columns, c)
			sub.Vectors = append(sub.Vectors, table.Const{Value: t.Vectors[k].Get(i), N: longest})
		}
		for k, item := range items {
			values := make(table.Slice, longest)
			for j := range values {
				if j < len(lists[k]) {
					values[j] = lists[k][j]
					if item.typ != value.Dynamic {
						values[j] = value.Convert(values[j], item.typ)
					}
				}
			}
			sub.Columns = append(sub.Columns, table.Column{Name: item.name, Type: item.typ})
			sub.Vectors = append(sub.Vectors, values)
		}
		if spec.ItemIndex != "" {
			values := make(table.Slice, longest)
			for j := range values {
				values[j] = int64(j)
			}
			sub.Columns = append(sub.Columns, table.Column{Name: unquoteName(spec.ItemIndex), Type: value.Long})
			sub.Vectors = append(sub.Vectors, values)
		}
		result := sub
		for k := range spec.Operators {
			if result, err = x.operator(result, &spec.Operators[k], e.scope); err != nil {
				return nil, err
			}
		}
		for j := 0; j < result.Rows; j++ {
			outerRows = append(outerRows, int32(i))
		}
		results = append(results, result)
		x.rowLimit(len(outerRows))
	}
	inner := unionTables(results, false)
	if len(results) == 0 {
		// No rows: keep the outer columns.
		return limitTable(t, 0), nil
	}
	out := &table.Table{Rows: len(outerRows)}
	for k, c := range t.Columns {
		if inner.Index(c.Name) >= 0 {
			continue
		}
		out.Columns = append(out.Columns, c)
		out.Vectors = append(out.Vectors, table.Select(t.Vectors[k], outerRows))
	}
	out.Columns = append(out.Columns, inner.Columns...)
	out.Vectors = append(out.Vectors, inner.Vectors...)
	return out, nil
}

func itemNamed(items []expansion, name string) bool {
	for _, item := range items {
		if item.name == name {
			return true
		}
	}
	return false
}
