package engine

import (
	"sort"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

const maxSequenceSteps = 16

// sequenceDetect finds every chain of rows matching the step predicates in
// order, with equal dimensions, each step strictly later than the previous
// one, at most MaxStepWindow after it and at most MaxSpan after the first.
func (x *executor) sequenceDetect(t *table.Table, spec syntax.EvaluateSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	if len(spec.Args) < 4 {
		return nil, errorAt(op, "sequence_detect needs a timeline column, a step window, a span and step predicates")
	}
	timeline, err := x.compile(spec.Args[0], e)
	if err != nil {
		return nil, err
	}
	if timeline.typ != value.Datetime || timeline.column < 0 {
		return nil, errorAt(spec.Args[0], "sequence_detect's timeline must be a datetime column")
	}
	scalar := e.with(nil)
	windowC, err := x.compile(spec.Args[1], scalar)
	if err != nil {
		return nil, err
	}
	spanC, err := x.compile(spec.Args[2], scalar)
	if err != nil {
		return nil, err
	}
	window, ok1 := windowC.eval(0).(value.TimespanValue)
	span, ok2 := spanC.eval(0).(value.TimespanValue)
	if !ok1 || !ok2 {
		return nil, errorAt(op, "sequence_detect's windows must be timespans")
	}
	type part struct {
		name string
		expr *cexpr
	}
	var steps, dims []part
	for k, arg := range spec.Args[3:] {
		name, node := "", arg
		if named, ok := arg.(*syntax.NamedExpression); ok {
			name, node = unquoteName(named.Name), named.Value
		}
		c, err := x.compile(node, e)
		if err != nil {
			return nil, err
		}
		if c.typ == value.Bool && len(dims) == 0 {
			if name == "" {
				name = "Expr" + itoa(k+1)
			}
			steps = append(steps, part{name, c})
			continue
		}
		if name == "" {
			name = c.name
		}
		if name == "" {
			return nil, errorAt(arg, "sequence_detect dimensions must be columns or named expressions")
		}
		dims = append(dims, part{name, c})
	}
	if len(steps) == 0 || len(steps) > maxSequenceSteps {
		return nil, errorAt(op, "sequence_detect needs 1 to %d step predicates", maxSequenceSteps)
	}
	var dimKeys []assignment
	for _, d := range dims {
		dimKeys = append(dimKeys, assignment{name: d.name, expr: d.expr})
	}
	groups := x.group(t, dimKeys)
	// Rows matching each step, per dimension group, in time order.
	type event struct {
		time value.DatetimeValue
		row  int32
	}
	matches := make([]map[int32][]event, len(steps))
	for k := range matches {
		matches[k] = map[int32][]event{}
	}
	tf := timeline.eval
	for i := 0; i < t.Rows; i++ {
		x.check()
		at, ok := tf(i).(value.DatetimeValue)
		if !ok {
			continue
		}
		g := groups.rowGroup[i]
		for k, s := range steps {
			if truthy(s.expr.eval(i)) {
				matches[k][g] = append(matches[k][g], event{at, int32(i)})
			}
		}
	}
	for k := range matches {
		for g := range matches[k] {
			list := matches[k][g]
			sort.SliceStable(list, func(a, b int) bool { return list[a].time < list[b].time })
		}
	}
	var groupOut []int32
	times := make([]table.Slice, len(steps))
	var durations table.Slice
	chain := make([]value.DatetimeValue, len(steps))
	var walk func(g int32, step int) bool
	walk = func(g int32, step int) bool {
		if step == len(steps) {
			groupOut = append(groupOut, g)
			for k := range steps {
				times[k] = append(times[k], chain[k])
			}
			durations = append(durations, value.TimespanValue(int64(chain[len(steps)-1])-int64(chain[0])))
			x.rowLimit(len(groupOut))
			if len(groupOut)%4096 == 0 {
				x.charge(4096 * (len(steps) + 2))
			}
			return true
		}
		for _, ev := range matches[step][g] {
			x.check()
			if step > 0 {
				previous := chain[step-1]
				if ev.time <= previous || int64(ev.time)-int64(previous) > int64(window) || int64(ev.time)-int64(chain[0]) > int64(span) {
					continue
				}
			}
			chain[step] = ev.time
			walk(g, step+1)
		}
		return true
	}
	for g := range groups.first {
		walk(int32(g), 0)
	}
	out := &table.Table{Rows: len(groupOut)}
	timelineName := t.Columns[timeline.column].Name
	for k, d := range dims {
		out.Columns = append(out.Columns, table.Column{Name: d.name, Type: d.expr.typ})
		out.Vectors = append(out.Vectors, table.Select(groups.keys[k], groupOut))
	}
	for k, s := range steps {
		if times[k] == nil {
			times[k] = table.Slice{}
		}
		values := make(table.Slice, len(times[k]))
		copy(values, times[k])
		out.Columns = append(out.Columns, table.Column{Name: s.name + "_" + timelineName, Type: value.Datetime})
		out.Vectors = append(out.Vectors, values)
	}
	if durations == nil {
		durations = table.Slice{}
	}
	out.Columns = append(out.Columns, table.Column{Name: "Duration", Type: value.Timespan})
	out.Vectors = append(out.Vectors, durations)
	// Order by the first step's time.
	order := make([]int32, out.Rows)
	for i := range order {
		order[i] = int32(i)
	}
	first := len(dims)
	sort.SliceStable(order, func(a, b int) bool {
		return value.Compare(out.Vectors[first].Get(int(order[a])), out.Vectors[first].Get(int(order[b]))) < 0
	})
	return table.SelectTable(out, order), nil
}

// topNested ranks values level by level.
func (x *executor) topNested(t *table.Table, spec syntax.TopNestedSpec, e *env) (*table.Table, error) {
	type level struct {
		count    int64
		hasN     bool
		value    *cexpr
		name     string
		others   any
		hasOther bool
		agg      syntax.Expression
		aggName  string
		asc      bool
	}
	var levels []level
	for k, l := range spec.Levels {
		lv := level{asc: l.Ascending}
		if l.Count != nil {
			c, err := x.compile(l.Count, e.with(nil))
			if err != nil {
				return nil, err
			}
			lv.count, _ = toLong(c.eval(0))
			lv.hasN = true
		}
		valueNode := l.Value
		if named, ok := valueNode.(*syntax.NamedExpression); ok {
			lv.name, valueNode = unquoteName(named.Name), named.Value
		}
		c, err := x.compile(valueNode, e)
		if err != nil {
			return nil, err
		}
		lv.value = c
		if lv.name == "" {
			lv.name = c.name
		}
		if lv.name == "" {
			lv.name = "Column" + itoa(k+1)
		}
		if l.Others != nil {
			o, err := x.compile(l.Others, e.with(nil))
			if err != nil {
				return nil, err
			}
			lv.others, lv.hasOther = o.eval(0), true
		}
		aggNode := l.Aggregation
		if named, ok := aggNode.(*syntax.NamedExpression); ok {
			lv.aggName, aggNode = unquoteName(named.Name), named.Value
		}
		lv.agg = aggNode
		if lv.aggName == "" {
			lv.aggName = "aggregated_" + lv.name
		}
		levels = append(levels, lv)
	}
	outValues := make([]table.Slice, len(levels)*2)
	var recurse func(rows []int32, depth int, prefix []any) error
	recurse = func(rows []int32, depth int, prefix []any) error {
		if depth == len(levels) {
			for k, v := range prefix {
				outValues[k] = append(outValues[k], v)
			}
			x.rowLimit(len(outValues[0]))
			return nil
		}
		lv := levels[depth]
		sub := table.SelectTable(t, rows)
		subEnv := e.with(sub)
		keyExpr, err := x.compile(spec.Levels[depth].Value, subEnv)
		if named, ok := spec.Levels[depth].Value.(*syntax.NamedExpression); ok {
			keyExpr, err = x.compile(named.Value, subEnv)
		}
		if err != nil {
			return err
		}
		groups := x.group(sub, []assignment{{expr: keyExpr}})
		collector := &aggCollector{}
		agg, err := x.compile(lv.agg, &env{x: x, scope: e.scope, aggs: collector, inner: sub})
		if err != nil {
			return err
		}
		if agg.agg == nil {
			return errorAt(lv.agg, "top-nested needs an aggregation")
		}
		ng := len(groups.first)
		states := make([][]aggregator, len(collector.items))
		for k, item := range collector.items {
			states[k] = make([]aggregator, ng)
			for g := range states[k] {
				states[k][g] = item.factory()
			}
		}
		members := make([][]int32, ng)
		for i := 0; i < sub.Rows; i++ {
			g := groups.rowGroup[i]
			members[g] = append(members[g], rows[i])
			for k := range states {
				states[k][g].add(i)
			}
		}
		collector.results = make([][]any, len(states))
		for k := range states {
			collector.results[k] = make([]any, ng)
			for g, s := range states[k] {
				collector.results[k][g] = s.result()
			}
		}
		order := make([]int, ng)
		for g := range order {
			order[g] = g
		}
		sort.SliceStable(order, func(a, b int) bool {
			c := value.Compare(agg.eval(order[a]), agg.eval(order[b]))
			if lv.asc {
				return c < 0
			}
			return c > 0
		})
		limit := ng
		if lv.hasN && int(lv.count) < limit {
			limit = int(lv.count)
		}
		for _, g := range order[:limit] {
			next := append(append([]any(nil), prefix...), groups.keys[0].Get(g), agg.eval(g))
			if err := recurse(members[g], depth+1, next); err != nil {
				return err
			}
		}
		if lv.hasOther && limit < ng {
			var rest []int32
			for _, g := range order[limit:] {
				rest = append(rest, members[g]...)
			}
			sort.Slice(rest, func(a, b int) bool { return rest[a] < rest[b] })
			restTable := table.SelectTable(t, rest)
			collector2 := &aggCollector{}
			agg2, err := x.compile(lv.agg, &env{x: x, scope: e.scope, aggs: collector2, inner: restTable})
			if err != nil {
				return err
			}
			collector2.results = make([][]any, len(collector2.items))
			for k, item := range collector2.items {
				s := item.factory()
				for i := 0; i < restTable.Rows; i++ {
					s.add(i)
				}
				collector2.results[k] = []any{s.result()}
			}
			next := append(append([]any(nil), prefix...), lv.others, agg2.eval(0))
			for depthRest := depth + 1; depthRest < len(levels); depthRest++ {
				next = append(next, nil, nil)
			}
			for k, v := range next {
				outValues[k] = append(outValues[k], v)
			}
		}
		return nil
	}
	all := make([]int32, t.Rows)
	for i := range all {
		all[i] = int32(i)
	}
	if err := recurse(all, 0, nil); err != nil {
		return nil, err
	}
	out := &table.Table{}
	if len(outValues) > 0 {
		out.Rows = len(outValues[0])
	}
	names := newNamer(nil)
	for k, lv := range levels {
		aggType := value.Dynamic
		collector := &aggCollector{}
		if c, err := x.compile(lv.agg, &env{x: x, scope: e.scope, aggs: collector, inner: t}); err == nil {
			aggType = outputType(c.typ)
		}
		for j, column := range []table.Column{{Name: lv.name, Type: outputType(lv.value.typ)}, {Name: lv.aggName, Type: aggType}} {
			values := outValues[k*2+j]
			if values == nil {
				values = table.Slice{}
			}
			out.Columns = append(out.Columns, table.Column{Name: names.unique(column.Name), Type: column.Type})
			out.Vectors = append(out.Vectors, values)
		}
	}
	return out, nil
}

func (x *executor) topHitters(t *table.Table, spec syntax.TopHittersSpec, e *env) (*table.Table, error) {
	count, err := x.compile(spec.Count, e.with(nil))
	if err != nil {
		return nil, err
	}
	n, _ := toLong(count.eval(0))
	key, err := x.compile(spec.Value, e)
	if err != nil {
		return nil, err
	}
	groups := x.group(t, []assignment{{expr: key}})
	totals := make([]any, len(groups.first))
	name := "approximate_count_" + key.name
	typ := value.Long
	var weight *cexpr
	if spec.By != nil {
		if weight, err = x.compile(spec.By, e); err != nil {
			return nil, err
		}
		name = "approximate_sum_" + weight.name
		typ = weight.typ
	}
	for i := 0; i < t.Rows; i++ {
		g := groups.rowGroup[i]
		var v any = int64(1)
		if weight != nil {
			v = weight.eval(i)
		}
		if totals[g] == nil {
			totals[g] = v
		} else {
			totals[g] = arith("+", totals[g], v)
		}
	}
	order := make([]int32, len(groups.first))
	for g := range order {
		order[g] = int32(g)
	}
	sort.SliceStable(order, func(a, b int) bool { return value.Compare(totals[order[a]], totals[order[b]]) > 0 })
	if int(n) < len(order) {
		order = order[:n]
	}
	keys, sums := make(table.Slice, len(order)), make(table.Slice, len(order))
	for k, g := range order {
		keys[k], sums[k] = groups.keys[0].Get(int(g)), totals[g]
	}
	keyName := key.name
	if keyName == "" {
		keyName = "Column1"
	}
	return newTable([]table.Column{{Name: keyName, Type: key.typ}, {Name: name, Type: typ}}, []table.Vector{keys, sums}, len(order)), nil
}

// MaxPartitions bounds the partitions partition runs a subquery for.
const MaxPartitions = 1000

func (x *executor) partition(t *table.Table, spec syntax.PartitionSpec, op *syntax.Operator, sc *scope) (*table.Table, error) {
	key := t.Index(unquoteName(spec.Key))
	if key < 0 {
		return nil, errorAt(op, "unknown column '%s'", unquoteName(spec.Key))
	}
	e := &env{x: x, scope: sc, t: t}
	groups := x.group(t, []assignment{{expr: e.column(t.Columns[key].Name)}})
	if len(groups.first) > MaxPartitions {
		return nil, errorAt(op, "partition supports at most %d partitions", MaxPartitions)
	}
	members := make([][]int32, len(groups.first))
	for i, g := range groups.rowGroup {
		members[g] = append(members[g], int32(i))
	}
	var results []*table.Table
	for g, rows := range members {
		part := table.SelectTable(t, rows)
		var result *table.Table
		var err error
		if spec.WithSource {
			inner := newScope(sc)
			inner.vars[t.Columns[key].Name] = &binding{kind: bindScalar, value: groups.keys[0].Get(g), typ: t.Columns[key].Type}
			result, err = x.pipeline(spec.Body, inner)
		} else {
			result = part
			for k := range spec.Body.Operators {
				if result, err = x.operator(result, &spec.Body.Operators[k], sc); err != nil {
					break
				}
			}
		}
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	if len(results) == 0 {
		return limitTable(t, 0), nil
	}
	return unionTables(results, false), nil
}

// scan runs Kusto's scan state machine over the rows in order; see the
// matching logic in the scan operator documentation.
func (x *executor) scan(t *table.Table, spec syntax.ScanSpec, op *syntax.Operator, e *env) (*table.Table, error) {
	if len(spec.Steps) == 0 {
		return nil, errorAt(op, "scan needs at least one step")
	}
	type declared struct {
		name string
		typ  value.Type
		def  any
	}
	var decls []declared
	for _, d := range spec.Declares {
		typ, ok := value.ParseType(d.Type)
		if !ok {
			return nil, errorAt(op, "unknown type %s", d.Type)
		}
		var def any
		if d.Default != nil {
			c, err := x.compile(d.Default, e.with(nil))
			if err != nil {
				return nil, err
			}
			def = value.Convert(c.eval(0), outputType(typ))
		}
		decls = append(decls, declared{unquoteName(d.Name), outputType(typ), def})
	}
	// A sequence is the state of one step: for each step up to it, the row
	// that matched it and its declared values. Conditions and assignments
	// read the input row, the declared columns as of the sequence's latest
	// step, and StepName.Column from the sequence; an empty sequence reads
	// the declared defaults and null input columns.
	type sequence struct {
		id   int64
		rows []int
		decl [][]any
		out  int // the output row of the latest match, for output=last
	}
	defaults := make([]any, len(decls))
	for k, d := range decls {
		defaults[k] = d.def
	}
	n := len(spec.Steps)
	state := make([]*sequence, n)
	var ctx *sequence
	eval := &table.Table{Rows: t.Rows, Columns: append([]table.Column(nil), t.Columns...), Vectors: append([]table.Vector(nil), t.Vectors...)}
	add := func(name string, typ value.Type, fn func(int) any) {
		eval.Columns = append(eval.Columns, table.Column{Name: name, Type: typ})
		eval.Vectors = append(eval.Vectors, funcVector{n: t.Rows, fn: fn})
	}
	for k, d := range decls {
		add(d.name, d.typ, func(int) any {
			if ctx == nil {
				return defaults[k]
			}
			return ctx.decl[len(ctx.decl)-1][k]
		})
	}
	for s, step := range spec.Steps {
		for c, column := range t.Columns {
			add(step.Name+"."+column.Name, column.Type, func(int) any {
				if ctx == nil || s >= len(ctx.rows) {
					return nil
				}
				return t.Vectors[c].Get(ctx.rows[s])
			})
		}
		for k, d := range decls {
			add(step.Name+"."+d.name, d.typ, func(int) any {
				if ctx == nil || s >= len(ctx.decl) {
					return defaults[k]
				}
				return ctx.decl[s][k]
			})
		}
	}
	se := e.with(eval)
	type assignment struct {
		index int
		expr  *cexpr
	}
	conditions := make([]*cexpr, n)
	assigns := make([][]assignment, n)
	for s, step := range spec.Steps {
		c, err := x.compile(step.Condition, se)
		if err != nil {
			return nil, err
		}
		conditions[s] = c
		for _, a := range step.Assignments {
			index := -1
			for k, d := range decls {
				if d.name == unquoteName(a.Name) {
					index = k
				}
			}
			if index < 0 {
				return nil, errorAt(a, "%s is not declared", unquoteName(a.Name))
			}
			c, err := x.compile(a.Value, se)
			if err != nil {
				return nil, err
			}
			assigns[s] = append(assigns[s], assignment{index, c})
		}
	}
	var rows []int32
	var outDecl [][]any
	var outMatch []int64
	nextMatch := int64(0)
	matches := func(s, i int, seq *sequence) bool {
		ctx = seq
		return truthy(conditions[s].eval(i))
	}
	for i := 0; i < t.Rows; i++ {
		x.check()
		// Steps run from last to first, so a row advances a sequence by at
		// most one step. Check 1 moves the previous step's sequence here;
		// check 2 updates this step's own (the first step may start one).
		for s := n - 1; s >= 0; s-- {
			var seq *sequence
			promote := s > 0 && state[s-1] != nil && matches(s, i, state[s-1])
			if promote {
				prev := state[s-1]
				seq = &sequence{id: prev.id, rows: append(append([]int(nil), prev.rows...), i), decl: append(append([][]any(nil), prev.decl...), nil), out: -1}
				state[s-1] = nil
			} else if (state[s] != nil || s == 0) && matches(s, i, state[s]) {
				if seq = state[s]; seq == nil {
					seq = &sequence{id: nextMatch, rows: []int{i}, decl: [][]any{nil}, out: -1}
					nextMatch++
				}
			} else {
				continue
			}
			next := append([]any(nil), defaults...)
			for _, a := range assigns[s] {
				next[a.index] = a.expr.eval(i)
			}
			seq.rows[s], seq.decl[s] = i, next
			state[s] = seq
			switch output := spec.Steps[s].Output; {
			case output == "none":
			case output == "last" && !promote && seq.out >= 0:
				rows[seq.out], outDecl[seq.out] = int32(i), next
			default:
				seq.out = len(rows)
				rows = append(rows, int32(i))
				outDecl = append(outDecl, next)
				outMatch = append(outMatch, seq.id)
			}
		}
	}
	ctx = nil
	x.rowLimit(len(rows))
	out := table.SelectTable(t, rows)
	out.Columns = append([]table.Column(nil), out.Columns...)
	for k, d := range decls {
		values := make(table.Slice, len(rows))
		for r := range values {
			values[r] = outDecl[r][k]
		}
		out.Columns = append(out.Columns, table.Column{Name: d.name, Type: d.typ})
		out.Vectors = append(out.Vectors, values)
	}
	if spec.MatchID != "" {
		values := make(table.Slice, len(rows))
		for r := range values {
			values[r] = outMatch[r]
		}
		out.Columns = append(out.Columns, table.Column{Name: unquoteName(spec.MatchID), Type: value.Long})
		out.Vectors = append(out.Vectors, values)
	}
	return out, nil
}

// funcVector reads values from a function, for state that changes as rows
// are evaluated in order.
type funcVector struct {
	n  int
	fn func(int) any
}

func (f funcVector) Len() int      { return f.n }
func (f funcVector) Get(i int) any { return f.fn(i) }
