package engine

import (
	"slices"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

type expansion struct {
	name string
	expr *cexpr
	typ  value.Type
}

// expansions compiles the expanded items and the limit, -1 without one.
func (x *executor) expansions(items []syntax.MvExpansion, limitExpr syntax.Expression, e *env) ([]expansion, int64, error) {
	var out []expansion
	for _, item := range items {
		c, err := x.compile(item.Expression, e)
		if err != nil {
			return nil, 0, err
		}
		name := unquoteName(item.Name)
		if name == "" {
			name = c.name
		}
		if name == "" {
			return nil, 0, errorAt(item.Expression, "name the expanded column: Name = expression")
		}
		typ, err := columnType(item.Type, value.Dynamic, item.Expression)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, expansion{name: name, expr: c, typ: typ})
	}
	limit := int64(-1)
	if limitExpr != nil {
		v, err := x.scalar(limitExpr, e)
		if err != nil {
			return nil, 0, err
		}
		limit, _ = toLong(v)
	}
	return out, limit, nil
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

// expandRow lists what each item of row i expands into, and how many rows
// that makes. A null expands into one null unless nullIsEmpty.
func expandRow(items []expansion, i int, limit int64, bagAsArray, nullIsEmpty bool) ([][]any, int) {
	lists := make([][]any, len(items))
	longest := 0
	for k, item := range items {
		if v := item.expr.eval(i); v != nil || !nullIsEmpty {
			lists[k] = elements(v, bagAsArray)
		}
		longest = max(longest, len(lists[k]))
	}
	if limit >= 0 && int64(longest) > limit {
		longest = int(limit)
	}
	return lists, longest
}

// chargeExpansion accounts for one row's n expanded rows, before they are
// built, given how many rows there will be in all.
func (x *executor) chargeExpansion(total, n int, lists [][]any) {
	x.rowLimit(total)
	x.charge(n * (len(lists) + 1))
	for _, list := range lists {
		for _, v := range list[:min(n, len(list))] {
			x.chargeValue(v)
		}
	}
}

// at returns an item's value in expanded row j, of the item's type.
func (item expansion) at(list []any, j int) any {
	if j >= len(list) {
		return nil
	}
	if item.typ != value.Dynamic {
		return value.Convert(list[j], item.typ)
	}
	return list[j]
}

func (x *executor) mvExpand(t *table.Table, spec syntax.MvExpandSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	items, limit, err := x.expansions(spec.Items, spec.Limit, e)
	if err != nil {
		return nil, err
	}
	var rows []int32
	expanded := make([]table.Slice, len(items))
	var indexes table.Slice
	for i := 0; i < t.Rows; i++ {
		x.check()
		lists, n := expandRow(items, i, limit, spec.Kind == "array", false)
		x.chargeExpansion(len(rows)+n, n, lists)
		for j := 0; j < n; j++ {
			rows = append(rows, int32(i))
			for k, item := range items {
				expanded[k] = append(expanded[k], item.at(lists[k], j))
			}
			if spec.ItemIndex != "" {
				indexes = append(indexes, int64(j))
			}
		}
	}
	out := table.SelectTable(t, rows)
	out.Columns = slices.Clone(out.Columns)
	for k, item := range items {
		out.Set(table.Column{Name: item.name, Type: item.typ}, orEmpty(expanded[k]))
	}
	if spec.ItemIndex != "" {
		out.Add(table.Column{Name: unquoteName(spec.ItemIndex), Type: value.Long}, orEmpty(indexes))
	}
	return out, nil
}

func (x *executor) mvApply(t *table.Table, spec syntax.MvApplySpec, op *syntax.Operator, e *env) (*table.Table, error) {
	items, limit, err := x.expansions(spec.Items, spec.Limit, e)
	if err != nil {
		return nil, err
	}
	var results []*table.Table
	var outerRows []int32
	for i := 0; i < t.Rows; i++ {
		x.check()
		lists, n := expandRow(items, i, limit, false, true)
		x.chargeExpansion(len(outerRows)+n, n, lists)
		sub := &table.Table{Rows: n}
		for k, c := range t.Columns {
			if !slices.ContainsFunc(items, func(item expansion) bool { return item.name == c.Name }) {
				sub.Add(c, table.Const{Value: t.Vectors[k].Get(i), N: n})
			}
		}
		for k, item := range items {
			sub.Add(table.Column{Name: item.name, Type: item.typ}, sliceOf(n, func(j int) any { return item.at(lists[k], j) }))
		}
		if spec.ItemIndex != "" {
			indexes := sliceOf(n, func(j int) any { return int64(j) })
			sub.Add(table.Column{Name: unquoteName(spec.ItemIndex), Type: value.Long}, indexes)
		}
		result, err := x.operators(sub, spec.Operators, e.scope)
		if err != nil {
			return nil, err
		}
		for j := 0; j < result.Rows; j++ {
			outerRows = append(outerRows, int32(i))
		}
		results = append(results, result)
		x.charge(8 + 2*len(result.Columns))
		x.rowLimit(len(outerRows))
	}
	if len(results) == 0 {
		// No rows: keep the outer columns.
		return limitTable(t, 0), nil
	}
	inner := unionTables(results, false)
	out := &table.Table{Rows: len(outerRows)}
	for k, c := range t.Columns {
		if inner.Index(c.Name) < 0 {
			out.Add(c, table.Select(t.Vectors[k], outerRows))
		}
	}
	out.Columns = append(out.Columns, inner.Columns...)
	out.Vectors = append(out.Vectors, inner.Vectors...)
	return out, nil
}
