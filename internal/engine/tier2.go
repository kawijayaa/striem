package engine

import (
	"slices"
	"sort"
	"strconv"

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
	windowV, err := x.scalar(spec.Args[1], e)
	if err != nil {
		return nil, err
	}
	spanV, err := x.scalar(spec.Args[2], e)
	if err != nil {
		return nil, err
	}
	window, ok1 := windowV.(value.TimespanValue)
	span, ok2 := spanV.(value.TimespanValue)
	if !ok1 || !ok2 {
		return nil, errorAt(op, "sequence_detect's windows must be timespans")
	}
	var steps, dims []assignment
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
				name = "Expr" + strconv.Itoa(k+1)
			}
			steps = append(steps, assignment{name: name, expr: c})
			continue
		}
		if name == "" {
			name = c.name
		}
		if name == "" {
			return nil, errorAt(arg, "sequence_detect dimensions must be columns or named expressions")
		}
		dims = append(dims, assignment{name: name, expr: c})
	}
	if len(steps) == 0 || len(steps) > maxSequenceSteps {
		return nil, errorAt(op, "sequence_detect needs 1 to %d step predicates", maxSequenceSteps)
	}
	groups := x.group(t, dims)
	// The times of the rows matching each step, per dimension group, in
	// order.
	matches := make([]map[int32][]value.DatetimeValue, len(steps))
	for k := range matches {
		matches[k] = map[int32][]value.DatetimeValue{}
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
				matches[k][g] = append(matches[k][g], at)
			}
		}
	}
	for k := range matches {
		for _, list := range matches[k] {
			slices.Sort(list)
		}
	}
	type found struct {
		group int32
		times []value.DatetimeValue
	}
	var chains []found
	chain := make([]value.DatetimeValue, len(steps))
	var walk func(g int32, step int)
	walk = func(g int32, step int) {
		if step == len(steps) {
			chains = append(chains, found{g, slices.Clone(chain)})
			x.rowLimit(len(chains))
			if len(chains)%4096 == 0 {
				x.charge(4096 * (len(steps) + 2))
			}
			return
		}
		list := matches[step][g]
		if step > 0 {
			// The times are sorted: start after the previous step's and
			// stop past the window or the span.
			previous := chain[step-1]
			list = list[sort.Search(len(list), func(k int) bool { return list[k] > previous }):]
		}
		for _, at := range list {
			x.check()
			if step > 0 && (int64(at)-int64(chain[step-1]) > int64(window) || int64(at)-int64(chain[0]) > int64(span)) {
				break
			}
			chain[step] = at
			walk(g, step+1)
		}
	}
	for g := range groups.first {
		walk(int32(g), 0)
	}
	// Order by the first step's time.
	sort.SliceStable(chains, func(a, b int) bool { return chains[a].times[0] < chains[b].times[0] })
	rows := make([]int32, len(chains))
	for i, c := range chains {
		rows[i] = c.group
	}
	out := &table.Table{Rows: len(chains)}
	for k, d := range dims {
		out.Add(table.Column{Name: d.name, Type: d.expr.typ}, table.Select(groups.keys[k], rows))
	}
	timelineName := t.Columns[timeline.column].Name
	for k, s := range steps {
		times := sliceOf(len(chains), func(i int) any { return chains[i].times[k] })
		out.Add(table.Column{Name: s.name + "_" + timelineName, Type: value.Datetime}, times)
	}
	durations := sliceOf(len(chains), func(i int) any {
		return value.TimespanValue(chains[i].times[len(steps)-1] - chains[i].times[0])
	})
	out.Add(table.Column{Name: "Duration", Type: value.Timespan}, durations)
	return out, nil
}

// topNested ranks values level by level.
func (x *executor) topNested(t *table.Table, spec syntax.TopNestedSpec, e *env) (*table.Table, error) {
	type level struct {
		count    int64
		hasN     bool
		value    syntax.Expression
		typ      value.Type
		name     string
		others   any
		hasOther bool
		agg      syntax.Expression
		aggName  string
		asc      bool
	}
	levels := make([]level, len(spec.Levels))
	for k, l := range spec.Levels {
		lv := level{value: l.Value, agg: l.Aggregation, asc: l.Ascending}
		if l.Count != nil {
			n, err := x.count(l.Count, e, l.Count, "top-nested needs a non-negative count")
			if err != nil {
				return nil, err
			}
			lv.count = int64(n)
			lv.hasN = true
		}
		if named, ok := lv.value.(*syntax.NamedExpression); ok {
			lv.name, lv.value = unquoteName(named.Name), named.Value
		}
		c, err := x.compile(lv.value, e)
		if err != nil {
			return nil, err
		}
		lv.typ = c.typ
		if lv.name == "" {
			lv.name = c.name
		}
		if lv.name == "" {
			lv.name = "Column" + strconv.Itoa(k+1)
		}
		if l.Others != nil {
			if lv.others, err = x.scalar(l.Others, e); err != nil {
				return nil, err
			}
			lv.hasOther = true
		}
		if named, ok := lv.agg.(*syntax.NamedExpression); ok {
			lv.aggName, lv.agg = unquoteName(named.Name), named.Value
		}
		if lv.aggName == "" {
			lv.aggName = "aggregated_" + lv.name
		}
		levels[k] = lv
	}
	// aggregate computes a level's aggregation over rows for n groups.
	aggregate := func(lv level, rows *table.Table, n int, group func(i int) int) (*cexpr, error) {
		collector := &aggCollector{}
		agg, err := x.compile(lv.agg, &env{x: x, scope: e.scope, aggs: collector, inner: rows})
		if err != nil {
			return nil, err
		}
		if agg.agg == nil {
			return nil, errorAt(lv.agg, "top-nested needs an aggregation")
		}
		x.accumulate(collector, rows.Rows, n, true, group)
		return agg, nil
	}
	outValues := make([]table.Slice, len(levels)*2)
	emit := func(row []any) {
		for k, v := range row {
			outValues[k] = append(outValues[k], v)
		}
		x.rowLimit(len(outValues[0]))
	}
	var recurse func(rows []int32, depth int, prefix []any) error
	recurse = func(rows []int32, depth int, prefix []any) error {
		if depth == len(levels) {
			emit(prefix)
			return nil
		}
		lv := levels[depth]
		sub := table.SelectTable(t, rows)
		keyExpr, err := x.compile(lv.value, e.with(sub))
		if err != nil {
			return err
		}
		groups := x.group(sub, []assignment{{expr: keyExpr}})
		ng := len(groups.first)
		agg, err := aggregate(lv, sub, ng, func(i int) int { return int(groups.rowGroup[i]) })
		if err != nil {
			return err
		}
		members := make([][]int32, ng)
		for i, g := range groups.rowGroup {
			members[g] = append(members[g], rows[i])
		}
		order := iota32(ng)
		sort.SliceStable(order, func(a, b int) bool {
			c := value.Compare(agg.eval(int(order[a])), agg.eval(int(order[b])))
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
			next := append(slices.Clone(prefix), groups.keys[0].Get(int(g)), agg.eval(int(g)))
			if err := recurse(members[g], depth+1, next); err != nil {
				return err
			}
		}
		if lv.hasOther && limit < ng {
			var rest []int32
			for _, g := range order[limit:] {
				rest = append(rest, members[g]...)
			}
			slices.Sort(rest)
			agg, err := aggregate(lv, table.SelectTable(t, rest), 1, func(int) int { return 0 })
			if err != nil {
				return err
			}
			// The deeper levels of the others row are null.
			emit(append(append(slices.Clone(prefix), lv.others, agg.eval(0)), make([]any, 2*(len(levels)-depth-1))...))
		}
		return nil
	}
	if err := recurse(iota32(t.Rows), 0, nil); err != nil {
		return nil, err
	}
	out := &table.Table{Rows: len(outValues[0])}
	names := newNamer(nil)
	for k, lv := range levels {
		aggType := value.Dynamic
		if c, err := x.compile(lv.agg, &env{x: x, scope: e.scope, aggs: &aggCollector{}, inner: t}); err == nil {
			aggType = outputType(c.typ)
		}
		out.Add(table.Column{Name: names.unique(lv.name), Type: outputType(lv.typ)}, orEmpty(outValues[2*k]))
		out.Add(table.Column{Name: names.unique(lv.aggName), Type: aggType}, orEmpty(outValues[2*k+1]))
	}
	return out, nil
}

func (x *executor) topHitters(t *table.Table, spec syntax.TopHittersSpec, e *env) (*table.Table, error) {
	n, err := x.count(spec.Count, e, spec.Count, "top-hitters needs a non-negative count")
	if err != nil {
		return nil, err
	}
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
		switch {
		case v == nil:
			// Null weights add nothing, as in sum().
		case totals[g] == nil:
			totals[g] = v
		default:
			totals[g] = arith("+", totals[g], v)
		}
	}
	order := iota32(len(groups.first))
	sort.SliceStable(order, func(a, b int) bool { return value.Compare(totals[order[a]], totals[order[b]]) > 0 })
	if n < len(order) {
		order = order[:n]
	}
	keys := table.Select(groups.keys[0], order)
	sums := sliceOf(len(order), func(k int) any { return totals[order[k]] })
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
		var result *table.Table
		var err error
		if spec.WithSource {
			inner := newScope(sc)
			inner.vars[t.Columns[key].Name] = &binding{kind: bindScalar, value: groups.keys[0].Get(g), typ: t.Columns[key].Type}
			result, err = x.pipeline(spec.Body, inner)
		} else {
			result, err = x.operators(table.SelectTable(t, rows), spec.Body.Operators, sc)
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
		typ, err := columnType(d.Type, value.Dynamic, op)
		if err != nil {
			return nil, err
		}
		var def any
		if d.Default != nil {
			v, err := x.scalar(d.Default, e)
			if err != nil {
				return nil, err
			}
			def = value.Convert(v, typ)
		}
		decls = append(decls, declared{unquoteName(d.Name), typ, def})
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
	eval := cloneTable(t)
	add := func(name string, typ value.Type, fn func(int) any) {
		eval.Add(table.Column{Name: name, Type: typ}, deferred{n: t.Rows, f: fn})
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
		x.charge(len(decls) + 1)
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
			// A step starts from the state it inherits: the previous
			// step's on promotion, its own on a repeat match, else the
			// declared defaults. Its assignments then update that state.
			base := defaults
			switch {
			case promote:
				base = seq.decl[s-1]
			case seq.decl[s] != nil:
				base = seq.decl[s]
			}
			next := append([]any(nil), base...)
			for _, a := range assigns[s] {
				v := a.expr.eval(i)
				if deeper(v, maxValueDepth) {
					panic(stopError{&Error{Message: "scan state nests too deeply; keep a value instead of wrapping the previous one", Span: op.Span}})
				}
				x.chargeValue(v)
				next[a.index] = v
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
	out.Columns = slices.Clone(out.Columns)
	for k, d := range decls {
		out.Add(table.Column{Name: d.name, Type: d.typ}, sliceOf(len(rows), func(r int) any { return outDecl[r][k] }))
	}
	if spec.MatchID != "" {
		ids := sliceOf(len(rows), func(r int) any { return outMatch[r] })
		out.Add(table.Column{Name: unquoteName(spec.MatchID), Type: value.Long}, ids)
	}
	return out, nil
}
