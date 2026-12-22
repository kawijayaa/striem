package engine

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// aggregator accumulates one group's rows.
type aggregator interface {
	add(i int)
	result() any
}

// aggBuilder returns a factory for one group's state. It may check its
// arguments.
type aggBuilder func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error)

type aggSpec struct {
	min, max int
	ret      func(args []*cexpr) value.Type
	build    aggBuilder
	// star allows * among the arguments (arg_max, take_any).
	star bool
	// cond marks an *if aggregation: argument 1 is a predicate that picks
	// the rows, and build sees the other arguments.
	cond bool
}

var aggregateFns = map[string]*aggSpec{}

// aggCollector gathers the aggregations of one summarize.
type aggCollector struct {
	items   []*aggItem
	results [][]any
}

type aggItem struct {
	name    string
	factory func() aggregator
	typ     value.Type
	// columns are the output columns of a tuple aggregation, such as
	// arg_max(x, *).
	columns []table.Column
	call    *syntax.CallExpression
	// args are the expressions behind columns.
	args []*cexpr
	// picksRow makes the results the row numbers the aggregation picked,
	// -1 for none, instead of the values of the columns there.
	picksRow bool
}

func (x *executor) compileAggregate(n *syntax.CallExpression, name string, spec *aggSpec, e *env) (*cexpr, error) {
	if len(n.Args) < spec.min || (spec.max >= 0 && len(n.Args) > spec.max) {
		return nil, errorAt(n, "%s() takes %s", name, arity(spec.min, spec.max))
	}
	inner := e.with(e.inner)
	var args []*cexpr
	var columns []table.Column
	for k, a := range n.Args {
		if _, star := a.(*syntax.StarExpression); star {
			if !spec.star {
				return nil, errorAt(a, "%s() does not take *", name)
			}
			for c, column := range e.inner.Columns {
				vector := e.inner.Vectors[c]
				args = append(args, &cexpr{typ: column.Type, eval: func(i int) any { return vector.Get(i) }, name: column.Name, column: c, vector: vector})
			}
			continue
		}
		var c *cexpr
		var err error
		if named, ok := a.(*syntax.NamedExpression); ok && spec.star {
			c, err = x.compile(named.Value, inner)
			if err == nil {
				c.name = unquoteName(named.Name)
			}
		} else {
			c, err = x.compile(a, inner)
		}
		if err != nil {
			return nil, err
		}
		if c.agg != nil {
			return nil, errorAt(a, "aggregations cannot be nested")
		}
		if spec.star && c.name == "" {
			c.name = name + "_" + strconv.Itoa(k)
		}
		args = append(args, c)
	}
	buildArgs := args
	var pred evalFn
	if spec.cond {
		pred = args[1].eval
		buildArgs = append(args[:1:1], args[2:]...)
	}
	factory, err := spec.build(x, n, buildArgs)
	if err != nil {
		if qe, ok := err.(*Error); ok {
			return nil, qe
		}
		return nil, errorAt(n, "%s(): %v", name, err)
	}
	if pred != nil {
		inner := factory
		factory = func() aggregator { return &ifAgg{pred: pred, aggregator: inner()} }
	}
	item := &aggItem{name: name, factory: factory, typ: spec.ret(args), call: n}
	if spec.star {
		// The predicate of an *if form is not an output column.
		for _, a := range buildArgs {
			columns = append(columns, table.Column{Name: a.name, Type: a.typ})
		}
		item.columns, item.args = columns, buildArgs
	}
	collector := e.aggs
	index := len(collector.items)
	collector.items = append(collector.items, item)
	out := &cexpr{typ: item.typ, column: -1, agg: collector, name: aggregateName(n, name, args)}
	out.eval = func(g int) any { return collector.results[index][g] }
	return out, nil
}

// accumulate runs a collector's aggregations over rows into cells: cell
// maps a row to its cell, or to -1 to skip it. With eager set every cell
// has a state, so an empty one reports count() as 0; otherwise an empty
// cell's results are null.
func (x *executor) accumulate(c *aggCollector, rows, cells int, eager bool, cell func(i int) int) {
	states := make([][]aggregator, len(c.items))
	for k, item := range c.items {
		states[k] = make([]aggregator, cells)
		if eager {
			for id := range states[k] {
				states[k][id] = item.factory()
			}
		}
	}
	for i := 0; i < rows; i++ {
		x.check()
		id := cell(i)
		if id < 0 {
			continue
		}
		for k, item := range c.items {
			if states[k][id] == nil {
				states[k][id] = item.factory()
			}
			states[k][id].add(i)
		}
	}
	c.results = make([][]any, len(states))
	for k := range states {
		results := make([]any, cells)
		for id, s := range states[k] {
			x.check()
			switch {
			case s == nil:
			case c.items[k].picksRow:
				if a, ok := s.(*ifAgg); ok {
					s = a.aggregator
				}
				results[id] = int64(s.(rowPicker).pickedRow())
			default:
				results[id] = s.result()
			}
		}
		c.results[k] = results
		states[k] = nil
	}
}

func aggregateName(n *syntax.CallExpression, name string, args []*cexpr) string {
	if s, ok := ruleName(name, n.Args); ok {
		return s
	}
	switch {
	case name == "percentile" && len(n.Args) == 2:
		return "percentile_" + inferredName(n.Args[0]) + "_" + strings.ReplaceAll(syntaxText(n.Args[1]), ".", "_")
	case name == "percentilesw_array":
		return "percentile_" + inferredName(n.Args[0])
	case (name == "take_any" || name == "any") && len(args) == 1 && args[0].name != "":
		return args[0].name
	}
	if len(args) > 0 && args[0].name != "" {
		return name + "_" + args[0].name
	}
	return name + "_"
}

// Aggregators.

// ifAgg passes on the rows where pred holds, for the *if aggregations.
type ifAgg struct {
	pred evalFn
	aggregator
}

func (a *ifAgg) add(i int) {
	if truthy(a.pred(i)) {
		a.aggregator.add(i)
	}
}

type countAgg struct{ n int64 }

func (a *countAgg) add(int)     { a.n++ }
func (a *countAgg) result() any { return a.n }

type sumAgg struct {
	f   evalFn
	sum any
	typ value.Type
}

func (a *sumAgg) add(i int) {
	v := a.f(i)
	if v == nil {
		return
	}
	if a.typ == value.Real {
		if n, ok := v.(int64); ok {
			v = float64(n)
		}
	}
	if a.typ == value.Dynamic {
		if f, ok := toReal(v); ok {
			v = f
		} else {
			return
		}
	}
	if a.sum == nil {
		a.sum = v
		return
	}
	a.sum = arith("+", a.sum, v)
}
func (a *sumAgg) result() any {
	if a.sum == nil {
		switch a.typ {
		case value.Long, value.Int:
			return int64(0)
		case value.Real, value.Dynamic:
			return 0.0
		case value.Timespan:
			return value.TimespanValue(0)
		}
	}
	return a.sum
}

// avgAgg averages the values conv accepts; finish converts the mean.
type avgAgg struct {
	f      evalFn
	conv   func(any) (float64, bool)
	finish func(float64) any
	sum    float64
	n      int64
}

func (a *avgAgg) add(i int) {
	if v, ok := a.conv(a.f(i)); ok {
		a.sum += v
		a.n++
	}
}
func (a *avgAgg) result() any {
	if a.n == 0 {
		return nil
	}
	return a.finish(a.sum / float64(a.n))
}

// better reports whether c, a comparison of a value with the best so far,
// makes it the new best.
func better(c int, max bool) bool { return (max && c > 0) || (!max && c < 0) }

type extremeAgg struct {
	f    evalFn
	best any
	max  bool
	str  bool
}

func (a *extremeAgg) add(i int) {
	v := a.f(i)
	if v == nil || (a.str && v == "") {
		return
	}
	if f, ok := v.(float64); ok && math.IsNaN(f) {
		return
	}
	if a.best == nil || better(value.Compare(v, a.best), a.max) {
		a.best = v
	}
}
func (a *extremeAgg) result() any { return a.best }

// keySet tracks distinct values by their hash keys.
type keySet struct {
	seen map[string]struct{}
	key  []byte
}

// insert adds v, reporting whether it is new; key is then its hash key.
func (s *keySet) insert(v any) bool {
	s.key = value.HashKey(s.key[:0], v)
	if _, ok := s.seen[string(s.key)]; ok {
		return false
	}
	if s.seen == nil {
		s.seen = map[string]struct{}{}
	}
	s.seen[string(s.key)] = struct{}{}
	return true
}

type dcountAgg struct {
	f   evalFn
	set keySet
	x   *executor
}

func (a *dcountAgg) add(i int) {
	if v := a.f(i); v != nil && a.set.insert(v) {
		a.x.charge(2)
		a.x.chargeBytes(len(a.set.key))
	}
}
func (a *dcountAgg) result() any { return int64(len(a.set.seen)) }

// DefaultMaxListSize is make_list's and make_set's default limit.
const DefaultMaxListSize = 1048576

type listAgg struct {
	f      evalFn
	items  []any
	limit  int
	set    *keySet
	nulls  bool
	x      *executor
	expand bool
}

func (a *listAgg) add(i int) {
	if len(a.items) >= a.limit {
		return
	}
	v := a.f(i)
	if v == nil && !a.nulls {
		return
	}
	if array, ok := v.([]any); ok && a.expand {
		// make_set flattens array arguments.
		for _, element := range array {
			a.push(element)
		}
		return
	}
	a.push(v)
}

func (a *listAgg) push(v any) {
	if len(a.items) >= a.limit || (a.set != nil && !a.set.insert(v)) {
		return
	}
	a.x.charge(1)
	a.x.chargeValue(v)
	if a.set != nil {
		a.x.charge(2)
		a.x.chargeBytes(len(a.set.key))
	}
	a.items = append(a.items, v)
}

func (a *listAgg) result() any {
	if a.items == nil {
		return []any{}
	}
	return a.items
}

type bagAgg struct {
	f     evalFn
	bag   value.Bag
	limit int
	x     *executor
}

func (a *bagAgg) add(i int) {
	bag, ok := a.f(i).(value.Bag)
	if !ok {
		return
	}
	if a.bag == nil {
		a.bag = value.Bag{}
	}
	for k, v := range bag {
		if _, exists := a.bag[k]; !exists && len(a.bag) < a.limit {
			a.bag[k] = v
			a.x.charge(1)
			a.x.chargeBytes(len(k))
			a.x.chargeValue(v)
		}
	}
}
func (a *bagAgg) result() any {
	if a.bag == nil {
		return value.Bag{}
	}
	return a.bag
}

// rowPicker is an aggregation whose result is one row's values.
type rowPicker interface{ pickedRow() int }

func (a *argAgg) pickedRow() int { return a.row }
func (a *anyAgg) pickedRow() int { return a.row }

// argAgg keeps the values of the row where by is greatest or least.
type argAgg struct {
	by    evalFn
	cols  []evalFn
	best  any
	row   int
	max   bool
	found bool
}

func (a *argAgg) add(i int) {
	v := a.by(i)
	if v == nil {
		// With only null keys, the first such row is the result.
		if a.row < 0 {
			a.row = i
		}
		return
	}
	if !a.found || better(value.Compare(v, a.best), a.max) {
		a.best, a.row, a.found = v, i, true
	}
}
func (a *argAgg) result() any {
	out := make([]any, len(a.cols)+1)
	if !a.found && a.row < 0 {
		return out
	}
	out[0] = a.best
	for k, c := range a.cols {
		out[k+1] = c(a.row)
	}
	return out
}

type anyAgg struct {
	cols  []evalFn
	row   int
	found bool
}

func (a *anyAgg) add(i int) {
	if a.found {
		return
	}
	// take_any prefers a row whose first value is not null.
	if a.cols[0](i) == nil {
		if a.row < 0 {
			a.row = i
		}
		return
	}
	a.row, a.found = i, true
}
func (a *anyAgg) result() any {
	out := make([]any, len(a.cols))
	if a.row < 0 {
		return out
	}
	for k, c := range a.cols {
		out[k] = c(a.row)
	}
	return out
}

// collectAgg gathers the values keep accepts for finish.
type collectAgg[T any] struct {
	f      evalFn
	keep   func(any) (T, bool)
	values []T
	x      *executor
	finish func(values []T) any
}

func (a *collectAgg[T]) add(i int) {
	if v, ok := a.keep(a.f(i)); ok {
		a.values = append(a.values, v)
		a.x.charge(1)
	}
}
func (a *collectAgg[T]) result() any { return a.finish(a.values) }

// nearestRank returns the p-th percentile of sorted values by the
// nearest-rank method.
func nearestRank(sorted []any, p float64) any {
	if len(sorted) == 0 {
		return nil
	}
	rank := min(max(int(math.Ceil(p/100*float64(len(sorted)))), 1), len(sorted))
	return sorted[rank-1]
}

// weightedAgg collects values with integer weights for percentilesw.
type weightedAgg struct {
	f, w  evalFn
	pairs []weighted
	x     *executor
	ps    []float64
}

type weighted struct {
	v any
	w int64
}

func (a *weightedAgg) add(i int) {
	v := a.f(i)
	w, ok := toLong(a.w(i))
	if v == nil || !ok || w <= 0 {
		return
	}
	a.pairs = append(a.pairs, weighted{v, w})
	a.x.charge(1)
}
func (a *weightedAgg) result() any {
	sort.SliceStable(a.pairs, func(i, j int) bool { return value.Compare(a.pairs[i].v, a.pairs[j].v) < 0 })
	var total int64
	for _, p := range a.pairs {
		total += p.w
	}
	out := make([]any, len(a.ps))
	for k, p := range a.ps {
		rank, seen := max(1, int64(math.Ceil(p/100*float64(total)))), int64(0)
		for _, pair := range a.pairs {
			if seen += pair.w; seen >= rank {
				out[k] = pair.v
				break
			}
		}
	}
	return out
}

type bitAgg struct {
	f    evalFn
	acc  int64
	seen bool
	op   func(a, b int64) int64
}

func (a *bitAgg) add(i int) {
	v, ok := toLong(a.f(i))
	switch {
	case !ok:
	case a.seen:
		a.acc = a.op(a.acc, v)
	default:
		a.acc, a.seen = v, true
	}
}
func (a *bitAgg) result() any {
	if !a.seen {
		return nil
	}
	return a.acc
}

// presentText reads a string column with absent values as "", since strings
// are never null in KQL.
func presentText(f evalFn, t value.Type) evalFn {
	if t != value.String {
		return f
	}
	return func(i int) any {
		if v := f(i); v != nil {
			return v
		}
		return ""
	}
}

func limitArg(args []*cexpr, k int) (int, error) {
	if k >= len(args) {
		return DefaultMaxListSize, nil
	}
	n, ok := toLong(args[k].eval(0))
	if !args[k].isConst || !ok || n <= 0 {
		return 0, stringError("the size limit must be a positive constant")
	}
	return int(min(n, DefaultMaxListSize)), nil
}

// registerAgg registers an aggregation under names, and under ifNames its
// *if form, whose argument 1 is the predicate that picks the rows.
func registerAgg(names, ifNames string, spec aggSpec) {
	for _, name := range strings.Fields(names) {
		aggregateFns[name] = &spec
	}
	cond := spec
	cond.min, cond.max, cond.cond = spec.min+1, spec.max+1, true
	for _, name := range strings.Fields(ifNames) {
		aggregateFns[name] = &cond
	}
}

// simpleAgg builds an aggregation from its first argument alone.
func simpleAgg(newAgg func(x *executor, f evalFn, t value.Type) aggregator) aggBuilder {
	return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		f, t := args[0].eval, args[0].typ
		return func() aggregator { return newAgg(x, f, t) }, nil
	}
}

func init() {
	// count(expr) counts every row, nulls included, as Kusto does.
	registerAgg("count", "", aggSpec{min: 0, max: 1, ret: ret(value.Long), build: func(*executor, *syntax.CallExpression, []*cexpr) (func() aggregator, error) {
		return func() aggregator { return &countAgg{} }, nil
	}})
	registerAgg("countif", "", aggSpec{min: 1, max: 1, ret: ret(value.Long), build: simpleAgg(func(_ *executor, pred evalFn, _ value.Type) aggregator {
		return &ifAgg{pred: pred, aggregator: &countAgg{}}
	})})
	sumType := func(args []*cexpr) value.Type {
		switch t := args[0].typ; t {
		case value.Int, value.Long:
			return value.Long
		case value.Timespan:
			return value.Timespan
		}
		return value.Real
	}
	registerAgg("sum", "sumif", aggSpec{min: 1, max: 1, ret: sumType, build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		f, typ := args[0].eval, sumType(args)
		if t := args[0].typ; !t.Numeric() && t != value.Timespan && t != value.Dynamic && t != value.String {
			return nil, errorAt(n, "sum() needs a number or timespan")
		}
		return func() aggregator { return &sumAgg{f: f, typ: typ} }, nil
	}})
	avgType := func(args []*cexpr) value.Type {
		if t := args[0].typ; t == value.Timespan || t == value.Datetime {
			return t
		}
		return value.Real
	}
	registerAgg("avg", "avgif", aggSpec{min: 1, max: 1, ret: avgType, build: simpleAgg(func(_ *executor, f evalFn, t value.Type) aggregator {
		switch t {
		case value.Timespan, value.Datetime:
			return &avgAgg{f: f, conv: func(v any) (float64, bool) {
				switch v := v.(type) {
				case value.TimespanValue:
					return float64(v), true
				case value.DatetimeValue:
					return float64(v), true
				}
				return 0, false
			}, finish: func(mean float64) any {
				if t == value.Datetime {
					return value.DatetimeValue(int64(mean))
				}
				return value.TimespanValue(int64(mean))
			}}
		}
		return &avgAgg{f: f, conv: toReal, finish: func(mean float64) any { return mean }}
	})})
	for name, max := range map[string]bool{"max": true, "min": false} {
		registerAgg(name, name+"if", aggSpec{min: 1, max: 1, ret: retArg(0), build: simpleAgg(func(_ *executor, f evalFn, t value.Type) aggregator {
			return &extremeAgg{f: f, max: max, str: t == value.String}
		})})
	}
	// dcount's accuracy argument is accepted; counts are exact.
	registerAgg("dcount count_distinct", "dcountif count_distinctif", aggSpec{min: 1, max: 2, ret: ret(value.Long),
		build: simpleAgg(func(x *executor, f evalFn, t value.Type) aggregator { return &dcountAgg{f: presentText(f, t), x: x} })})
	list := func(set, nulls bool) aggBuilder {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			limit, err := limitArg(args, 1)
			if err != nil {
				return nil, err
			}
			f, expand := presentText(args[0].eval, args[0].typ), args[0].typ == value.Dynamic && set
			return func() aggregator {
				a := &listAgg{f: f, limit: limit, nulls: nulls, x: x, expand: expand}
				if set {
					a.set = &keySet{}
				}
				return a
			}, nil
		}
	}
	registerAgg("make_list makelist", "make_list_if", aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: list(false, false)})
	registerAgg("make_list_with_nulls", "", aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: list(false, true)})
	registerAgg("make_set makeset", "make_set_if", aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: list(true, false)})
	registerAgg("make_bag make_dictionary", "make_bag_if", aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		limit, err := limitArg(args, 1)
		if err != nil {
			return nil, err
		}
		f := args[0].eval
		return func() aggregator { return &bagAgg{f: f, limit: limit, x: x} }, nil
	}})
	columns := func(args []*cexpr) []evalFn {
		cols := make([]evalFn, len(args))
		for k, a := range args {
			cols[k] = a.eval
		}
		return cols
	}
	for name, max := range map[string]bool{"max": true, "min": false} {
		registerAgg("arg_"+name+" arg"+name, "", aggSpec{min: 1, max: -1, ret: ret(value.Dynamic), star: true,
			build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
				by, cols := args[0].eval, columns(args[1:])
				return func() aggregator { return &argAgg{by: by, cols: cols, max: max, row: -1} }, nil
			}})
	}
	// take_anyif takes one value, so its *if form is registered alone.
	takeAny := aggSpec{min: 1, max: -1, ret: ret(value.Dynamic), star: true, build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		cols := columns(args)
		return func() aggregator { return &anyAgg{cols: cols, row: -1} }, nil
	}}
	registerAgg("take_any any", "", takeAny)
	takeAny.max = 1
	registerAgg("", "take_anyif anyif", takeAny)
	percentileArgs := func(n *syntax.CallExpression, args []*cexpr) ([]float64, error) {
		var ps []float64
		for _, a := range args {
			if !a.isConst {
				return nil, errorAt(n, "percentiles must be constants")
			}
			if array, ok := a.eval(0).([]any); ok {
				for _, v := range array {
					p, _ := toReal(v)
					ps = append(ps, p)
				}
				continue
			}
			p, ok := toReal(a.eval(0))
			if !ok || p < 0 || p > 100 {
				return nil, errorAt(n, "a percentile must be between 0 and 100")
			}
			ps = append(ps, p)
		}
		return ps, nil
	}
	// percentile(x, p) is one value; percentiles(x, p1, p2, ...) returns
	// one column per percentile.
	percentiles := func(single bool) aggBuilder {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			ps, err := percentileArgs(n, args[1:])
			if err != nil {
				return nil, err
			}
			keep := func(v any) (any, bool) {
				f, isReal := v.(float64)
				return v, v != nil && !(isReal && math.IsNaN(f))
			}
			finish := func(values []any) any {
				sort.Slice(values, func(i, j int) bool { return value.Compare(values[i], values[j]) < 0 })
				if single {
					return nearestRank(values, ps[0])
				}
				out := make([]any, len(ps))
				for k, p := range ps {
					out[k] = nearestRank(values, p)
				}
				return out
			}
			f := args[0].eval
			return func() aggregator { return &collectAgg[any]{f: f, keep: keep, x: x, finish: finish} }, nil
		}
	}
	registerAgg("percentile", "", aggSpec{min: 2, max: 2, ret: retArg(0), build: percentiles(true)})
	registerAgg("percentiles percentiles_array", "", aggSpec{min: 2, max: -1, ret: ret(value.Dynamic), build: percentiles(false)})
	// percentilesw(x, weight, p1, ...) counts each value weight times.
	registerAgg("percentilesw percentilesw_array", "", aggSpec{min: 3, max: -1, ret: ret(value.Dynamic), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		ps, err := percentileArgs(n, args[2:])
		if err != nil {
			return nil, err
		}
		return func() aggregator { return &weightedAgg{f: args[0].eval, w: args[1].eval, x: x, ps: ps} }, nil
	}})
	variance := func(sample, root bool) aggBuilder {
		keep := func(v any) (float64, bool) {
			f, ok := toReal(v)
			return f, ok && !math.IsNaN(f)
		}
		finish := func(values []float64) any {
			n := float64(len(values))
			if n == 0 || (sample && n < 2) {
				// Like count() and sum(), no values give 0.
				return 0.0
			}
			mean := 0.0
			for _, v := range values {
				mean += v
			}
			mean /= n
			sum := 0.0
			for _, v := range values {
				sum += (v - mean) * (v - mean)
			}
			if sample {
				n--
			}
			if root {
				return math.Sqrt(sum / n)
			}
			return sum / n
		}
		return simpleAgg(func(x *executor, f evalFn, _ value.Type) aggregator {
			return &collectAgg[float64]{f: f, keep: keep, x: x, finish: finish}
		})
	}
	registerAgg("variance", "varianceif", aggSpec{min: 1, max: 1, ret: ret(value.Real), build: variance(true, false)})
	registerAgg("variancep", "", aggSpec{min: 1, max: 1, ret: ret(value.Real), build: variance(false, false)})
	registerAgg("stdev", "stdevif", aggSpec{min: 1, max: 1, ret: ret(value.Real), build: variance(true, true)})
	registerAgg("stdevp", "", aggSpec{min: 1, max: 1, ret: ret(value.Real), build: variance(false, true)})
	ops := map[string]func(a, b int64) int64{
		"and": func(a, b int64) int64 { return a & b },
		"or":  func(a, b int64) int64 { return a | b },
		"xor": func(a, b int64) int64 { return a ^ b },
	}
	for name, op := range ops {
		registerAgg("binary_all_"+name, "", aggSpec{min: 1, max: 1, ret: ret(value.Long),
			build: simpleAgg(func(_ *executor, f evalFn, _ value.Type) aggregator { return &bitAgg{f: f, op: op} })})
	}
}
