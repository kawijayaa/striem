package engine

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// scalarFn is a built-in scalar function.
type scalarFn struct {
	min, max int // max < 0: variadic
	ret      func(args []*cexpr) value.Type
	call     func(args []any) any
	// prepare builds the call from the compiled arguments, so constant
	// arguments such as regular expressions are processed once.
	prepare prepareFn
	// volatile functions are not folded into constants.
	volatile bool
}

type prepareFn = func(n *syntax.CallExpression, args []*cexpr) (func(args []any) any, error)

var scalarFns = map[string]*scalarFn{}

func ret(t value.Type) func([]*cexpr) value.Type {
	return func([]*cexpr) value.Type { return t }
}

func retArg(k int) func([]*cexpr) value.Type {
	return func(args []*cexpr) value.Type {
		if k < len(args) {
			return args[k].typ
		}
		return value.Dynamic
	}
}

func register(names string, min, max int, r func([]*cexpr) value.Type, call func(args []any) any) *scalarFn {
	f := &scalarFn{min: min, max: max, ret: r, call: call}
	for _, name := range strings.Fields(names) {
		scalarFns[name] = f
	}
	return f
}

func registerPrepared(names string, min, max int, r func([]*cexpr) value.Type, prepare prepareFn) *scalarFn {
	f := register(names, min, max, r, nil)
	f.prepare = prepare
	return f
}

// typed1, typed2 and typedRest adapt functions of converted arguments: a
// call whose first (and second) argument does not convert returns null.
// typedRest passes on all the arguments too.
func typed1[A any](ca func(any) (A, bool), f func(x A) any) func([]any) any {
	return typedRest(ca, func(x A, _ []any) any { return f(x) })
}

func typed2[A, B any](ca func(any) (A, bool), cb func(any) (B, bool), f func(x A, y B) any) func([]any) any {
	return func(a []any) any {
		x, ok1 := ca(a[0])
		y, ok2 := cb(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		return f(x, y)
	}
}

func typedRest[A any](ca func(any) (A, bool), f func(x A, a []any) any) func([]any) any {
	return func(a []any) any {
		if x, ok := ca(a[0]); ok {
			return f(x, a)
		}
		return nil
	}
}

func callName(n *syntax.CallExpression) (string, bool) {
	name, ok := n.Function.(*syntax.NameExpression)
	if !ok {
		return "", false
	}
	return unquoteName(name.Name), true
}

func (x *executor) compileArgs(args []syntax.Expression, e *env) ([]*cexpr, error) {
	out := make([]*cexpr, len(args))
	for i, a := range args {
		if named, ok := a.(*syntax.NamedExpression); ok {
			a = named.Value
		}
		c, err := x.compile(a, e)
		if err != nil {
			return nil, err
		}
		out[i] = c
	}
	return out, nil
}

func (x *executor) compileCall(n *syntax.CallExpression, e *env) (*cexpr, error) {
	name, ok := callName(n)
	if !ok {
		return nil, errorAt(n, "only named functions can be called")
	}
	// User functions shadow built-ins.
	if b := e.scope.lookup(name); b != nil && b.kind == bindFunction {
		return x.callUserScalar(n, b, e)
	}
	lower := strings.ToLower(name)
	switch lower {
	case "rand", "new_guid", "row_number", "row_cumsum", "row_rank_dense", "row_rank_min", "row_window_session":
		x.volatiles++
	default:
		if fn, ok := scalarFns[lower]; ok && fn.volatile {
			x.volatiles++
		}
	}
	if e.aggs != nil {
		if spec, ok := aggregateFns[lower]; ok {
			return x.compileAggregate(n, lower, spec, e)
		}
	}
	if _, ok := aggregateFns[lower]; ok {
		if _, scalar := scalarFns[lower]; !scalar {
			return nil, errorAt(n, "%s() is an aggregation; use it in summarize", name)
		}
	}
	if c, handled, err := x.specialCall(n, lower, e); handled {
		return c, err
	}
	fn, ok := scalarFns[lower]
	if !ok {
		return nil, errorAt(n.Function, "unknown function %s()", name)
	}
	if len(n.Args) < fn.min || (fn.max >= 0 && len(n.Args) > fn.max) {
		return nil, errorAt(n, "%s() takes %s", name, arity(fn.min, fn.max))
	}
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, err
	}
	call := fn.call
	if fn.prepare != nil {
		if call, err = fn.prepare(n, args); err != nil {
			if qe, ok := err.(*Error); ok {
				return nil, qe
			}
			return nil, errorAt(n, "%s(): %v", name, err)
		}
	}
	typ := fn.ret(args)
	if typ == value.Real {
		// Functions typed by their arguments, as max_of(1, 2.5), can pick
		// a long; the column holds reals.
		inner := call
		call = func(a []any) any {
			v := inner(a)
			if n, ok := v.(int64); ok {
				return float64(n)
			}
			return v
		}
	}
	evals := make([]evalFn, len(args))
	for i, a := range args {
		evals[i] = a.eval
	}
	buffer := make([]any, len(args))
	out := dynamicExpr(typ, func(i int) any {
		for k, f := range evals {
			buffer[k] = f(i)
		}
		return call(buffer)
	})
	out.name = callResultName(n, lower, args)
	if fn.volatile {
		for _, a := range args {
			if a.agg != nil {
				out.agg = a.agg
			}
		}
		return out, nil
	}
	folded := fold(out, args...)
	folded.name = out.name
	return folded, nil
}

func arity(min, max int) string {
	switch {
	case max < 0:
		return fmt.Sprintf("at least %d arguments", min)
	case min == max:
		return fmt.Sprintf("%d arguments", min)
	}
	return fmt.Sprintf("%d to %d arguments", min, max)
}

// specialCall compiles functions that need their unevaluated arguments.
func (x *executor) specialCall(n *syntax.CallExpression, name string, e *env) (*cexpr, bool, error) {
	switch name {
	case "iff", "iif", "case":
		// iff(p, a, b) is case(p, a, b).
		if name != "case" && len(n.Args) != 3 {
			return nil, true, errorAt(n, "iff() takes 3 arguments")
		}
		if len(n.Args) < 3 || len(n.Args)%2 == 0 {
			return nil, true, errorAt(n, "case() takes predicate, value pairs and an else value")
		}
		args, err := x.compileArgs(n.Args, e)
		if err != nil {
			return nil, true, err
		}
		results := []*cexpr{}
		for k := 1; k < len(args); k += 2 {
			results = append(results, args[k])
		}
		results = append(results, args[len(args)-1])
		typ := unify(results...)
		out := dynamicExpr(typ, func(i int) any {
			for k := 0; k+1 < len(args); k += 2 {
				if truthy(args[k].eval(i)) {
					return coerce(args[k+1].eval(i), args[k+1].typ, typ)
				}
			}
			last := args[len(args)-1]
			return coerce(last.eval(i), last.typ, typ)
		})
		return fold(out, args...), true, nil
	case "coalesce":
		if len(n.Args) < 1 {
			return nil, true, errorAt(n, "coalesce() takes at least 1 argument")
		}
		args, err := x.compileArgs(n.Args, e)
		if err != nil {
			return nil, true, err
		}
		typ := unify(args...)
		out := dynamicExpr(typ, func(i int) any {
			for _, a := range args {
				v := a.eval(i)
				if v != nil && !(a.typ == value.String && v == "") {
					return coerce(v, a.typ, typ)
				}
			}
			return nil
		})
		return fold(out, args...), true, nil
	case "toscalar":
		if len(n.Args) != 1 {
			return nil, true, errorAt(n, "toscalar() takes 1 argument")
		}
		switch n.Args[0].(type) {
		case *syntax.PipelineExpression, *syntax.NameExpression:
		default:
			c, err := x.compile(n.Args[0], e)
			return c, true, err
		}
		t, err := x.tabularArgument(n.Args[0], e.scope)
		if err != nil {
			return nil, true, err
		}
		if len(t.Columns) == 0 {
			return nil, true, errorAt(n, "toscalar() needs a column")
		}
		return firstValue(t), true, nil
	case "materialize":
		return nil, true, errorAt(n, "materialize() binds a table in a let statement")
	case "column_names_of":
		return x.columnNamesOf(n, e)
	case "isnull", "isnotnull", "notnull", "isempty", "isnotempty", "notempty":
		a, err := x.oneArg(n, name, e)
		if err != nil {
			return nil, true, err
		}
		// Strings are never null, but empty ones are empty.
		want, empty := name == "isnull" || name == "isempty", strings.HasSuffix(name, "empty")
		f, isString := a.eval, a.typ == value.String
		out := dynamicExpr(value.Bool, func(i int) any {
			if isString && !empty {
				return !want
			}
			v := f(i)
			return (v == nil || (empty && v == "")) == want
		})
		return fold(out, a), true, nil
	case "now":
		if len(n.Args) > 1 {
			return nil, true, errorAt(n, "now() takes at most 1 argument")
		}
		offset := value.TimespanValue(0)
		if len(n.Args) == 1 {
			a, err := x.compile(n.Args[0], e)
			if err != nil {
				return nil, true, err
			}
			offset, _ = a.eval(0).(value.TimespanValue)
		}
		return constant(value.DatetimeValue(int64(x.now)+int64(offset)), value.Datetime), true, nil
	case "ago":
		a, err := x.oneArg(n, name, e)
		if err != nil {
			return nil, true, err
		}
		now, f := x.now, a.eval
		out := dynamicExpr(value.Datetime, func(i int) any {
			span, ok := value.ToTimespan(f(i))
			if !ok {
				return nil
			}
			return value.DatetimeValue(int64(now) - int64(span))
		})
		return fold(out, a), true, nil
	case "tostring":
		if len(n.Args) != 1 {
			return nil, false, nil
		}
		arg, err := x.compile(n.Args[0], e)
		if err != nil || arg.typ != value.Dynamic || arg.vector == nil {
			return nil, false, nil
		}
		text := jsonTexter(arg.vector)
		if text == nil {
			return nil, false, nil
		}
		eval := arg.eval
		var buf []byte
		out := dynamicExpr(value.String, func(i int) any {
			b, ok := text(i, buf[:0])
			buf = b
			if ok {
				return string(b)
			}
			return str(eval(i))
		})
		out.name = callResultName(n, "tostring", []*cexpr{arg})
		return out, true, nil
	case "rand":
		args, err := x.compileArgs(n.Args, e)
		if err != nil {
			return nil, true, err
		}
		if len(args) > 1 {
			return nil, true, errorAt(n, "rand() takes at most 1 argument")
		}
		if len(args) == 1 {
			f := args[0].eval
			return dynamicExpr(value.Long, func(i int) any {
				limit, ok := toLong(f(i))
				if !ok || limit <= 0 {
					return nil
				}
				return int64(randUint64() % uint64(limit))
			}), true, nil
		}
		return dynamicExpr(value.Real, func(int) any {
			return float64(randUint64()>>11) / (1 << 53)
		}), true, nil
	case "new_guid":
		return dynamicExpr(value.String, func(int) any { return newGUID() }), true, nil
	case "column_ifexists", "columnifexists":
		if len(n.Args) != 2 {
			return nil, true, errorAt(n, "column_ifexists() takes 2 arguments")
		}
		nameArg, err := x.compile(n.Args[0], e)
		if err != nil || !nameArg.isConst {
			return nil, true, errorAt(n, "column_ifexists() needs a constant column name")
		}
		if c := e.column(toStr(nameArg.eval(0))); c != nil {
			return c, true, nil
		}
		c, err := x.compile(n.Args[1], e)
		return c, true, err
	case "pack_all":
		if e.t == nil {
			return nil, true, errorAt(n, "pack_all() needs input columns")
		}
		ignoreNulls := false
		if len(n.Args) == 1 {
			a, err := x.compile(n.Args[0], e)
			if err != nil {
				return nil, true, err
			}
			ignoreNulls = truthy(a.eval(0))
		}
		t, columns := e.t, e.t.Columns
		if e.packed > 0 {
			columns = columns[:e.packed]
		}
		return dynamicExpr(value.Dynamic, func(i int) any {
			bag := value.Bag{}
			for k, c := range columns {
				v := t.Vectors[k].Get(i)
				if v == nil && c.Type == value.String {
					v = ""
				}
				if ignoreNulls && (v == nil || v == "") {
					continue
				}
				bag[c.Name] = v
			}
			return bag
		}), true, nil
	case "bag_pack_columns":
		args := make([]*cexpr, len(n.Args))
		names := make([]string, len(n.Args))
		for k, a := range n.Args {
			c, err := x.compile(a, e)
			if err != nil {
				return nil, true, err
			}
			if c.name == "" {
				return nil, true, errorAt(a, "bag_pack_columns() takes columns")
			}
			args[k], names[k] = c, c.name
		}
		out := dynamicExpr(value.Dynamic, func(i int) any {
			bag := value.Bag{}
			for k, a := range args {
				bag[names[k]] = a.eval(i)
			}
			return bag
		})
		return fold(out, args...), true, nil
	case "bin_auto":
		size, at := x.settings["query_bin_auto_size"], x.settings["query_bin_auto_at"]
		if len(n.Args) != 1 || size == nil {
			return nil, true, errorAt(n, "bin_auto() takes 1 argument and needs set query_bin_auto_size")
		}
		v, err := x.compile(n.Args[0], e)
		if err != nil {
			return nil, true, err
		}
		if at == nil {
			at = map[bool]any{true: value.DatetimeValue(0), false: int64(0)}[v.typ == value.Datetime]
		}
		bin := scalarFns["bin_at"].call
		out := dynamicExpr(v.typ, func(i int) any { return bin([]any{v.eval(i), size, at}) })
		out.name = v.name
		return fold(out, v), true, nil
	case "prev", "next":
		return x.compileOffset(n, name, e)
	case "row_number":
		return x.compileRowNumber(n, e)
	case "row_cumsum":
		return x.compileRowCumsum(n, e)
	case "row_rank_dense", "row_rank_min":
		return x.compileRowRank(n, name, e)
	case "row_window_session":
		return x.compileRowSession(n, e)
	case "datetime", "date", "timespan", "time", "guid", "long", "int", "real", "double", "bool", "boolean", "string", "decimal":
		if f, ok := specialReal(n, name); ok {
			return constant(f, value.Real), true, nil
		}
		a, err := x.oneArg(n, name, e)
		if err != nil {
			return nil, true, err
		}
		t, _ := value.ParseType(name)
		t = outputType(t)
		if !a.isConst {
			return nil, true, errorAt(n, "%s() takes a literal; use to%s() to convert", name, t)
		}
		v := a.eval(0)
		converted := value.Convert(v, t)
		if v != nil && converted == nil {
			return nil, true, errorAt(n, "invalid %s literal", name)
		}
		return constant(converted, t), true, nil
	case "dynamic":
		a, err := x.oneArg(n, name, e)
		if err != nil {
			return nil, true, err
		}
		return constant(a.eval(0), value.Dynamic), true, nil
	}
	return nil, false, nil
}

// oneArg compiles the only argument of a call to name.
func (x *executor) oneArg(n *syntax.CallExpression, name string, e *env) (*cexpr, error) {
	if len(n.Args) != 1 {
		return nil, errorAt(n, "%s() takes 1 argument", name)
	}
	return x.compile(n.Args[0], e)
}

// unify picks a result type for values of several types.
func unify(args ...*cexpr) value.Type {
	var t value.Type = value.Null
	for _, a := range args {
		at := a.typ
		if at == value.Null || (a.isConst && a.eval(0) == nil && at == value.Dynamic) {
			continue
		}
		switch {
		case t == value.Null:
			t = at
		case t == at:
		case t.Numeric() && at.Numeric():
			t = numericResult(t, at)
		default:
			return value.Dynamic
		}
	}
	if t == value.Null {
		return value.Dynamic
	}
	return t
}

func coerce(v any, from, to value.Type) any {
	if v == nil || from == to {
		return v
	}
	if to == value.Real {
		if n, ok := v.(int64); ok {
			return float64(n)
		}
	}
	return v
}

func randUint64() uint64 {
	var b [8]byte
	rand.Read(b[:])
	return binary.LittleEndian.Uint64(b[:])
}

func newGUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// firstValue is the first value of a table's first column, as a
// constant.
func firstValue(t *table.Table) *cexpr {
	var v any
	if t.Rows > 0 {
		v = t.Vectors[0].Get(0)
	}
	return constant(v, t.Columns[0].Type)
}

// callUserScalar inlines a let function: its parameters are bound to the
// argument expressions in a new scope.
func (x *executor) callUserScalar(n *syntax.CallExpression, b *binding, e *env) (*cexpr, error) {
	f := b.function
	if f.Result == nil {
		// A tabular function called in a scalar position.
		t, err := x.callUserTabular(n, b, e.scope, nil)
		if err != nil {
			return nil, err
		}
		if len(t.Columns) == 0 {
			return constant(nil, value.Dynamic), nil
		}
		return firstValue(t), nil
	}
	x.depth++
	defer func() { x.depth-- }()
	if x.depth > 64 {
		return nil, errorAt(n, "functions are nested too deeply")
	}
	inner := newScope(b.defined)
	if err := x.bindArguments(n, f, inner, e, nil); err != nil {
		return nil, err
	}
	for _, let := range f.Lets {
		if err := x.bindLetIn(let, inner, e); err != nil {
			return nil, err
		}
	}
	innerEnv := *e
	innerEnv.scope = inner
	return x.compile(f.Result, &innerEnv)
}

// bindLetIn binds a function-local let, whose scalar values may depend on
// row-level parameters.
func (x *executor) bindLetIn(let *syntax.LetStatement, sc *scope, e *env) error {
	if let.Value != nil && let.Function == nil && let.Pipeline == nil {
		if _, isPipeline := let.Value.(*syntax.PipelineExpression); !isPipeline {
			innerEnv := *e
			innerEnv.scope = sc
			c, err := x.compile(let.Value, &innerEnv)
			if err == nil {
				sc.vars[unquoteName(let.Name)] = &binding{kind: bindExpr, expr: c}
				return nil
			}
		}
	}
	return x.bindLet(let, sc)
}

// bindArguments binds call arguments to a function's parameters. tabular
// is the piped input of invoke.
func (x *executor) bindArguments(n *syntax.CallExpression, f *syntax.FunctionDefinition, sc *scope, e *env, piped *table.Table) error {
	args := n.Args
	params := f.Parameters
	if piped != nil {
		if len(params) == 0 || params[0].Type != "tabular" {
			return errorAt(n, "invoke needs a function whose first parameter is a table")
		}
		sc.vars[unquoteName(params[0].Name)] = &binding{kind: bindTabular, tabular: piped}
		params = params[1:]
	}
	if len(args) > len(params) {
		return errorAt(n, "too many arguments: the function takes %d", len(params))
	}
	named := map[string]syntax.Expression{}
	positional := []syntax.Expression{}
	for _, a := range args {
		if ne, ok := a.(*syntax.NamedExpression); ok {
			named[unquoteName(ne.Name)] = ne.Value
			continue
		}
		positional = append(positional, a)
	}
	// Positional arguments fill the parameters not given by name.
	next := 0
	for _, p := range params {
		name := unquoteName(p.Name)
		var arg syntax.Expression
		if a, ok := named[name]; ok {
			arg = a
		} else if next < len(positional) {
			arg, next = positional[next], next+1
		} else if p.Default != nil {
			arg = p.Default
		} else {
			return errorAt(n, "missing argument %s", name)
		}
		if p.Type == "tabular" {
			t, err := x.tabularArgument(arg, e.scope)
			if err != nil {
				return err
			}
			sc.vars[name] = &binding{kind: bindTabular, tabular: t}
			continue
		}
		c, err := x.compile(arg, e)
		if err != nil {
			return err
		}
		if want, ok := value.ParseType(p.Type); ok && want != value.Dynamic && c.typ != want {
			want = outputType(want)
			inner, from := c.eval, c.typ
			converted := dynamicExpr(want, func(i int) any {
				v := inner(i)
				if from == value.Dynamic || from == value.String || want == value.Real {
					return value.Convert(v, want)
				}
				return v
			})
			c = fold(converted, c)
		}
		if !c.isConst && c.vector == nil {
			// A body reads its parameter as often as it names it, which
			// nested calls multiply, so each read counts as a step.
			checked := *c
			inner := c.eval
			checked.eval = func(i int) any {
				x.check()
				return inner(i)
			}
			c = &checked
		}
		sc.vars[name] = &binding{kind: bindExpr, expr: c}
	}
	return nil
}

func (x *executor) tabularArgument(arg syntax.Expression, sc *scope) (*table.Table, error) {
	switch a := arg.(type) {
	case *syntax.PipelineExpression:
		return x.pipeline(a.Pipeline, sc)
	case *syntax.NameExpression:
		return x.tableByName(unquoteName(a.Name), a, sc)
	case *syntax.CallExpression:
		return x.pipeline(&syntax.Pipeline{Source: syntax.Source{Kind: "expression", Expr: a, Span: a.Span}, Span: a.Span}, sc)
	}
	return nil, errorAt(arg, "expected a table")
}

// callUserTabular runs a let function whose body is a pipeline.
func (x *executor) callUserTabular(n *syntax.CallExpression, b *binding, sc *scope, piped *table.Table) (*table.Table, error) {
	f := b.function
	x.depth++
	defer func() { x.depth-- }()
	if x.depth > 64 {
		return nil, errorAt(n, "functions are nested too deeply")
	}
	inner := newScope(b.defined)
	e := &env{x: x, scope: sc}
	if err := x.bindArguments(n, f, inner, e, piped); err != nil {
		return nil, err
	}
	for _, let := range f.Lets {
		if err := x.bindLet(let, inner); err != nil {
			return nil, err
		}
	}
	if f.Pipeline == nil {
		c, err := x.compile(f.Result, &env{x: x, scope: inner})
		if err != nil {
			return nil, err
		}
		v := c.eval(0)
		return newTable([]table.Column{{Name: "print_0", Type: c.typ}}, []table.Vector{table.Slice{v}}, 1), nil
	}
	return x.pipeline(f.Pipeline, inner)
}

// specialReal reads real(nan), real(+inf) and real(-inf).
func specialReal(n *syntax.CallExpression, name string) (float64, bool) {
	if name != "real" && name != "double" || len(n.Args) != 1 {
		return 0, false
	}
	sign, arg := 1, n.Args[0]
	if u, ok := arg.(*syntax.UnaryExpression); ok && (u.Operator == "+" || u.Operator == "-") {
		if u.Operator == "-" {
			sign = -1
		}
		arg = u.Operand
	}
	id, ok := arg.(*syntax.NameExpression)
	if !ok {
		return 0, false
	}
	switch strings.ToLower(id.Name) {
	case "nan":
		return math.NaN(), sign == 1 && arg == n.Args[0]
	case "inf":
		return math.Inf(sign), true
	}
	return 0, false
}
