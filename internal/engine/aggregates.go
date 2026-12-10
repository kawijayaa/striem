package engine

import (
	"math"
	"sort"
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

type aggSpec struct {
	min, max int
	ret      func(args []*cexpr) value.Type
	// build returns a factory for one group's state. It may check its
	// arguments.
	build func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error)
	// star allows * among the arguments (arg_max, take_any).
	star bool
}

var aggregateFns = map[string]*aggSpec{}

func registerAgg(names []string, spec *aggSpec) {
	for _, n := range names {
		aggregateFns[n] = spec
	}
}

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
				args = append(args, &cexpr{typ: column.Type, eval: func(i int) any { return vector.Get(i) }, name: column.Name, column: c})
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
			c.name = name + "_" + itoa(k)
		}
		args = append(args, c)
	}
	factory, err := spec.build(x, n, args)
	if err != nil {
		if qe, ok := err.(*Error); ok {
			return nil, qe
		}
		return nil, errorAt(n, "%s(): %v", name, err)
	}
	item := &aggItem{name: name, factory: factory, typ: spec.ret(args), call: n}
	if spec.star {
		for _, a := range args {
			columns = append(columns, table.Column{Name: a.name, Type: a.typ})
		}
		item.columns = columns
	}
	collector := e.aggs
	index := len(collector.items)
	collector.items = append(collector.items, item)
	out := &cexpr{typ: item.typ, column: -1, agg: collector, name: aggregateName(n, name, args)}
	out.eval = func(g int) any { return collector.results[index][g] }
	return out, nil
}

func aggregateName(n *syntax.CallExpression, name string, args []*cexpr) string {
	if rule, ok := nameRules[name]; ok {
		first := ""
		if len(n.Args) > 0 {
			first = inferredName(n.Args[0])
		}
		return applyRule(rule, name, first, len(n.Args))
	}
	if name == "percentile" && len(n.Args) == 2 {
		return "percentile_" + inferredName(n.Args[0]) + "_" + strings.ReplaceAll(syntaxText(n.Args[1]), ".", "_")
	}
	switch name {
	case "count":
		return "count_"
	case "percentilesw_array":
		return "percentile_" + inferredName(n.Args[0])
	case "countif":
		return "countif_"
	case "dcount", "count_distinct":
		if len(args) > 0 && args[0].name != "" {
			return "dcount_" + args[0].name
		}
		return "dcount_"
	}
	base := name
	switch name {
	case "make_list", "make_list_if", "makelist", "make_list_with_nulls":
		base = "list"
	case "make_set", "make_set_if", "makeset":
		base = "set"
	case "take_any", "any", "take_anyif", "anyif":
		if len(args) == 1 && args[0].name != "" {
			return args[0].name
		}
	case "make_bag", "make_bag_if":
		base = "bag"
	}
	if len(args) > 0 && args[0].name != "" {
		return base + "_" + args[0].name
	}
	return base + "_"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// Aggregators.

type countAgg struct {
	n    int64
	pred evalFn
}

func (a *countAgg) add(i int) {
	if a.pred == nil || truthy(a.pred(i)) {
		a.n++
	}
}
func (a *countAgg) result() any { return a.n }

type sumAgg struct {
	f, pred evalFn
	sum     any
	typ     value.Type
}

func (a *sumAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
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

type avgAgg struct {
	f, pred evalFn
	sum     float64
	n       int64
}

func (a *avgAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
	if v, ok := toReal(a.f(i)); ok {
		a.sum += v
		a.n++
	}
}
func (a *avgAgg) result() any {
	if a.n == 0 {
		return nil
	}
	return a.sum / float64(a.n)
}

type avgSpanAgg struct {
	f, pred evalFn
	sum     float64
	n       int64
	date    bool
}

func (a *avgSpanAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
	switch v := a.f(i).(type) {
	case value.TimespanValue:
		a.sum += float64(v)
		a.n++
	case value.DatetimeValue:
		a.sum += float64(v)
		a.n++
	}
}
func (a *avgSpanAgg) result() any {
	if a.n == 0 {
		return nil
	}
	if a.date {
		return value.DatetimeValue(int64(a.sum / float64(a.n)))
	}
	return value.TimespanValue(int64(a.sum / float64(a.n)))
}

type extremeAgg struct {
	f, pred evalFn
	best    any
	max     bool
	str     bool
}

func (a *extremeAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
	v := a.f(i)
	if v == nil || (a.str && v == "") {
		return
	}
	if f, ok := v.(float64); ok && math.IsNaN(f) {
		return
	}
	if a.best == nil {
		a.best = v
		return
	}
	c := value.Compare(v, a.best)
	if (a.max && c > 0) || (!a.max && c < 0) {
		a.best = v
	}
}
func (a *extremeAgg) result() any { return a.best }

type dcountAgg struct {
	f, pred evalFn
	seen    map[string]struct{}
	key     []byte
	x       *executor
}

func (a *dcountAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
	v := a.f(i)
	if v == nil {
		return
	}
	a.key = value.HashKey(a.key[:0], v)
	if _, ok := a.seen[string(a.key)]; !ok {
		if a.seen == nil {
			a.seen = map[string]struct{}{}
		}
		a.seen[string(a.key)] = struct{}{}
		a.x.charge(1)
		a.x.chargeBytes(len(a.key))
	}
}
func (a *dcountAgg) result() any { return int64(len(a.seen)) }

// DefaultMaxListSize is make_list's and make_set's default limit.
const DefaultMaxListSize = 1048576

type listAgg struct {
	f, pred evalFn
	items   []any
	limit   int
	set     bool
	nulls   bool
	seen    map[string]struct{}
	key     []byte
	x       *executor
	expand  bool
}

func (a *listAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
	if len(a.items) >= a.limit {
		return
	}
	v := a.f(i)
	if v == nil && !a.nulls {
		return
	}
	if a.expand {
		// make_set and make_list flatten array arguments.
		if array, ok := v.([]any); ok {
			for _, element := range array {
				a.push(element)
			}
			return
		}
	}
	a.push(v)
}

func (a *listAgg) push(v any) {
	if len(a.items) >= a.limit {
		return
	}
	if a.set {
		a.key = value.HashKey(a.key[:0], v)
		if _, ok := a.seen[string(a.key)]; ok {
			return
		}
		if a.seen == nil {
			a.seen = map[string]struct{}{}
		}
		a.seen[string(a.key)] = struct{}{}
	}
	a.x.charge(1)
	a.x.chargeValue(v)
	a.items = append(a.items, v)
}

func (a *listAgg) result() any {
	if a.items == nil {
		return []any{}
	}
	return a.items
}

type bagAgg struct {
	f, pred evalFn
	bag     value.Bag
	limit   int
	x       *executor
}

func (a *bagAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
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
	if !a.found {
		a.best, a.row, a.found = v, i, true
		return
	}
	c := value.Compare(v, a.best)
	if (a.max && c > 0) || (!a.max && c < 0) {
		a.best, a.row = v, i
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
	pred  evalFn
	row   int
	found bool
}

func (a *anyAgg) add(i int) {
	if a.found {
		return
	}
	if a.pred != nil && !truthy(a.pred(i)) {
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

type valuesAgg struct {
	f, pred evalFn
	values  []float64
	weights []int64
	x       *executor
	finish  func(values []float64) any
}

func (a *valuesAgg) add(i int) {
	if a.pred != nil && !truthy(a.pred(i)) {
		return
	}
	if v, ok := toReal(a.f(i)); ok && !math.IsNaN(v) {
		a.values = append(a.values, v)
		a.x.charge(1)
	}
}
func (a *valuesAgg) result() any { return a.finish(a.values) }

// orderedAgg collects comparable values for percentiles of any type.
type orderedAgg struct {
	f      evalFn
	values []any
	x      *executor
	finish func(values []any) any
}

func (a *orderedAgg) add(i int) {
	v := a.f(i)
	if v == nil {
		return
	}
	if f, ok := v.(float64); ok && math.IsNaN(f) {
		return
	}
	a.values = append(a.values, v)
	a.x.charge(1)
}
func (a *orderedAgg) result() any {
	sort.Slice(a.values, func(i, j int) bool { return value.Compare(a.values[i], a.values[j]) < 0 })
	return a.finish(a.values)
}

// nearestRank returns the p-th percentile by the nearest-rank method.
func nearestRank(sorted []any, p float64) any {
	if len(sorted) == 0 {
		return nil
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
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
	op   string
}

func (a *bitAgg) add(i int) {
	v, ok := toLong(a.f(i))
	if !ok {
		return
	}
	if !a.seen {
		a.acc, a.seen = v, true
		return
	}
	switch a.op {
	case "and":
		a.acc &= v
	case "or":
		a.acc |= v
	case "xor":
		a.acc ^= v
	}
}
func (a *bitAgg) result() any {
	if !a.seen {
		return nil
	}
	return a.acc
}

func predicateArg(args []*cexpr, k int) evalFn {
	if k < len(args) {
		return args[k].eval
	}
	return nil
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

func init() {
	registerAgg([]string{"count"}, &aggSpec{min: 0, max: 1, ret: ret(value.Long), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		// count(expr) counts every row, nulls included, as Kusto does.
		return func() aggregator { return &countAgg{} }, nil
	}})
	registerAgg([]string{"countif"}, &aggSpec{min: 1, max: 1, ret: ret(value.Long), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		pred := args[0].eval
		return func() aggregator { return &countAgg{pred: pred} }, nil
	}})
	sumType := func(args []*cexpr) value.Type {
		switch t := args[0].typ; t {
		case value.Int, value.Long:
			return value.Long
		case value.Timespan:
			return value.Timespan
		case value.Real, value.Decimal:
			return value.Real
		}
		return value.Real
	}
	sumBuild := func(conditional bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f, typ := args[0].eval, sumType(args)
			if t := args[0].typ; !t.Numeric() && t != value.Timespan && t != value.Dynamic && t != value.String {
				return nil, errorAt(n, "sum() needs a number or timespan")
			}
			var pred evalFn
			if conditional {
				pred = args[1].eval
			}
			return func() aggregator { return &sumAgg{f: f, pred: pred, typ: typ} }, nil
		}
	}
	registerAgg([]string{"sum"}, &aggSpec{min: 1, max: 1, ret: sumType, build: sumBuild(false)})
	registerAgg([]string{"sumif"}, &aggSpec{min: 2, max: 2, ret: sumType, build: sumBuild(true)})
	avgType := func(args []*cexpr) value.Type {
		switch args[0].typ {
		case value.Timespan:
			return value.Timespan
		case value.Datetime:
			return value.Datetime
		}
		return value.Real
	}
	avgBuild := func(conditional bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			var pred evalFn
			if conditional {
				pred = args[1].eval
			}
			switch args[0].typ {
			case value.Timespan, value.Datetime:
				date := args[0].typ == value.Datetime
				return func() aggregator { return &avgSpanAgg{f: f, pred: pred, date: date} }, nil
			}
			return func() aggregator { return &avgAgg{f: f, pred: pred} }, nil
		}
	}
	registerAgg([]string{"avg"}, &aggSpec{min: 1, max: 1, ret: avgType, build: avgBuild(false)})
	registerAgg([]string{"avgif"}, &aggSpec{min: 2, max: 2, ret: avgType, build: avgBuild(true)})
	extreme := func(max, conditional bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			var pred evalFn
			if conditional {
				pred = args[1].eval
			}
			str := args[0].typ == value.String
			return func() aggregator { return &extremeAgg{f: f, pred: pred, max: max, str: str} }, nil
		}
	}
	registerAgg([]string{"max"}, &aggSpec{min: 1, max: 1, ret: retArg(0), build: extreme(true, false)})
	registerAgg([]string{"min"}, &aggSpec{min: 1, max: 1, ret: retArg(0), build: extreme(false, false)})
	registerAgg([]string{"maxif"}, &aggSpec{min: 2, max: 2, ret: retArg(0), build: extreme(true, true)})
	registerAgg([]string{"minif"}, &aggSpec{min: 2, max: 2, ret: retArg(0), build: extreme(false, true)})
	dcount := func(conditional bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			var pred evalFn
			if conditional {
				pred = args[1].eval
			}
			return func() aggregator { return &dcountAgg{f: f, pred: pred, x: x} }, nil
		}
	}
	// dcount's accuracy argument is accepted; counts are exact.
	registerAgg([]string{"dcount", "count_distinct"}, &aggSpec{min: 1, max: 2, ret: ret(value.Long), build: dcount(false)})
	registerAgg([]string{"dcountif", "count_distinctif"}, &aggSpec{min: 2, max: 3, ret: ret(value.Long), build: dcount(true)})
	list := func(set, conditional, nulls bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			var pred evalFn
			limitAt := 1
			if conditional {
				pred, limitAt = args[1].eval, 2
			}
			limit, err := limitArg(args, limitAt)
			if err != nil {
				return nil, err
			}
			expand := args[0].typ == value.Dynamic && set
			return func() aggregator {
				return &listAgg{f: f, pred: pred, limit: limit, set: set, nulls: nulls, x: x, expand: expand}
			}, nil
		}
	}
	registerAgg([]string{"make_list", "makelist"}, &aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: list(false, false, false)})
	registerAgg([]string{"make_list_if"}, &aggSpec{min: 2, max: 3, ret: ret(value.Dynamic), build: list(false, true, false)})
	registerAgg([]string{"make_list_with_nulls"}, &aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: list(false, false, true)})
	registerAgg([]string{"make_set", "makeset"}, &aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: list(true, false, false)})
	registerAgg([]string{"make_set_if"}, &aggSpec{min: 2, max: 3, ret: ret(value.Dynamic), build: list(true, true, false)})
	bag := func(conditional bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			var pred evalFn
			limitAt := 1
			if conditional {
				pred, limitAt = args[1].eval, 2
			}
			limit, err := limitArg(args, limitAt)
			if err != nil {
				return nil, err
			}
			return func() aggregator { return &bagAgg{f: f, pred: pred, limit: limit, x: x} }, nil
		}
	}
	registerAgg([]string{"make_bag", "make_dictionary"}, &aggSpec{min: 1, max: 2, ret: ret(value.Dynamic), build: bag(false)})
	registerAgg([]string{"make_bag_if"}, &aggSpec{min: 2, max: 3, ret: ret(value.Dynamic), build: bag(true)})
	arg := func(max bool) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			by := args[0].eval
			cols := make([]evalFn, len(args)-1)
			for k, a := range args[1:] {
				cols[k] = a.eval
			}
			return func() aggregator { return &argAgg{by: by, cols: cols, max: max, row: -1} }, nil
		}
	}
	registerAgg([]string{"arg_max", "argmax"}, &aggSpec{min: 1, max: -1, ret: ret(value.Dynamic), build: arg(true), star: true})
	registerAgg([]string{"arg_min", "argmin"}, &aggSpec{min: 1, max: -1, ret: ret(value.Dynamic), build: arg(false), star: true})
	registerAgg([]string{"take_any", "any"}, &aggSpec{min: 1, max: -1, ret: ret(value.Dynamic), star: true, build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		cols := make([]evalFn, len(args))
		for k, a := range args {
			cols[k] = a.eval
		}
		return func() aggregator { return &anyAgg{cols: cols, row: -1} }, nil
	}})
	registerAgg([]string{"take_anyif", "anyif"}, &aggSpec{min: 2, max: 2, ret: ret(value.Dynamic), star: true, build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		cols := []evalFn{args[0].eval}
		pred := args[1].eval
		return func() aggregator { return &anyAgg{cols: cols, pred: pred, row: -1} }, nil
	}})
	percentileArgs := func(n *syntax.CallExpression, args []*cexpr, from int) ([]float64, error) {
		var ps []float64
		for _, a := range args[from:] {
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
	registerAgg([]string{"percentile"}, &aggSpec{min: 2, max: 2, ret: retArg(0), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		ps, err := percentileArgs(n, args, 1)
		if err != nil {
			return nil, err
		}
		f := args[0].eval
		return func() aggregator {
			return &orderedAgg{f: f, x: x, finish: func(values []any) any { return nearestRank(values, ps[0]) }}
		}, nil
	}})
	// percentiles(x, p1, p2, ...) returns one column per percentile.
	registerAgg([]string{"percentiles"}, &aggSpec{min: 2, max: -1, ret: ret(value.Dynamic), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		ps, err := percentileArgs(n, args, 1)
		if err != nil {
			return nil, err
		}
		f := args[0].eval
		return func() aggregator {
			return &orderedAgg{f: f, x: x, finish: func(values []any) any {
				out := make([]any, len(ps))
				for k, p := range ps {
					out[k] = nearestRank(values, p)
				}
				return out
			}}
		}, nil
	}})
	registerAgg([]string{"percentiles_array"}, &aggSpec{min: 2, max: -1, ret: ret(value.Dynamic), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		ps, err := percentileArgs(n, args, 1)
		if err != nil {
			return nil, err
		}
		f := args[0].eval
		return func() aggregator {
			return &orderedAgg{f: f, x: x, finish: func(values []any) any {
				out := make([]any, len(ps))
				for k, p := range ps {
					out[k] = nearestRank(values, p)
				}
				return out
			}}
		}, nil
	}})
	// percentilesw(x, weight, p1, ...) counts each value weight times.
	weightedPercentiles := func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		ps, err := percentileArgs(n, args, 2)
		if err != nil {
			return nil, err
		}
		return func() aggregator { return &weightedAgg{f: args[0].eval, w: args[1].eval, x: x, ps: ps} }, nil
	}
	registerAgg([]string{"percentilesw", "percentilesw_array"}, &aggSpec{min: 3, max: -1, ret: ret(value.Dynamic), build: weightedPercentiles})
	stats := func(conditional bool, finish func(values []float64) any) func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
		return func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			var pred evalFn
			if conditional {
				pred = args[1].eval
			}
			return func() aggregator { return &valuesAgg{f: f, pred: pred, x: x, finish: finish} }, nil
		}
	}
	variance := func(sample bool) func(values []float64) any {
		return func(values []float64) any {
			n := float64(len(values))
			if n == 0 || (sample && n < 2) {
				if sample && n == 1 {
					return 0.0
				}
				return nil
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
				return sum / (n - 1)
			}
			return sum / n
		}
	}
	sqrt := func(f func([]float64) any) func([]float64) any {
		return func(values []float64) any {
			if v, ok := f(values).(float64); ok {
				return math.Sqrt(v)
			}
			return nil
		}
	}
	registerAgg([]string{"variance"}, &aggSpec{min: 1, max: 1, ret: ret(value.Real), build: stats(false, variance(true))})
	registerAgg([]string{"varianceif"}, &aggSpec{min: 2, max: 2, ret: ret(value.Real), build: stats(true, variance(true))})
	registerAgg([]string{"variancep"}, &aggSpec{min: 1, max: 1, ret: ret(value.Real), build: stats(false, variance(false))})
	registerAgg([]string{"stdev"}, &aggSpec{min: 1, max: 1, ret: ret(value.Real), build: stats(false, sqrt(variance(true)))})
	registerAgg([]string{"stdevif"}, &aggSpec{min: 2, max: 2, ret: ret(value.Real), build: stats(true, sqrt(variance(true)))})
	registerAgg([]string{"stdevp"}, &aggSpec{min: 1, max: 1, ret: ret(value.Real), build: stats(false, sqrt(variance(false)))})
	for _, op := range []string{"and", "or", "xor"} {
		op := op
		registerAgg([]string{"binary_all_" + op}, &aggSpec{min: 1, max: 1, ret: ret(value.Long), build: func(x *executor, n *syntax.CallExpression, args []*cexpr) (func() aggregator, error) {
			f := args[0].eval
			return func() aggregator { return &bitAgg{f: f, op: op} }, nil
		}})
	}
}
