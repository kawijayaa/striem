package engine

import (
	"maps"
	"math"
	"regexp"
	"slices"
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

// arrays reads values that must all be arrays.
func arrays(values []any) ([][]any, bool) {
	out := make([][]any, len(values))
	for k, v := range values {
		x, ok := array(v)
		if !ok {
			return nil, false
		}
		out[k] = x
	}
	return out, true
}

func bagOf(v any) (value.Bag, bool) {
	b, ok := v.(value.Bag)
	return b, ok
}

// hashKeys gives the set of an array's values, by their hash keys.
func hashKeys(x []any) map[string]bool {
	keys := make(map[string]bool, len(x))
	for _, v := range x {
		keys[string(value.HashKey(nil, v))] = true
	}
	return keys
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
	registerPrepared("gettype", 1, 1, ret(value.String), func(call *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		// Guids are held as strings; a guid-producing call names its type.
		if inner, ok := call.Args[0].(*syntax.CallExpression); ok {
			if name, _ := callName(inner); slices.Contains([]string{"guid", "toguid", "new_guid"}, strings.ToLower(name)) {
				return func(a []any) any {
					if a[0] == nil {
						return "null"
					}
					return "guid"
				}, nil
			}
		}
		// Integers inside dynamic values report int when they fit 32 bits.
		// Typed ints and guids are held as longs and strings, so those
		// report their static type.
		static := args[0].typ
		dynamic := static == value.Dynamic
		return func(a []any) any {
			if a[0] != nil && (static == value.Int || static == value.Guid) {
				return static.String()
			}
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
	register("array_length arraylength", 1, 1, ret(value.Long), typed1(array, func(x []any) any { return int64(len(x)) }))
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
	register("array_slice", 3, 3, ret(value.Dynamic), typedRest(array, func(x []any, a []any) any {
		start, ok1 := toLong(a[1])
		end, ok2 := toLong(a[2])
		if !ok1 || !ok2 {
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
	}))
	register("array_index_of", 2, 5, ret(value.Long), typedRest(array, func(x []any, a []any) any {
		return nthIndex(a[2:], len(x), true, func(from, to int) (int, int) {
			for k := from; k < to; k++ {
				if x[k] != nil && a[1] != nil && value.Equal(x[k], a[1]) {
					return k, k + 1
				}
			}
			return -1, 0
		})
	}))
	register("array_reverse", 1, 1, ret(value.Dynamic), typed1(array, func(x []any) any {
		out := make([]any, len(x))
		for k, v := range x {
			out[len(x)-1-k] = v
		}
		return out
	}))
	// The sorts reorder further arrays like the first; nulls_last is an
	// optional last Boolean.
	sorter := func(desc bool) func([]any) any {
		return func(a []any) any {
			nullsLast := true
			if b, ok := a[len(a)-1].(bool); ok && len(a) > 1 {
				nullsLast, a = b, a[:len(a)-1]
			}
			lists, ok := arrays(a)
			if !ok {
				return nil
			}
			x := lists[0]
			order := make([]int, len(x))
			for k := range order {
				order[k] = k
			}
			sort.SliceStable(order, func(i, j int) bool {
				p, q := x[order[i]], x[order[j]]
				if p == nil || q == nil {
					return p != q && (p == nil) != nullsLast
				}
				return better(value.Compare(p, q), desc)
			})
			out := make([]any, len(lists))
			for k, y := range lists {
				if len(y) != len(x) {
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
	register("array_sum", 1, 1, ret(value.Real), typed1(array, func(x []any) any {
		sum := 0.0
		for _, v := range x {
			f, ok := toReal(v)
			if !ok {
				return nil
			}
			sum += f
		}
		return sum
	}))
	register("array_iff array_iif", 3, 3, ret(value.Dynamic), typedRest(array, func(conditions []any, a []any) any {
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
		// Numbers are true when not 0; other non-boolean conditions,
		// and nulls, give null.
		for k, c := range conditions {
			switch b := c.(type) {
			case bool:
				if b {
					out[k] = pick(a[1], k)
				} else {
					out[k] = pick(a[2], k)
				}
			case int64, float64:
				if f, _ := toReal(b); f != 0 {
					out[k] = pick(a[1], k)
				} else {
					out[k] = pick(a[2], k)
				}
			}
		}
		return out
	}))
	register("array_rotate_left", 2, 2, ret(value.Dynamic), typed2(array, toLong, rotate))
	register("array_rotate_right", 2, 2, ret(value.Dynamic), typed2(array, toLong, func(x []any, n int64) any {
		return rotate(x, -n)
	}))
	// shift moves the elements back by sign times n, filling the vacated
	// places with the optional third argument.
	shift := func(sign int64) func([]any) any {
		return typedRest(array, func(x []any, a []any) any {
			n, ok := toLong(a[1])
			if !ok {
				return nil
			}
			var fill any
			if len(a) > 2 {
				fill = a[2]
			}
			out := make([]any, len(x))
			for k := range out {
				out[k] = fill
				if j := int64(k) + sign*n; j >= 0 && j < int64(len(x)) {
					out[k] = x[j]
				}
			}
			return out
		})
	}
	register("array_shift_left", 2, 3, ret(value.Dynamic), shift(1))
	register("array_shift_right", 2, 3, ret(value.Dynamic), shift(-1))
	register("array_split", 2, 2, ret(value.Dynamic), typedRest(array, func(x []any, a []any) any {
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
	}))
	register("bag_keys", 1, 1, ret(value.Dynamic), typed1(bagOf, func(bag value.Bag) any {
		out := []any{}
		for _, k := range bag.Keys() {
			out = append(out, k)
		}
		return out
	}))
	register("bag_has_key", 2, 2, ret(value.Bool), typedRest(bagOf, func(bag value.Bag, a []any) any {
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
	}))
	register("bag_merge", 1, 64, ret(value.Dynamic), func(a []any) any {
		out := value.Bag{}
		for _, v := range a {
			bag, _ := bagOf(v)
			for k, item := range bag {
				if _, exists := out[k]; !exists {
					out[k] = item
				}
			}
		}
		return out
	})
	register("bag_remove_keys", 2, 2, ret(value.Dynamic), typed2(bagOf, array, func(bag value.Bag, keys []any) any {
		for _, k := range keys {
			if path := keyPath(str(k)); len(path) > 0 {
				bag = withoutKey(bag, path)
			}
		}
		return bag
	}))
	register("bag_set_key", 3, 3, ret(value.Dynamic), typedRest(bagOf, func(bag value.Bag, a []any) any {
		// The key is a root key or a JSON path such as $.a.b.
		path := keyPath(str(a[1]))
		if len(path) == 0 {
			return bag
		}
		return withKey(bag, path, a[2])
	}))
	register("bag_zip", 2, 2, ret(value.Dynamic), typed2(array, array, func(keys, values []any) any {
		out := value.Bag{}
		for k, key := range keys {
			if s, ok := key.(string); ok {
				out[s] = nil
				if k < len(values) {
					out[s] = values[k]
				}
			}
		}
		return out
	}))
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
	register("set_has_element", 2, 2, ret(value.Bool), typedRest(array, func(x []any, a []any) any {
		for _, v := range x {
			if v != nil && a[1] != nil && value.Equal(v, a[1]) {
				return true
			}
		}
		return false
	}))
	// set_union keeps the distinct values of every array; set_intersect
	// and set_difference those of the first that are in all or none of the
	// others.
	setOp := func(op string) func([]any) any {
		return func(a []any) any {
			sets, ok := arrays(a)
			if !ok {
				return nil
			}
			candidates, others := sets[:1], make([]map[string]bool, len(sets)-1)
			if op == "union" {
				candidates, others = sets, nil
			}
			for k := range others {
				others[k] = hashKeys(sets[k+1])
			}
			out, seen := []any{}, map[string]bool{}
			for _, s := range candidates {
				for _, v := range s {
					k := string(value.HashKey(nil, v))
					in := 0
					for _, o := range others {
						if o[k] {
							in++
						}
					}
					keep := in == len(others)
					if op == "difference" {
						keep = in == 0
					}
					if keep && !seen[k] {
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
	register("set_equals", 2, 2, ret(value.Bool), typed2(array, array, func(x, y []any) any {
		return maps.Equal(hashKeys(x), hashKeys(y))
	}))
	register("jaccard_index", 2, 2, ret(value.Real), typed2(array, array, func(x, y []any) any {
		sx, sy := hashKeys(x), hashKeys(y)
		inter := 0
		for k := range sy {
			if sx[k] {
				inter++
			}
		}
		union := len(sx) + len(sy) - inter
		if union == 0 {
			return nil
		}
		return float64(inter) / float64(union)
	}))
	register("zip", 2, 64, ret(value.Dynamic), func(a []any) any {
		lists, ok := arrays(a)
		if !ok {
			return nil
		}
		longest := 0
		for _, x := range lists {
			longest = max(longest, len(x))
		}
		out := make([]any, longest)
		for k := range out {
			row := make([]any, len(lists))
			for j, x := range lists {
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
			// A step that overflows wraps backwards; stop there.
			next := arith("+", v, step)
			if next == nil || (positive && value.Compare(next, v) <= 0) || (!positive && value.Compare(next, v) >= 0) {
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
			if t, ok := typeName(args[2].eval(0)); ok {
				return t
			}
		}
		return value.String
	}, func(a []any) any {
		v, found := jsonPath(parseJSONValue(a[1]), str(a[0]))
		if !found {
			return nil
		}
		if len(a) == 3 {
			if t, ok := typeName(a[2]); ok {
				return value.Convert(v, t)
			}
		}
		return value.ToString(v)
	})
}

// typeName reads a type argument, such as typeof(long), as the type of
// the values it makes.
func typeName(v any) (value.Type, bool) {
	s, ok := v.(string)
	if !ok {
		return value.Dynamic, false
	}
	t, ok := value.ParseType(s)
	return outputType(t), ok
}

// rotate rotates x left by n.
func rotate(x []any, n int64) any {
	if len(x) == 0 {
		return []any{}
	}
	shift := int(((n % int64(len(x))) + int64(len(x))) % int64(len(x)))
	return append(append([]any{}, x[shift:]...), x[:shift]...)
}

var jsonPathStep = regexp.MustCompile(`\.([^.\[]+)|\['([^']*)'\]|\["([^"]*)"\]`)

// withoutKey copies bag without the property at path.
// keyPath reads a root key name, or the steps of a $ JSON path.
func keyPath(key string) []string {
	if !strings.HasPrefix(key, "$") {
		return []string{key}
	}
	var path []string
	for _, m := range jsonPathStep.FindAllStringSubmatch(key[1:], -1) {
		path = append(path, m[1]+m[2]+m[3])
	}
	return path
}

// withKey sets the value at path, making bags along it as needed.
func withKey(bag value.Bag, path []string, v any) value.Bag {
	out := maps.Clone(bag)
	if out == nil {
		out = value.Bag{}
	}
	if len(path) == 1 {
		out[path[0]] = v
		return out
	}
	inner, _ := out[path[0]].(value.Bag)
	out[path[0]] = withKey(inner, path[1:], v)
	return out
}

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
