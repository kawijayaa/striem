package engine

import (
	"math"
	"regexp"
	"strings"

	"github.com/kawijayaa/striem/next/internal/syntax"
	"github.com/kawijayaa/striem/next/internal/table"
	"github.com/kawijayaa/striem/next/internal/value"
)

func (x *executor) compileBinary(n *syntax.BinaryExpression, e *env) (*cexpr, error) {
	op := strings.ToLower(n.Operator)
	switch op {
	case "in", "!in", "in~", "!in~", "has_any", "has_all":
		return x.compileIn(n, op, e)
	case "between", "!between":
		return x.compileBetween(n, op, e)
	}
	left, err := x.compile(n.Left, e)
	if err != nil {
		return nil, err
	}
	right, err := x.compile(n.Right, e)
	if err != nil {
		return nil, err
	}
	lf, rf := left.eval, right.eval
	var out *cexpr
	switch op {
	case "and":
		out = dynamicExpr(value.Bool, func(i int) any {
			l := lf(i)
			if b, ok := l.(bool); ok && !b {
				return false
			}
			r := rf(i)
			if b, ok := r.(bool); ok && !b {
				return false
			}
			if l == nil || r == nil {
				return nil
			}
			return true
		})
	case "or":
		out = dynamicExpr(value.Bool, func(i int) any {
			l := lf(i)
			if truthy(l) {
				return true
			}
			r := rf(i)
			if truthy(r) {
				return true
			}
			if l == nil || r == nil {
				return nil
			}
			return false
		})
	case "+", "-", "*", "/", "%":
		return arithmetic(n, op, left, right)
	case "==", "!=", "<>", "<", "<=", ">", ">=":
		return comparison(n, op, left, right)
	case "=~", "!~":
		out = stringPredicate(left, right, op == "!~", func(a, b string) bool { return strings.EqualFold(a, b) })
	case "matches regex":
		if right.isConst {
			pattern := toStr(right.eval(0))
			re, err := compileRegex(pattern)
			if err != nil {
				return nil, errorAt(n.Right, "invalid regular expression: %v", err)
			}
			out = dynamicExpr(value.Bool, func(i int) any {
				v := lf(i)
				if v == nil && left.typ != value.String {
					return nil
				}
				return re.MatchString(toStr(v))
			})
		} else {
			out = dynamicExpr(value.Bool, func(i int) any {
				re, err := cachedRegex(toStr(rf(i)))
				if err != nil {
					return nil
				}
				return re.MatchString(toStr(lf(i)))
			})
		}
	default:
		if pred, negated, ok := stringOperator(op); ok {
			if right.isConst {
				term := toStr(right.eval(0))
				match := pred(term)
				out = prefilter(left, op, term, negated, match, dynamicExpr(value.Bool, func(i int) any {
					v := lf(i)
					if v == nil && left.typ != value.String && left.typ != value.Dynamic {
						return nil
					}
					return match(toStr(v)) != negated
				}))
			} else {
				out = dynamicExpr(value.Bool, func(i int) any {
					return pred(toStr(rf(i)))(toStr(lf(i))) != negated
				})
			}
			break
		}
		return nil, errorAt(n, "unsupported operator %s", n.Operator)
	}
	return fold(out, left, right), nil
}

func stringPredicate(left, right *cexpr, negated bool, match func(a, b string) bool) *cexpr {
	lf, rf := left.eval, right.eval
	return fold(dynamicExpr(value.Bool, func(i int) any {
		l, r := lf(i), rf(i)
		if (l == nil && left.typ != value.String) || (r == nil && right.typ != value.String) {
			if l == nil && r == nil {
				return !negated
			}
			return negated
		}
		return match(toStr(l), toStr(r)) != negated
	}), left, right)
}

// stringOperator returns a matcher factory for the string operators.
func stringOperator(op string) (func(term string) func(string) bool, bool, bool) {
	negated := strings.HasPrefix(op, "!") || strings.HasPrefix(op, "not")
	base := strings.TrimPrefix(strings.TrimPrefix(op, "!"), "not")
	switch base {
	case "has":
		return func(t string) func(string) bool { return hasMatcher(t, false) }, negated, true
	case "has_cs":
		return func(t string) func(string) bool { return hasMatcher(t, true) }, negated, true
	case "hasprefix":
		return func(t string) func(string) bool { return hasPrefixMatcher(t, false) }, negated, true
	case "hasprefix_cs":
		return func(t string) func(string) bool { return hasPrefixMatcher(t, true) }, negated, true
	case "hassuffix":
		return func(t string) func(string) bool { return hasSuffixMatcher(t, false) }, negated, true
	case "hassuffix_cs":
		return func(t string) func(string) bool { return hasSuffixMatcher(t, true) }, negated, true
	case "contains":
		return func(t string) func(string) bool {
			lower := strings.ToLower(t)
			return func(s string) bool { return containsFold(s, lower) }
		}, negated, true
	case "contains_cs", "containscs":
		return func(t string) func(string) bool { return func(s string) bool { return strings.Contains(s, t) } }, negated, true
	case "startswith":
		return func(t string) func(string) bool {
			return func(s string) bool { return len(s) >= len(t) && strings.EqualFold(s[:len(t)], t) }
		}, negated, true
	case "startswith_cs":
		return func(t string) func(string) bool { return func(s string) bool { return strings.HasPrefix(s, t) } }, negated, true
	case "endswith":
		return func(t string) func(string) bool {
			return func(s string) bool { return len(s) >= len(t) && strings.EqualFold(s[len(s)-len(t):], t) }
		}, negated, true
	case "endswith_cs":
		return func(t string) func(string) bool { return func(s string) bool { return strings.HasSuffix(s, t) } }, negated, true
	}
	return nil, false, false
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// indexFold finds lowerTerm in s, comparing ASCII letters case-insensitively.
func indexFold(s, lowerTerm string, from int) int {
	n := len(lowerTerm)
	if n == 0 {
		return from
	}
	first := lowerTerm[0]
	upperFirst := first
	if first >= 'a' && first <= 'z' {
		upperFirst = first - 32
	}
	for i := from; i+n <= len(s); i++ {
		c := s[i]
		if c != first && c != upperFirst {
			continue
		}
		j := 1
		for ; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 32
			}
			if c != lowerTerm[j] {
				break
			}
		}
		if j == n {
			return i
		}
	}
	return -1
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func containsFold(s, lowerTerm string) bool {
	if isASCII(lowerTerm) {
		return indexFold(s, lowerTerm, 0) >= 0
	}
	return strings.Contains(strings.ToLower(s), lowerTerm)
}

// termSearch finds term in s where both ends fall on term boundaries.
func termSearch(s, term string, caseSensitive bool, needStart, needEnd bool) bool {
	if term == "" {
		return false
	}
	find := func(from int) int {
		if caseSensitive {
			i := strings.Index(s[from:], term)
			if i < 0 {
				return -1
			}
			return from + i
		}
		return indexFold(s, term, from)
	}
	if !caseSensitive && !isASCII(term) {
		s = strings.ToLower(s)
		caseSensitive = true
	}
	startOK := !isAlnum(term[0])
	endOK := !isAlnum(term[len(term)-1])
	for from := 0; from <= len(s)-len(term); {
		i := find(from)
		if i < 0 {
			return false
		}
		end := i + len(term)
		before := !needStart || startOK || i == 0 || !isAlnum(s[i-1])
		after := !needEnd || endOK || end == len(s) || !isAlnum(s[end])
		if before && after {
			return true
		}
		from = i + 1
	}
	return false
}

func hasMatcher(term string, caseSensitive bool) func(string) bool {
	if !caseSensitive {
		term = strings.ToLower(term)
	}
	return func(s string) bool { return termSearch(s, term, caseSensitive, true, true) }
}

func hasPrefixMatcher(term string, caseSensitive bool) func(string) bool {
	if !caseSensitive {
		term = strings.ToLower(term)
	}
	return func(s string) bool { return termSearch(s, term, caseSensitive, true, false) }
}

func hasSuffixMatcher(term string, caseSensitive bool) func(string) bool {
	if !caseSensitive {
		term = strings.ToLower(term)
	}
	return func(s string) bool { return termSearch(s, term, caseSensitive, false, true) }
}

// MaxRegexLength bounds regular expressions. RE2 runs in linear time, so
// length is the only cost a query controls.
const MaxRegexLength = 4096

func compileRegex(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > MaxRegexLength {
		return nil, errLong
	}
	return regexp.Compile(pattern)
}

type stringError string

func (s stringError) Error() string { return string(s) }

const errLong = stringError("the regular expression is too long")

var regexCache = newLRU[string, *regexp.Regexp](256)

func cachedRegex(pattern string) (*regexp.Regexp, error) {
	if re, ok := regexCache.get(pattern); ok {
		return re, nil
	}
	re, err := compileRegex(pattern)
	if err != nil {
		return nil, err
	}
	regexCache.put(pattern, re)
	return re, nil
}

// arithmetic compiles + - * / %.
func arithmetic(n *syntax.BinaryExpression, op string, left, right *cexpr) (*cexpr, error) {
	lt, rt := left.typ, right.typ
	lf, rf := left.eval, right.eval
	var out *cexpr
	if op == "+" && lt == value.String && rt == value.String {
		return nil, errorAt(n, "use strcat() to join strings")
	}
	switch {
	case lt == value.Dynamic || rt == value.Dynamic || lt == value.Null || rt == value.Null:
		out = dynamicExpr(value.Dynamic, func(i int) any { return arith(op, lf(i), rf(i)) })
	case lt.Numeric() && rt.Numeric():
		typ := numericResult(lt, rt)
		if typ == value.Long && (lt == value.Int && rt == value.Int) {
			typ = value.Int
		}
		out = dynamicExpr(typ, func(i int) any { return arith(op, lf(i), rf(i)) })
	case lt == value.Datetime && rt == value.Timespan && (op == "+" || op == "-"),
		lt == value.Timespan && rt == value.Datetime && op == "+":
		out = dynamicExpr(value.Datetime, func(i int) any { return arith(op, lf(i), rf(i)) })
	case lt == value.Datetime && rt == value.Datetime && op == "-":
		out = dynamicExpr(value.Timespan, func(i int) any { return arith(op, lf(i), rf(i)) })
	case lt == value.Timespan && rt == value.Timespan:
		typ := value.Timespan
		if op == "/" {
			typ = value.Real
		} else if op == "*" {
			return nil, errorAt(n, "cannot multiply two timespans")
		}
		out = dynamicExpr(typ, func(i int) any { return arith(op, lf(i), rf(i)) })
	case lt == value.Timespan && rt.Numeric() && (op == "*" || op == "/"),
		lt.Numeric() && rt == value.Timespan && op == "*":
		out = dynamicExpr(value.Timespan, func(i int) any { return arith(op, lf(i), rf(i)) })
	default:
		return nil, errorAt(n, "operator %s cannot be applied to %s and %s", op, lt, rt)
	}
	return fold(out, left, right), nil
}

// arith applies an arithmetic operator to runtime values.
func arith(op string, a, b any) any {
	if a == nil || b == nil {
		return nil
	}
	switch x := a.(type) {
	case int64:
		switch y := b.(type) {
		case int64:
			return longArith(op, x, y)
		case float64:
			return realArith(op, float64(x), y)
		case value.TimespanValue:
			if op == "*" {
				return value.TimespanValue(x * int64(y))
			}
		}
	case float64:
		switch y := b.(type) {
		case int64:
			return realArith(op, x, float64(y))
		case float64:
			return realArith(op, x, y)
		case value.TimespanValue:
			if op == "*" {
				return value.TimespanValue(int64(x * float64(y)))
			}
		}
	case value.DatetimeValue:
		switch y := b.(type) {
		case value.TimespanValue:
			if op == "+" {
				return value.DatetimeValue(int64(x) + int64(y))
			}
			if op == "-" {
				return value.DatetimeValue(int64(x) - int64(y))
			}
		case value.DatetimeValue:
			if op == "-" {
				return value.TimespanValue(int64(x) - int64(y))
			}
		}
	case value.TimespanValue:
		switch y := b.(type) {
		case value.TimespanValue:
			switch op {
			case "+":
				return x + y
			case "-":
				return x - y
			case "/":
				if y == 0 {
					return nil
				}
				return float64(x) / float64(y)
			case "%":
				if y == 0 {
					return nil
				}
				return x % y
			}
		case value.DatetimeValue:
			if op == "+" {
				return value.DatetimeValue(int64(x) + int64(y))
			}
		case int64:
			switch op {
			case "*":
				return x * value.TimespanValue(y)
			case "/":
				if y == 0 {
					return nil
				}
				return value.TimespanValue(float64(x) / float64(y))
			}
		case float64:
			switch op {
			case "*":
				return value.TimespanValue(float64(x) * y)
			case "/":
				if y == 0 {
					return nil
				}
				return value.TimespanValue(float64(x) / y)
			}
		}
	case bool, string:
		return nil
	}
	return nil
}

func longArith(op string, x, y int64) any {
	switch op {
	case "+":
		return x + y
	case "-":
		return x - y
	case "*":
		return x * y
	case "/":
		if y == 0 {
			return nil
		}
		if x == math.MinInt64 && y == -1 {
			return nil
		}
		return x / y
	case "%":
		if y == 0 || y == -1 {
			if y == -1 {
				return int64(0)
			}
			return nil
		}
		return x % y
	}
	return nil
}

func realArith(op string, x, y float64) any {
	switch op {
	case "+":
		return x + y
	case "-":
		return x - y
	case "*":
		return x * y
	case "/":
		return x / y
	case "%":
		return math.Mod(x, y)
	}
	return nil
}

// comparison compiles == != < <= > >=.
func comparison(n *syntax.BinaryExpression, op string, left, right *cexpr) (*cexpr, error) {
	if op == "<>" {
		op = "!="
	}
	lt, rt := left.typ, right.typ
	lf, rf := left.eval, right.eval
	// Convert constants to the other side's type once: a datetime compared
	// with a string literal, or a long with a real.
	if lt != rt {
		if right.isConst && lt != value.Dynamic {
			if converted := value.Convert(right.eval(0), lt); converted != nil || right.eval(0) == nil {
				if lt == value.Datetime || lt == value.Timespan || (lt.Numeric() && rt == value.String) {
					c := converted
					rf = func(int) any { return c }
					rt = lt
				}
			}
		} else if left.isConst && rt != value.Dynamic {
			if converted := value.Convert(left.eval(0), rt); converted != nil {
				if rt == value.Datetime || rt == value.Timespan || (rt.Numeric() && lt == value.String) {
					c := converted
					lf = func(int) any { return c }
					lt = rt
				}
			}
		}
	}
	stringy := (lt == value.String || lt == value.Guid) && (rt == value.String || rt == value.Guid)
	dynamicSide := lt == value.Dynamic || rt == value.Dynamic
	if !stringy && !dynamicSide && lt != rt && !(lt.Numeric() && rt.Numeric()) && lt != value.Null && rt != value.Null {
		if !(lt == value.String || rt == value.String) {
			return nil, errorAt(n, "cannot compare %s with %s", lt, rt)
		}
	}
	var test func(c int) bool
	switch op {
	case "==":
		test = func(c int) bool { return c == 0 }
	case "!=":
		test = func(c int) bool { return c != 0 }
	case "<":
		test = func(c int) bool { return c < 0 }
	case "<=":
		test = func(c int) bool { return c <= 0 }
	case ">":
		test = func(c int) bool { return c > 0 }
	case ">=":
		test = func(c int) bool { return c >= 0 }
	}
	equality := op == "==" || op == "!="
	ltyp, rtyp := lt, rt
	out := dynamicExpr(value.Bool, func(i int) any {
		a, b := lf(i), rf(i)
		if stringy {
			if a == nil {
				a = ""
			}
			if b == nil {
				b = ""
			}
		}
		if a == nil || b == nil {
			if a == nil && b == nil && equality {
				return op == "=="
			}
			if equality {
				return op == "!="
			}
			return nil
		}
		if dynamicSide {
			a, b = alignDynamic(a, b, ltyp, rtyp)
			if a == nil || b == nil {
				return nil
			}
		} else if ltyp != rtyp {
			a, b = alignDynamic(a, b, ltyp, rtyp)
			if a == nil || b == nil {
				return nil
			}
		}
		if equality {
			return value.Equal(a, b) == (op == "==")
		}
		if !orderable(a, b) {
			return nil
		}
		return test(value.Compare(a, b))
	})
	return fold(out, left, right), nil
}

func orderable(a, b any) bool {
	switch a.(type) {
	case int64, float64:
		switch b.(type) {
		case int64, float64:
			return true
		}
		return false
	case string:
		_, ok := b.(string)
		return ok
	case value.DatetimeValue:
		_, ok := b.(value.DatetimeValue)
		return ok
	case value.TimespanValue:
		_, ok := b.(value.TimespanValue)
		return ok
	case bool:
		_, ok := b.(bool)
		return ok
	}
	return false
}

// alignDynamic converts the dynamic side of a comparison to the other
// side's runtime type.
func alignDynamic(a, b any, at, bt value.Type) (any, any) {
	switch b.(type) {
	case string:
		if _, ok := a.(string); !ok {
			if at == value.Dynamic {
				switch a.(type) {
				case value.Bag, []any:
					return value.ToString(a), b
				}
				return value.ToString(a), b
			}
			if converted := value.Convert(b, value.StaticType(a)); converted != nil {
				return a, converted
			}
			return value.ToString(a), b
		}
	case int64, float64:
		switch a.(type) {
		case int64, float64:
			return a, b
		case string:
			if at == value.Dynamic {
				// A dynamic string never equals a number.
				return a, b
			}
			if bt == value.Dynamic {
				if converted := value.Convert(a, value.Real); converted != nil {
					return converted, b
				}
				return a, value.ToString(b)
			}
			if f, ok := value.ToReal(a); ok {
				return f, b
			}
			return nil, nil
		case bool:
			if bt == value.Dynamic || at == value.Dynamic {
				return a, value.Convert(b, value.Bool)
			}
		}
	case value.DatetimeValue:
		if _, ok := a.(value.DatetimeValue); !ok {
			return value.Convert(a, value.Datetime), b
		}
	case value.TimespanValue:
		if _, ok := a.(value.TimespanValue); !ok {
			return value.Convert(a, value.Timespan), b
		}
	case bool:
		if _, ok := a.(bool); !ok {
			return value.Convert(a, value.Bool), b
		}
	}
	switch a.(type) {
	case string:
		if _, ok := b.(string); !ok {
			if bt == value.Dynamic {
				return a, value.ToString(b)
			}
		}
	case value.DatetimeValue:
		if _, ok := b.(value.DatetimeValue); !ok {
			return a, value.Convert(b, value.Datetime)
		}
	case value.TimespanValue:
		if _, ok := b.(value.TimespanValue); !ok {
			return a, value.Convert(b, value.Timespan)
		}
	}
	return a, b
}

// compileIn compiles in, !in, in~, !in~, has_any and has_all.
func (x *executor) compileIn(n *syntax.BinaryExpression, op string, e *env) (*cexpr, error) {
	left, err := x.compile(n.Left, e)
	if err != nil {
		return nil, err
	}
	var items []*cexpr
	addValues := func(values []any, t value.Type) {
		for _, v := range values {
			items = append(items, constant(v, t))
		}
	}
	list, isList := n.Right.(*syntax.ListExpression)
	if !isList {
		list = &syntax.ListExpression{Items: []syntax.Expression{n.Right}, Span: n.Right.NodeSpan()}
	}
	for _, item := range list.Items {
		if p, ok := item.(*syntax.PipelineExpression); ok {
			t, err := x.pipeline(p.Pipeline, e.scope)
			if err != nil {
				return nil, err
			}
			if len(t.Columns) == 0 {
				return nil, errorAt(item, "the subquery has no columns")
			}
			values := make([]any, t.Rows)
			for i := range values {
				x.check()
				values[i] = t.Vectors[0].Get(i)
			}
			addValues(values, t.Columns[0].Type)
			continue
		}
		if name, ok := item.(*syntax.NameExpression); ok && e.column(unquoteName(name.Name)) == nil {
			if b := e.scope.lookup(unquoteName(name.Name)); (b != nil && b.kind == bindTabular) || b == nil {
				var t *table.Table
				if b != nil {
					t, err = x.tabularBinding(b, item)
				} else if ct, found := x.catalogTable(unquoteName(name.Name)); found {
					t = ct
				}
				if err != nil {
					return nil, err
				}
				if t != nil {
					if len(t.Columns) == 0 {
						return nil, errorAt(item, "the table has no columns")
					}
					values := make([]any, t.Rows)
					for i := range values {
						x.check()
						values[i] = t.Vectors[0].Get(i)
					}
					addValues(values, t.Columns[0].Type)
					continue
				}
			}
		}
		c, err := x.compile(item, e)
		if err != nil {
			return nil, err
		}
		if c.typ == value.Dynamic && c.isConst {
			// A dynamic array contributes its elements.
			if array, ok := c.eval(0).([]any); ok {
				for _, v := range array {
					items = append(items, constant(v, value.Dynamic))
				}
				continue
			}
		}
		items = append(items, c)
	}
	negated := strings.HasPrefix(op, "!")
	caseless := strings.HasSuffix(op, "~")
	lf, ltyp := left.eval, left.typ
	allConst := true
	for _, item := range items {
		if !item.isConst {
			allConst = false
		}
	}
	if op == "has_any" || op == "has_all" {
		all := op == "has_all"
		var matchers []func(string) bool
		if allConst {
			for _, item := range items {
				if v := item.eval(0); v != nil {
					matchers = append(matchers, hasMatcher(toStr(v), false))
				}
			}
		}
		out := dynamicExpr(value.Bool, func(i int) any {
			s := toStr(lf(i))
			ms := matchers
			if !allConst {
				ms = ms[:0:0]
				for _, item := range items {
					if v := item.eval(i); v != nil {
						if array, ok := v.([]any); ok {
							for _, element := range array {
								ms = append(ms, hasMatcher(toStr(element), false))
							}
							continue
						}
						ms = append(ms, hasMatcher(toStr(v), false))
					}
				}
			}
			if len(ms) == 0 {
				return all
			}
			for _, m := range ms {
				if m(s) != all {
					return !all
				}
			}
			return all
		})
		return fold(out, append(items, left)...), nil
	}
	if allConst {
		set := map[string]bool{}
		hasNull := false
		var key []byte
		for _, item := range items {
			v := item.eval(0)
			if v == nil {
				hasNull = true
				continue
			}
			v = inKey(v, ltyp, caseless)
			key = value.HashKey(key[:0], v)
			set[string(key)] = true
		}
		out := dynamicExpr(value.Bool, func(i int) any {
			v := lf(i)
			if v == nil {
				if ltyp == value.String {
					v = ""
				} else {
					return hasNull != negated
				}
			}
			v = inKey(v, ltyp, caseless)
			k := value.HashKey(nil, v)
			return set[string(k)] != negated
		})
		return fold(out, left), nil
	}
	out := dynamicExpr(value.Bool, func(i int) any {
		v := lf(i)
		if v == nil && ltyp == value.String {
			v = ""
		}
		v = inKey(v, ltyp, caseless)
		for _, item := range items {
			w := item.eval(i)
			if array, ok := w.([]any); ok && item.typ == value.Dynamic {
				for _, element := range array {
					if value.Equal(v, inKey(element, ltyp, caseless)) {
						return !negated
					}
				}
				continue
			}
			if v != nil && value.Equal(v, inKey(w, ltyp, caseless)) {
				return !negated
			}
		}
		return negated
	})
	return fold(out, append(items, left)...), nil
}

// inKey normalizes a value for in and in~: strings for string columns,
// lowered for in~.
func inKey(v any, t value.Type, caseless bool) any {
	if v == nil {
		return nil
	}
	if t == value.String || t == value.Guid || caseless {
		s := toStr(v)
		if caseless {
			s = strings.ToLower(s)
		}
		return s
	}
	switch t {
	case value.Datetime:
		if _, ok := v.(value.DatetimeValue); !ok {
			if d, ok := value.ToDatetime(v); ok {
				return d
			}
		}
	case value.Timespan:
		if _, ok := v.(value.TimespanValue); !ok {
			if d, ok := value.ToTimespan(v); ok {
				return d
			}
		}
	case value.Long, value.Int, value.Real:
		if s, ok := v.(string); ok {
			if f, ok := value.ToReal(s); ok {
				return f
			}
		}
	}
	return v
}

func (x *executor) compileBetween(n *syntax.BinaryExpression, op string, e *env) (*cexpr, error) {
	left, err := x.compile(n.Left, e)
	if err != nil {
		return nil, err
	}
	list, ok := n.Right.(*syntax.ListExpression)
	if !ok || len(list.Items) != 2 {
		return nil, errorAt(n, "between requires (low .. high)")
	}
	low, err := x.compile(list.Items[0], e)
	if err != nil {
		return nil, err
	}
	high, err := x.compile(list.Items[1], e)
	if err != nil {
		return nil, err
	}
	negated := op == "!between"
	lf, lo, hi := left.eval, low.eval, high.eval
	out := dynamicExpr(value.Bool, func(i int) any {
		v, a, b := lf(i), lo(i), hi(i)
		if v == nil || a == nil || b == nil {
			return nil
		}
		// datetime .. timespan means [low, low + span].
		if d, ok := a.(value.DatetimeValue); ok {
			if span, ok := b.(value.TimespanValue); ok {
				b = value.DatetimeValue(int64(d) + int64(span))
			}
		}
		v, a = alignDynamic(v, a, left.typ, low.typ)
		v, b = alignDynamic(v, b, left.typ, high.typ)
		if !orderable(v, a) || !orderable(v, b) {
			return nil
		}
		inside := value.Compare(v, a) >= 0 && value.Compare(v, b) <= 0
		return inside != negated
	})
	return fold(out, left, low, high), nil
}
