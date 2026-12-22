package engine

import (
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// evalFn evaluates an expression for one row.
type evalFn func(i int) any

// cexpr is a compiled scalar expression.
type cexpr struct {
	typ     value.Type
	eval    evalFn
	isConst bool
	// name is the column name the expression gets when unnamed.
	name string
	// agg marks an expression containing an aggregation.
	agg *aggCollector
	// column is the input column a bare reference reads, or -1.
	column int
	// vector is the vector a column or path reference reads, if any.
	vector table.Vector
	// volatile marks expressions that may give a different value when
	// evaluated again, or that depend on evaluation order, such as rand()
	// and row_cumsum(). Set by assignments.
	volatile bool
}

func constant(v any, t value.Type) *cexpr {
	return &cexpr{typ: t, eval: func(int) any { return v }, isConst: true, column: -1}
}

func dynamicExpr(t value.Type, fn evalFn) *cexpr {
	return &cexpr{typ: t, eval: fn, column: -1}
}

// env is what an expression can refer to.
type env struct {
	x     *executor
	scope *scope
	// t is the input table whose columns rows read; nil in scalar context.
	t *table.Table
	// aggs collects aggregations in summarize; inner is the table their
	// arguments read.
	aggs  *aggCollector
	inner *table.Table
	// depth counts nested expressions being compiled.
	depth int
	// packed is how many leading columns pack_all() packs, if not all:
	// extend's own columns are not packed.
	packed int
	// absent names columns that other tables of a multi-table search have;
	// in a table without them they read as null.
	absent map[string]bool
}

func (e *env) with(t *table.Table) *env {
	copy := *e
	copy.t = t
	copy.aggs = nil
	copy.inner = nil
	copy.packed = 0
	return &copy
}

const maxExpressionDepth = 200

func (x *executor) compile(node syntax.Expression, e *env) (*cexpr, error) {
	// A let function can call another twice, so a short query can compile
	// exponentially many expressions.
	x.check()
	e.depth++
	defer func() { e.depth-- }()
	if e.depth > maxExpressionDepth {
		return nil, errorAt(node, "expression nesting is too deep")
	}
	return x.compileNode(node, e)
}

func (x *executor) compileNode(node syntax.Expression, e *env) (*cexpr, error) {
	switch n := node.(type) {
	case *syntax.LiteralExpression:
		return literal(n)
	case *syntax.NameExpression:
		return x.compileName(n, e)
	case *syntax.UnaryExpression:
		operand, err := x.compile(n.Operand, e)
		if err != nil {
			return nil, err
		}
		if n.Operator == "+" {
			return operand, nil
		}
		return negate(n, operand)
	case *syntax.BinaryExpression:
		// * has "x" tests every column, in where as in search.
		if _, star := n.Left.(*syntax.StarExpression); star && e.t != nil {
			if _, _, ok := stringOperator(strings.ToLower(n.Operator)); ok {
				return x.compileSearch(n, e, false)
			}
		}
		return x.compileBinary(n, e)
	case *syntax.CallExpression:
		return x.compileCall(n, e)
	case *syntax.IndexExpression:
		return x.compileIndex(n, e)
	case *syntax.DynamicExpression:
		v, err := dynamicLiteral(n.Tokens)
		if err != nil {
			return nil, errorAt(n, "invalid dynamic literal: %v", err)
		}
		return constant(v, value.Dynamic), nil
	case *syntax.PipelineExpression:
		return nil, errorAt(n, "a tabular expression cannot be used as a scalar; use toscalar()")
	case *syntax.NamedExpression:
		return nil, errorAt(n, "unexpected assignment to %s", unquoteName(n.Name))
	case *syntax.StarExpression:
		return nil, errorAt(n, "* is not allowed here")
	case *syntax.ListExpression:
		return nil, errorAt(n, "a list is only allowed after in, has_any or has_all")
	}
	return nil, errorAt(node, "unsupported expression")
}

func literal(n *syntax.LiteralExpression) (*cexpr, error) {
	switch n.Kind {
	case syntax.StringToken:
		s, err := syntax.StringValue(n)
		if err != nil {
			return nil, errorAt(n, "invalid string literal")
		}
		return constant(s, value.String), nil
	case syntax.NumberToken:
		v, t, ok := parseNumber(n.Text)
		if !ok {
			return nil, errorAt(n, "invalid number %s", n.Text)
		}
		return constant(v, t), nil
	}
	switch strings.ToLower(n.Text) {
	case "true":
		return constant(true, value.Bool), nil
	case "false":
		return constant(false, value.Bool), nil
	case "null":
		return constant(nil, value.Dynamic), nil
	}
	return nil, errorAt(n, "invalid literal %s", n.Text)
}

func parseNumber(text string) (any, value.Type, bool) {
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "0x") {
		n, err := strconv.ParseUint(lower[2:], 16, 64)
		return int64(n), value.Long, err == nil
	}
	last := lower[len(lower)-1]
	if last >= 'a' && last <= 'z' {
		// A timespan such as 1h, or a long with an l suffix.
		if strings.HasSuffix(lower, "l") && !strings.HasSuffix(lower, "ms") {
			if n, err := strconv.ParseInt(lower[:len(lower)-1], 10, 64); err == nil {
				return n, value.Long, true
			}
		}
		if t, ok := value.ParseTimespan(lower); ok {
			return t, value.Timespan, true
		}
		return nil, 0, false
	}
	if !strings.ContainsAny(lower, ".e") {
		if n, err := strconv.ParseInt(lower, 10, 64); err == nil {
			return n, value.Long, true
		}
	}
	f, err := strconv.ParseFloat(lower, 64)
	return f, value.Real, err == nil
}

func (x *executor) compileName(n *syntax.NameExpression, e *env) (*cexpr, error) {
	name := unquoteName(n.Name)
	if c := e.reference(name); c != nil {
		return c, nil
	}
	// A dotted name reads a dynamic path below a column: Event.System.
	if !strings.HasPrefix(n.Name, "'") && !strings.HasPrefix(n.Name, "\"") && strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		for split := len(parts) - 1; split >= 1; split-- {
			base := e.reference(strings.Join(parts[:split], "."))
			if base == nil {
				continue
			}
			keys := make([]any, 0, len(parts)-split)
			for _, p := range parts[split:] {
				keys = append(keys, p)
			}
			c := x.pathAccess(base, keys, e)
			c.name = strings.Join(parts, "_")
			return c, nil
		}
	}
	if e.t == nil && e.aggs != nil && e.inner != nil && e.inner.Index(name) >= 0 {
		return nil, errorAt(n, "column %s must be used inside an aggregation or listed after by", name)
	}
	if e.absent[name] {
		return constant(nil, value.Dynamic), nil
	}
	return nil, errorAt(n, "unknown column or variable '%s'", name)
}

// reference compiles a reference to a column, a scalar variable or a bound
// expression, or returns nil.
func (e *env) reference(name string) *cexpr {
	if c := e.column(name); c != nil {
		return c
	}
	if b := e.scope.lookup(name); b != nil {
		switch b.kind {
		case bindScalar:
			c := constant(b.value, b.typ)
			c.name = name
			return c
		case bindExpr:
			return b.expr
		}
	}
	return nil
}

// column compiles a reference to an input column.
func (e *env) column(name string) *cexpr {
	if e.t == nil {
		return nil
	}
	index := e.t.Index(name)
	if index < 0 {
		return nil
	}
	vector := e.t.Vectors[index]
	return &cexpr{typ: e.t.Columns[index].Type, eval: func(i int) any { return vector.Get(i) }, name: name, column: index, vector: vector}
}

func negate(n *syntax.UnaryExpression, operand *cexpr) (*cexpr, error) {
	f := operand.eval
	var out *cexpr
	switch operand.typ {
	case value.Long, value.Int:
		out = dynamicExpr(operand.typ, func(i int) any {
			if v, ok := f(i).(int64); ok {
				return -v
			}
			return nil
		})
	case value.Real, value.Decimal:
		out = dynamicExpr(operand.typ, func(i int) any {
			if v, ok := f(i).(float64); ok {
				return -v
			}
			return nil
		})
	case value.Timespan:
		out = dynamicExpr(value.Timespan, func(i int) any {
			if v, ok := f(i).(value.TimespanValue); ok {
				return -v
			}
			return nil
		})
	case value.Dynamic:
		out = dynamicExpr(value.Dynamic, func(i int) any {
			switch v := f(i).(type) {
			case int64:
				return -v
			case float64:
				return -v
			case value.TimespanValue:
				return -v
			}
			return nil
		})
	default:
		return nil, errorAt(n, "cannot negate a %s", operand.typ)
	}
	return fold(out, operand), nil
}

// fold evaluates an expression once when all its inputs are constant.
func fold(out *cexpr, inputs ...*cexpr) *cexpr {
	for _, in := range inputs {
		if !in.isConst {
			for _, in := range inputs {
				if in.agg != nil {
					out.agg = in.agg
				}
			}
			return out
		}
	}
	v := out.eval(0)
	c := constant(v, out.typ)
	c.name = out.name
	return c
}

// compileIndex compiles value[index] on a dynamic value.
func (x *executor) compileIndex(n *syntax.IndexExpression, e *env) (*cexpr, error) {
	base, err := x.compile(n.Value, e)
	if err != nil {
		return nil, err
	}
	index, err := x.compile(n.Index, e)
	if err != nil {
		return nil, err
	}
	if index.isConst {
		key := index.eval(0)
		c := x.pathAccess(base, []any{key}, e)
		if s, ok := key.(string); ok && base.name != "" {
			c.name = base.name + "_" + s
		}
		return c, nil
	}
	bf, idx := base.eval, index.eval
	out := dynamicExpr(value.Dynamic, func(i int) any {
		return indexValue(bf(i), idx(i))
	})
	return fold(out, base, index), nil
}

// pathAccess reads keys below base. Paths below stored dynamic columns are
// extracted without decoding whole values.
func (x *executor) pathAccess(base *cexpr, keys []any, e *env) *cexpr {
	if base.column >= 0 && e.t != nil {
		if fast := pathVector(e.t.Vectors[base.column], keys); fast != nil {
			out := dynamicExpr(value.Dynamic, func(i int) any { return fast.Get(i) })
			out.agg = base.agg
			out.vector = fast
			return out
		}
	}
	bf := base.eval
	out := dynamicExpr(value.Dynamic, func(i int) any {
		v := bf(i)
		for _, k := range keys {
			if v == nil {
				return nil
			}
			v = indexValue(v, k)
		}
		return v
	})
	return fold(out, base)
}

func indexValue(v any, key any) any {
	switch container := v.(type) {
	case value.Bag:
		switch k := key.(type) {
		case string:
			return container[k]
		}
	case []any:
		var index int64
		switch k := key.(type) {
		case int64:
			index = k
		case float64:
			index = int64(k)
		default:
			return nil
		}
		if index < 0 {
			index += int64(len(container))
		}
		if index < 0 || index >= int64(len(container)) {
			return nil
		}
		return container[index]
	}
	return nil
}

// dynamicLiteral decodes the tokens of dynamic(...).
func dynamicLiteral(tokens []syntax.Token) (any, error) {
	if len(tokens) == 0 {
		return nil, nil
	}
	var b []byte
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		switch t.Kind {
		case syntax.StringToken:
			s, err := syntax.DecodeString(t.Text)
			if err != nil {
				return nil, err
			}
			b = value.AppendQuoted(b, s)
		case syntax.NumberToken:
			v, typ, ok := parseNumber(t.Text)
			if !ok {
				return nil, errSyntax(t.Text)
			}
			if typ == value.Timespan {
				b = value.AppendQuoted(b, value.FormatTimespan(v.(value.TimespanValue)))
			} else {
				b = value.AppendJSON(b, v)
			}
		case syntax.IdentifierToken:
			lower := strings.ToLower(t.Text)
			switch lower {
			case "true", "false", "null":
				b = append(b, lower...)
			case "dynamic":
				// A nested dynamic(...) is its content.
				depth, j := 0, i+1
				for ; j < len(tokens) && (j == i+1 || depth > 0); j++ {
					depth += map[string]int{"(": 1, ")": -1}[tokens[j].Text]
				}
				if j == i+1 || tokens[i+1].Text != "(" || depth != 0 {
					return nil, errSyntax(t.Text)
				}
				v, err := dynamicLiteral(tokens[i+2 : j-1])
				if err != nil {
					return nil, err
				}
				b = value.AppendJSON(b, v)
				i = j - 1
			case "datetime", "timespan", "time", "date", "guid":
				// datetime(2020-01-01) inside a dynamic literal.
				if i+1 < len(tokens) && tokens[i+1].Text == "(" {
					j := i + 2
					var text strings.Builder
					for ; j < len(tokens) && tokens[j].Text != ")"; j++ {
						if j > i+2 && tokens[j].Span.Offset > tokens[j-1].Span.Offset+tokens[j-1].Span.Length {
							text.WriteByte(' ')
						}
						if tokens[j].Kind == syntax.StringToken {
							s, _ := syntax.DecodeString(tokens[j].Text)
							text.WriteString(s)
						} else {
							text.WriteString(tokens[j].Text)
						}
					}
					var v any
					switch lower {
					case "datetime", "date":
						if d, ok := value.ParseDatetime(text.String()); ok {
							v = d
						}
					case "timespan", "time":
						if d, ok := value.ParseTimespan(text.String()); ok {
							v = d
						}
					default:
						v = text.String()
					}
					b = value.AppendJSON(b, v)
					i = j
					continue
				}
				return nil, errSyntax(t.Text)
			default:
				return nil, errSyntax(t.Text)
			}
		default:
			if t.Text == "-" && i+1 < len(tokens) && tokens[i+1].Kind == syntax.NumberToken {
				b = append(b, '-')
				continue
			}
			b = append(b, t.Text...)
		}
	}
	return value.ParseJSON(b)
}

type syntaxErr string

func (s syntaxErr) Error() string { return "unexpected " + string(s) }
func errSyntax(s string) error    { return syntaxErr(s) }

// Helpers that read arguments.

func toStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return value.ToString(v)
}

func toLong(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case nil:
		return 0, false
	}
	return value.ToLong(v)
}

func toReal(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case nil:
		return 0, false
	}
	return value.ToReal(v)
}

func truthy(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

// numericResult picks long or real for arithmetic on two types.
func numericResult(a, b value.Type) value.Type {
	if a == value.Real || b == value.Real || a == value.Decimal || b == value.Decimal {
		return value.Real
	}
	return value.Long
}

// scalar compiles node without input rows and evaluates it once.
func (x *executor) scalar(node syntax.Expression, e *env) (any, error) {
	c, err := x.compile(node, e.with(nil))
	if err != nil {
		return nil, err
	}
	return c.eval(0), nil
}

// count evaluates a non-negative count, such as take's, failing at node
// with message otherwise.
func (x *executor) count(node syntax.Expression, e *env, at syntax.Node, message string) (int, error) {
	v, err := x.scalar(node, e)
	if err != nil {
		return 0, err
	}
	n, ok := toLong(v)
	if !ok || n < 0 {
		return 0, errorAt(at, "%s", message)
	}
	return int(n), nil
}

// asReal turns an int64 into a float64, for columns of type real.
func asReal(v any) any {
	if n, ok := v.(int64); ok {
		return float64(n)
	}
	return v
}

// realSlice makes the values of a real column float64s.
func realSlice(s table.Slice) {
	for i, v := range s {
		s[i] = asReal(v)
	}
}
