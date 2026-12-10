package engine

import (
	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// MaxSeriesBins bounds the bins of one make-series.
const MaxSeriesBins = 100000

func (x *executor) makeSeries(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec := op.Body.(syntax.MakeSeriesSpec)
	axis, err := x.compile(spec.Axis, e)
	if err != nil {
		return nil, err
	}
	scalar := e.with(nil)
	var from, to, step any
	if spec.From != nil {
		c, err := x.compile(spec.From, scalar)
		if err != nil {
			return nil, err
		}
		from = c.eval(0)
	}
	if spec.To != nil {
		c, err := x.compile(spec.To, scalar)
		if err != nil {
			return nil, err
		}
		to = c.eval(0)
	}
	if spec.Step == nil {
		return nil, errorAt(op, "make-series needs a step")
	}
	c, err := x.compile(spec.Step, scalar)
	if err != nil {
		return nil, err
	}
	step = c.eval(0)
	// Positions on the axis as numbers.
	toNumber := func(v any) (float64, bool) {
		switch n := v.(type) {
		case value.DatetimeValue:
			return float64(n), true
		case value.TimespanValue:
			return float64(n), true
		}
		return toReal(v)
	}
	stepN, ok := toNumber(step)
	if !ok || stepN <= 0 {
		return nil, errorAt(spec.Step, "make-series needs a positive step")
	}
	af := axis.eval
	if from == nil || to == nil {
		var lo, hi float64
		found := false
		for i := 0; i < t.Rows; i++ {
			x.check()
			if n, ok := toNumber(af(i)); ok {
				if !found || n < lo {
					lo = n
				}
				if !found || n > hi {
					hi = n
				}
				found = true
			}
		}
		if !found {
			return limitTable(newTable(nil, nil, 0), 0), nil
		}
		if from == nil {
			from = fromNumber(lo-modFloor(lo, stepN), axis.typ)
		}
		if to == nil {
			to = fromNumber(hi+stepN, axis.typ)
			if !spec.Range {
				to = fromNumber(hi-modFloor(hi, stepN)+stepN, axis.typ)
			}
		}
	}
	start, ok1 := toNumber(from)
	end, ok2 := toNumber(to)
	if !ok1 || !ok2 {
		return nil, errorAt(op, "make-series bounds must match the axis type")
	}
	bins := int((end - start) / stepN)
	if spec.Range {
		bins++
	} else if start+float64(bins)*stepN < end {
		bins++
	}
	if bins < 0 {
		bins = 0
	}
	if bins > MaxSeriesBins {
		return nil, errorAt(op, "make-series would create more than %d bins; use a larger step", MaxSeriesBins)
	}
	by, err := x.assignments(spec.By, e)
	if err != nil {
		return nil, err
	}
	groups := x.group(t, by)
	x.charge(len(groups.first) * bins * max(1, len(spec.Items)))
	// Rows outside the axis range are dropped; the rest go to a group and
	// bin cell.
	cell := make([]int32, t.Rows)
	for i := 0; i < t.Rows; i++ {
		x.check()
		n, ok := toNumber(af(i))
		if !ok || n < start || (!spec.Range && n >= end) || (spec.Range && n > end) {
			cell[i] = -1
			continue
		}
		bin := int((n - start) / stepN)
		if bin >= bins {
			cell[i] = -1
			continue
		}
		cell[i] = groups.rowGroup[i]*int32(bins) + int32(bin)
	}
	out := &table.Table{Rows: len(groups.first)}
	names := newNamer(nil)
	for k, a := range by {
		name := a.name
		if name == "" {
			name = names.column()
		}
		out.Columns = append(out.Columns, table.Column{Name: names.unique(name), Type: outputType(a.expr.typ)})
		out.Vectors = append(out.Vectors, groups.keys[k])
	}
	for _, item := range spec.Items {
		collector := &aggCollector{}
		c, err := x.compile(item.Aggregation, &env{x: x, scope: e.scope, aggs: collector, inner: t})
		if err != nil {
			return nil, err
		}
		// A constant, such as other=-1, fills the bins that have rows.
		if c.agg == nil && !c.isConst {
			return nil, errorAt(item.Aggregation, "make-series needs an aggregation")
		}
		var def any = int64(0)
		if c.typ == value.Real {
			def = 0.0
		}
		if item.Default != nil {
			d, err := x.compile(item.Default, scalar)
			if err != nil {
				return nil, err
			}
			def = d.eval(0)
		}
		cells := len(groups.first) * bins
		states := make([][]aggregator, len(collector.items))
		for k := range states {
			states[k] = make([]aggregator, cells)
		}
		filled := make([]bool, cells)
		for i := 0; i < t.Rows; i++ {
			x.check()
			id := cell[i]
			if id < 0 {
				continue
			}
			filled[id] = true
			for k, item := range collector.items {
				if states[k][id] == nil {
					states[k][id] = item.factory()
				}
				states[k][id].add(int(i))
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
		series := make(table.Slice, len(groups.first))
		for g := range series {
			values := make([]any, bins)
			for b := range values {
				id := g*bins + b
				if filled[id] {
					values[b] = c.eval(id)
				} else {
					values[b] = def
				}
			}
			series[g] = values
		}
		name := item.Name
		if name == "" {
			name = c.name
		}
		out.Columns = append(out.Columns, table.Column{Name: names.unique(unquoteName(name)), Type: value.Dynamic})
		out.Vectors = append(out.Vectors, series)
	}
	axisValues := make([]any, bins)
	for b := range axisValues {
		axisValues[b] = fromNumber(start+float64(b)*stepN, axis.typ)
	}
	axisColumn := make(table.Slice, len(groups.first))
	for g := range axisColumn {
		axisColumn[g] = axisValues
	}
	out.Columns = append(out.Columns, table.Column{Name: names.unique(axis.name), Type: value.Dynamic})
	out.Vectors = append(out.Vectors, axisColumn)
	return out, nil
}

func modFloor(a, b float64) float64 {
	m := a - b*float64(int64(a/b))
	if m < 0 {
		m += b
	}
	return m
}

func fromNumber(n float64, t value.Type) any {
	switch t {
	case value.Datetime:
		return value.DatetimeValue(int64(n))
	case value.Timespan:
		return value.TimespanValue(int64(n))
	case value.Long, value.Int:
		return int64(n)
	}
	return n
}
