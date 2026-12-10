package engine

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/value"
)

// MaxArrayBuild bounds arrays that functions such as range and repeat
// build.
const MaxArrayBuild = 1 << 20

func array(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func parseJSONValue(v any) any {
	switch x := v.(type) {
	case string:
		parsed, err := value.ParseJSONString(x)
		if err != nil {
			return x
		}
		return parsed
	}
	return v
}

func init() {
	register("parse_json todynamic toobject parsejson", 1, 1, ret(value.Dynamic), func(a []any) any { return parseJSONValue(a[0]) })
	register("dynamic_to_json", 1, 1, ret(value.String), func(a []any) any { return value.JSON(a[0]) })
	registerPrepared("gettype", 1, 1, ret(value.String), func(_ *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		// Integers inside dynamic values report int when they fit 32 bits.
		dynamic := args[0].typ == value.Dynamic
		return func(a []any) any {
			switch v := a[0].(type) {
			case value.Bag:
				return "dictionary"
			case []any:
				return "array"
			case nil:
				return "null"
			case int64:
				if dynamic && v >= math.MinInt32 && v <= math.MaxInt32 {
					return "int"
				}
			}
			return value.TypeOf(a[0])
		}, nil
	})
	register("array_length arraylength", 1, 1, ret(value.Long), func(a []any) any {
		if x, ok := array(a[0]); ok {
			return int64(len(x))
		}
		return nil
	})
	register("array_concat", 1, 64, ret(value.Dynamic), func(a []any) any {
		out := []any{}
		for _, v := range a {
			x, ok := array(v)
			if !ok {
				return nil
			}
			out = append(out, x...)
			if len(out) > MaxArrayBuild {
				return nil
			}
		}
		return out
	})
	register("array_slice", 3, 3, ret(value.Dynamic), func(a []any) any {
		x, ok := array(a[0])
		start, ok1 := toLong(a[1])
		end, ok2 := toLong(a[2])
		if !ok || !ok1 || !ok2 {
			return nil
		}
		n := int64(len(x))
		if start < 0 {
			start += n
		}
		if end < 0 {
			end += n
		}
		start = max(start, 0)
		end = min(end, n-1)
		if start > end {
			return []any{}
		}
		return append([]any{}, x[start:end+1]...)
	})
	register("array_index_of", 2, 5, ret(value.Long), func(a []any) any {
		x, ok := array(a[0])
		if !ok {
			return nil
		}
		return nthIndex(a[2:], len(x), true, func(from, to int) (int, int) {
			for k := from; k < to; k++ {
				if x[k] != nil && a[1] != nil && value.Equal(x[k], a[1]) {
					return k, k + 1
				}
			}
			return -1, 0
		})
	})
	register("array_reverse", 1, 1, ret(value.Dynamic), func(a []any) any {
		x, ok := array(a[0])
		if !ok {
			return nil
		}
		out := make([]any, len(x))
		for k, v := range x {
			out[len(x)-1-k] = v
		}
		return out
	})
	// The sorts reorder further arrays like the first; nulls_last is an
	// optional last Boolean.
	sorter := func(desc bool) func([]any) any {
		return func(a []any) any {
			nullsLast := true
			if b, ok := a[len(a)-1].(bool); ok && len(a) > 1 {
				nullsLast, a = b, a[:len(a)-1]
			}
			x, ok := array(a[0])
			if !ok {
				return nil
			}
			order := make([]int, len(x))
			for k := range order {
				order[k] = k
			}
			sort.SliceStable(order, func(i, j int) bool {
				p, q := x[order[i]], x[order[j]]
				if p == nil || q == nil {
					return p != q && (p == nil) != nullsLast
				}
				if desc {
					return value.Compare(p, q) > 0
				}
				return value.Compare(p, q) < 0
			})
			out := make([]any, len(a))
			for k, v := range a {
				y, ok := array(v)
				if !ok || len(y) != len(x) {
					return nil
				}
				sorted := make([]any, len(y))
				for i, o := range order {
					sorted[i] = y[o]
				}
				out[k] = sorted
			}
			if len(out) == 1 {
				return out[0]
			}
			return out
		}
	}
	register("array_sort_asc", 1, -1, ret(value.Dynamic), sorter(false))
	register("array_sort_desc", 1, -1, ret(value.Dynamic), sorter(true))
	register("array_sum", 1, 1, ret(value.Real), func(a []any) any {
		x, ok := array(a[0])
		if !ok {
			return nil
		}
		sum := 0.0
		for _, v := range x {
			f, ok := toReal(v)
			if !ok {
				return nil
			}
			sum += f
		}
		return sum
	})
	register("array_iff array_iif", 3, 3, ret(value.Dynamic), func(a []any) any {
		conditions, ok := array(a[0])
		if !ok {
			return nil
		}
		pick := func(v any, k int) any {
			if x, ok := array(v); ok {
				if k < len(x) {
					return x[k]
				}
				return nil
			}
			return v
		}
		out := make([]any, len(conditions))
		for k, c := range conditions {
			if truthy(c) {
				out[k] = pick(a[1], k)
			} else {
				out[k] = pick(a[2], k)
			}
		}
		return out
	})
	rotate := func(left bool) func([]any) any {
		return func(a []any) any {
			x, ok := array(a[0])
			n, ok2 := toLong(a[1])
			if !ok || !ok2 {
				return nil
			}
			if len(x) == 0 {
				return []any{}
			}
			if !left {
				n = -n
			}
			shift := int(((n % int64(len(x))) + int64(len(x))) % int64(len(x)))
			return append(append([]any{}, x[shift:]...), x[:shift]...)
		}
	}
	register("array_rotate_left", 2, 2, ret(value.Dynamic), rotate(true))
	register("array_rotate_right", 2, 2, ret(value.Dynamic), rotate(false))
	shift := func(left bool) func([]any) any {
		return func(a []any) any {
			x, ok := array(a[0])
			n, ok2 := toLong(a[1])
			if !ok || !ok2 {
				return nil
			}
			var fill any
			if len(a) > 2 {
				fill = a[2]
			}
			if !left {
				n = -n
			}
			out := make([]any, len(x))
			for k := range out {
				j := int64(k) + n
				if j >= 0 && j < int64(len(x)) {
					out[k] = x[j]
				} else {
					out[k] = fill
				}
			}
			return out
		}
	}
	register("array_shift_left", 2, 3, ret(value.Dynamic), shift(true))
	register("array_shift_right", 2, 3, ret(value.Dynamic), shift(false))
	register("array_split", 2, 2, ret(value.Dynamic), func(a []any) any {
		x, ok := array(a[0])
		if !ok {
			return nil
		}
		var indexes []int64
		if list, ok := array(a[1]); ok {
			for _, v := range list {
				n, _ := toLong(v)
				indexes = append(indexes, n)
			}
		} else if n, ok := toLong(a[1]); ok {
			indexes = []int64{n}
		}
		out := []any{}
		start := int64(0)
		for _, i := range indexes {
			if i < 0 {
				i += int64(len(x))
			}
			i = min(max(i, start), int64(len(x)))
			out = append(out, append([]any{}, x[start:i]...))
			start = i
		}
		return append(out, append([]any{}, x[start:]...))
	})
	register("bag_keys", 1, 1, ret(value.Dynamic), func(a []any) any {
		bag, ok := a[0].(value.Bag)
		if !ok {
			return nil
		}
		out := []any{}
		for _, k := range bag.Keys() {
			out = append(out, k)
		}
		return out
	})
	register("bag_has_key", 2, 2, ret(value.Bool), func(a []any) any {
		bag, ok := a[0].(value.Bag)
		if !ok {
			return nil
		}
		key := str(a[1])
		if _, found := bag[key]; found {
			return true
		}
		// A JSONPath key such as $.a.b.
		if strings.HasPrefix(key, "$") {
			_, found := jsonPath(bag, key)
			return found
		}
		return false
	})
	register("bag_merge", 1, 64, ret(value.Dynamic), func(a []any) any {
		out := value.Bag{}
		for _, v := range a {
			bag, ok := v.(value.Bag)
			if !ok {
				continue
			}
			for k, item := range bag {
				if _, exists := out[k]; !exists {
					out[k] = item
				}
			}
		}
		return out
	})
	register("bag_remove_keys", 2, 2, ret(value.Dynamic), func(a []any) any {
		bag, ok := a[0].(value.Bag)
		keys, ok2 := array(a[1])
		if !ok || !ok2 {
			return nil
		}
		for _, k := range keys {
			path := []string{str(k)}
			if strings.HasPrefix(path[0], "$") {
				path = nil
				for _, m := range jsonPathStep.FindAllStringSubmatch(str(k)[1:], -1) {
					path = append(path, m[1]+m[2]+m[3])
				}
			}
			if len(path) > 0 {
				bag = withoutKey(bag, path)
			}
		}
		return bag
	})
	register("bag_set_key", 3, 3, ret(value.Dynamic), func(a []any) any {
		bag, ok := a[0].(value.Bag)
		if !ok {
			return nil
		}
		out := value.Bag{}
		for k, v := range bag {
			out[k] = v
		}
		out[str(a[1])] = a[2]
		return out
	})
	register("bag_zip", 2, 2, ret(value.Dynamic), func(a []any) any {
		keys, ok1 := array(a[0])
		values, ok2 := array(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		out := value.Bag{}
		for k, key := range keys {
			s, ok := key.(string)
			if !ok {
				continue
			}
			if k < len(values) {
				out[s] = values[k]
			} else {
				out[s] = nil
			}
		}
		return out
	})
	register("pack bag_pack pack_dictionary", 0, 128, ret(value.Dynamic), func(a []any) any {
		if len(a)%2 != 0 {
			return nil
		}
		out := value.Bag{}
		for k := 0; k+1 < len(a); k += 2 {
			out[str(a[k])] = a[k+1]
		}
		return out
	})
	register("pack_array", 0, 256, ret(value.Dynamic), func(a []any) any { return append([]any{}, a...) })
	register("set_has_element", 2, 2, ret(value.Bool), func(a []any) any {
		x, ok := array(a[0])
		if !ok {
			return nil
		}
		for _, v := range x {
			if v != nil && a[1] != nil && value.Equal(v, a[1]) {
				return true
			}
		}
		return false
	})
	setOp := func(op string) func([]any) any {
		return func(a []any) any {
			var sets [][]any
			for _, v := range a {
				x, ok := array(v)
				if !ok {
					return nil
				}
				sets = append(sets, x)
			}
			key := func(v any) string { return string(value.HashKey(nil, v)) }
			out := []any{}
			seen := map[string]bool{}
			switch op {
			case "union":
				for _, s := range sets {
					for _, v := range s {
						if k := key(v); !seen[k] {
							seen[k] = true
							out = append(out, v)
						}
					}
				}
			case "intersect", "difference":
				others := make([]map[string]bool, len(sets)-1)
				for k, s := range sets[1:] {
					others[k] = map[string]bool{}
					for _, v := range s {
						others[k][key(v)] = true
					}
				}
				for _, v := range sets[0] {
					k := key(v)
					if seen[k] {
						continue
					}
					in := 0
					for _, o := range others {
						if o[k] {
							in++
						}
					}
					if (op == "intersect" && in == len(others)) || (op == "difference" && in == 0) {
						seen[k] = true
						out = append(out, v)
					}
				}
			}
			return out
		}
	}
	register("set_union", 2, 64, ret(value.Dynamic), setOp("union"))
	register("set_intersect", 2, 64, ret(value.Dynamic), setOp("intersect"))
	register("set_difference", 2, 64, ret(value.Dynamic), setOp("difference"))
	register("set_equals", 2, 2, ret(value.Bool), func(a []any) any {
		x, ok1 := array(a[0])
		y, ok2 := array(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		sx, sy := map[string]bool{}, map[string]bool{}
		for _, v := range x {
			sx[string(value.HashKey(nil, v))] = true
		}
		for _, v := range y {
			sy[string(value.HashKey(nil, v))] = true
		}
		if len(sx) != len(sy) {
			return false
		}
		for k := range sx {
			if !sy[k] {
				return false
			}
		}
		return true
	})
	register("jaccard_index", 2, 2, ret(value.Real), func(a []any) any {
		x, ok1 := array(a[0])
		y, ok2 := array(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		sx, sy := map[string]bool{}, map[string]bool{}
		for _, v := range x {
			sx[string(value.HashKey(nil, v))] = true
		}
		for _, v := range y {
			sy[string(value.HashKey(nil, v))] = true
		}
		union := len(sx)
		inter := 0
		for k := range sy {
			if sx[k] {
				inter++
			} else {
				union++
			}
		}
		if union == 0 {
			return nil
		}
		return float64(inter) / float64(union)
	})
	register("zip", 2, 64, ret(value.Dynamic), func(a []any) any {
		var arrays [][]any
		longest := 0
		for _, v := range a {
			x, ok := array(v)
			if !ok {
				return nil
			}
			arrays = append(arrays, x)
			longest = max(longest, len(x))
		}
		out := make([]any, longest)
		for k := range out {
			row := make([]any, len(arrays))
			for j, x := range arrays {
				if k < len(x) {
					row[j] = x[k]
				}
			}
			out[k] = row
		}
		return out
	})
	register("range", 2, 3, ret(value.Dynamic), func(a []any) any {
		var step any = int64(1)
		if len(a) > 2 {
			step = a[2]
		}
		start, stop := a[0], a[1]
		if start == nil || stop == nil || step == nil {
			return nil
		}
		out := []any{}
		for v := start; ; {
			c := value.Compare(v, stop)
			positive := value.Compare(step, arith("-", step, step)) > 0
			if (positive && c > 0) || (!positive && c < 0) {
				break
			}
			out = append(out, v)
			if len(out) > MaxArrayBuild {
				return nil
			}
			next := arith("+", v, step)
			if next == nil || value.Compare(next, v) == 0 {
				break
			}
			v = next
		}
		return out
	})
	register("repeat", 2, 2, ret(value.Dynamic), func(a []any) any {
		n, ok := toLong(a[1])
		if !ok || n < 0 || n > MaxArrayBuild {
			return nil
		}
		out := make([]any, n)
		for k := range out {
			out[k] = a[0]
		}
		return out
	})
	register("treepath", 1, 1, ret(value.Dynamic), func(a []any) any {
		var out []any
		var walk func(v any, path string, depth int)
		walk = func(v any, path string, depth int) {
			if depth > 64 || len(out) > MaxArrayBuild {
				return
			}
			switch x := v.(type) {
			case value.Bag:
				for _, k := range x.Keys() {
					p := path + "['" + k + "']"
					out = append(out, p)
					walk(x[k], p, depth+1)
				}
			case []any:
				p := path + "[0]"
				out = append(out, p)
				for _, item := range x {
					walk(item, p, depth+1)
				}
			}
		}
		walk(a[0], "$", 0)
		if out == nil {
			return []any{}
		}
		seen := map[string]bool{}
		unique := []any{}
		for _, p := range out {
			if s := p.(string); !seen[s] {
				seen[s] = true
				unique = append(unique, s)
			}
		}
		return unique
	})
	register("extract_json extractjson", 2, 3, func(args []*cexpr) value.Type {
		if len(args) == 3 {
			if t, ok := args[2].eval(0).(string); ok {
				if typ, ok := value.ParseType(t); ok {
					return outputType(typ)
				}
			}
		}
		return value.String
	}, func(a []any) any {
		doc := parseJSONValue(a[1])
		v, found := jsonPath(doc, str(a[0]))
		if !found {
			return nil
		}
		if len(a) == 3 {
			if t, ok := a[2].(string); ok {
				if typ, ok := value.ParseType(t); ok {
					return value.Convert(v, outputType(typ))
				}
			}
		}
		return value.ToString(v)
	})
}

var jsonPathStep = regexp.MustCompile(`\.([^.\[]+)|\['([^']*)'\]|\["([^"]*)"\]`)

// withoutKey copies bag without the property at path.
func withoutKey(bag value.Bag, path []string) value.Bag {
	inner, ok := bag[path[0]]
	if !ok || len(path) > 1 && !isBag(inner) {
		return bag
	}
	out := make(value.Bag, len(bag))
	for k, v := range bag {
		out[k] = v
	}
	if len(path) == 1 {
		delete(out, path[0])
	} else {
		out[path[0]] = withoutKey(inner.(value.Bag), path[1:])
	}
	return out
}

func isBag(v any) bool {
	_, ok := v.(value.Bag)
	return ok
}

// jsonPath follows $, .name, ['name'] and [index] steps.
func jsonPath(doc any, path string) (any, bool) {
	path = strings.TrimSpace(path)
	if !strings.HasPrefix(path, "$") {
		return nil, false
	}
	current := doc
	rest := path[1:]
	for rest != "" {
		switch {
		case rest[0] == '.':
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			bag, ok := current.(value.Bag)
			if !ok {
				return nil, false
			}
			if current, ok = bag[rest[:end]]; !ok {
				return nil, false
			}
			rest = rest[end:]
		case rest[0] == '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, false
			}
			inner := strings.TrimSpace(rest[1:end])
			rest = rest[end+1:]
			if len(inner) >= 2 && (inner[0] == '\'' || inner[0] == '"') {
				bag, ok := current.(value.Bag)
				if !ok {
					return nil, false
				}
				if current, ok = bag[inner[1:len(inner)-1]]; !ok {
					return nil, false
				}
				continue
			}
			index, err := strconv.Atoi(inner)
			list, ok := current.([]any)
			if err != nil || !ok {
				return nil, false
			}
			if index < 0 {
				index += len(list)
			}
			if index < 0 || index >= len(list) {
				return nil, false
			}
			current = list[index]
		default:
			return nil, false
		}
	}
	return current, true
}

// tupleNames gives the columns of a call that returns several values, one
// array_sort_asc or array_sort_desc result per sorted array, or nil.
func tupleNames(node syntax.Expression) []string {
	call, ok := node.(*syntax.CallExpression)
	if !ok {
		return nil
	}
	if name, _ := callName(call); !strings.EqualFold(name, "array_sort_asc") && !strings.EqualFold(name, "array_sort_desc") {
		return nil
	}
	args := call.Args
	if lit, ok := args[len(args)-1].(*syntax.LiteralExpression); ok && lit.Kind != syntax.StringToken && lit.Kind != syntax.NumberToken {
		args = args[:len(args)-1]
	}
	if len(args) < 2 {
		return nil
	}
	names := make([]string, len(args))
	for k, arg := range args {
		names[k] = "array" + strconv.Itoa(k+1) + "_sorted"
		if n, ok := arg.(*syntax.NameExpression); ok {
			names[k] = unquoteName(n.Name) + "_sorted"
		}
	}
	return names
}

// tupleItem reads value k of a call that returns several values.
func tupleItem(c *cexpr, k int) *cexpr {
	return dynamicExpr(value.Dynamic, func(i int) any { return indexValue(c.eval(i), int64(k)) })
}
