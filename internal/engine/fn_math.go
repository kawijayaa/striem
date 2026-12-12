package engine

import (
	"cmp"
	"math"
	"math/bits"
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"

	"github.com/kawijayaa/striem/internal/value"
)

func realFn(f func(float64) float64) func([]any) any {
	return typed1(toReal, func(x float64) any { return f(x) })
}

func realFn2(f func(x, y float64) float64) func([]any) any {
	return typed2(toReal, toReal, func(x, y float64) any { return f(x, y) })
}

// realTest reports whether a number passes test; other values fail it.
func realTest(test func(float64) bool) func([]any) any {
	return func(a []any) any {
		x, ok := toReal(a[0])
		return ok && test(x)
	}
}

// binValue rounds v down to a multiple of size.
func binValue(v, size any) any {
	switch x := v.(type) {
	case int64:
		switch s := size.(type) {
		case int64:
			if s <= 0 {
				return nil
			}
			return floorDiv(x, s) * s
		case float64:
			if s <= 0 {
				return nil
			}
			return math.Floor(float64(x)/s) * s
		}
	case float64:
		s, ok := toReal(size)
		if !ok || s <= 0 {
			return nil
		}
		return math.Floor(x/s) * s
	case value.DatetimeValue:
		// Bins are aligned to the Unix epoch, so 7d bins start on
		// Thursdays, as in Kusto.
		return binTicks(x, size)
	case value.TimespanValue:
		return binTicks(x, size)
	}
	return nil
}

func binTicks[T value.DatetimeValue | value.TimespanValue](x T, size any) any {
	s, ok := size.(value.TimespanValue)
	if !ok || s <= 0 {
		return nil
	}
	return T(floorDiv(int64(x), int64(s)) * int64(s))
}

func init() {
	conversions := map[string]value.Type{
		"tolong": value.Long, "toint": value.Int, "toreal todouble todecimal": value.Real,
		"tobool toboolean": value.Bool, "todatetime": value.Datetime, "totimespan totime": value.Timespan,
	}
	for names, t := range conversions {
		register(names, 1, 1, ret(t), func(a []any) any { return value.Convert(a[0], t) })
	}
	register("toguid", 1, 1, ret(value.String), func(a []any) any {
		s := str(a[0])
		if !isGUID(s) {
			return nil
		}
		return s
	})
	register("around", 3, 3, ret(value.Bool), func(a []any) any {
		lo, hi := arith("-", a[1], a[2]), arith("+", a[1], a[2])
		if a[0] == nil || lo == nil || hi == nil {
			return nil
		}
		return value.Compare(a[0], lo) >= 0 && value.Compare(a[0], hi) <= 0
	})
	register("bin floor", 2, 2, retArg(0), func(a []any) any { return binValue(a[0], a[1]) })
	register("bin_at", 3, 3, retArg(0), func(a []any) any {
		v, size, at := a[0], a[1], a[2]
		if v == nil || size == nil || at == nil {
			return nil
		}
		binned := binValue(arith("-", v, at), size)
		if binned == nil {
			return nil
		}
		return arith("+", at, binned)
	})
	register("abs", 1, 1, retArg(0), func(a []any) any {
		switch x := a[0].(type) {
		case int64:
			if x < 0 {
				return -x
			}
			return x
		case float64:
			return math.Abs(x)
		case value.TimespanValue:
			if x < 0 {
				return -x
			}
			return x
		}
		return nil
	})
	register("ceiling", 1, 1, retArg(0), func(a []any) any {
		switch x := a[0].(type) {
		case int64:
			return x
		case float64:
			return math.Ceil(x)
		}
		return nil
	})
	register("round", 1, 2, retArg(0), func(a []any) any {
		digits := int64(0)
		if len(a) > 1 {
			digits, _ = toLong(a[1])
		}
		switch x := a[0].(type) {
		case int64:
			if digits >= 0 {
				return x
			}
			if digits < -18 {
				return int64(0)
			}
			p := math.Pow(10, float64(-digits))
			return int64(math.Round(float64(x)/p) * p)
		case float64:
			// Past the range of float64 there is nothing left to round,
			// and scaling by 10^digits would overflow to NaN.
			if digits > 308 || math.IsInf(x, 0) || math.IsNaN(x) {
				return x
			}
			if digits < -308 {
				return 0.0
			}
			p := math.Pow(10, float64(digits))
			if math.IsInf(x*p, 0) {
				return x
			}
			return math.Round(x*p) / p
		}
		return nil
	})
	register("sqrt", 1, 1, ret(value.Real), realFn(math.Sqrt))
	register("exp", 1, 1, ret(value.Real), realFn(math.Exp))
	register("exp2", 1, 1, ret(value.Real), realFn(math.Exp2))
	register("exp10", 1, 1, ret(value.Real), realFn(func(x float64) float64 { return math.Pow(10, x) }))
	register("log", 1, 1, ret(value.Real), realFn(math.Log))
	register("log2", 1, 1, ret(value.Real), realFn(math.Log2))
	register("log10", 1, 1, ret(value.Real), realFn(math.Log10))
	register("sin", 1, 1, ret(value.Real), realFn(math.Sin))
	register("cos", 1, 1, ret(value.Real), realFn(math.Cos))
	register("tan", 1, 1, ret(value.Real), realFn(math.Tan))
	register("asin", 1, 1, ret(value.Real), realFn(math.Asin))
	register("acos", 1, 1, ret(value.Real), realFn(math.Acos))
	register("atan", 1, 1, ret(value.Real), realFn(math.Atan))
	register("cot", 1, 1, ret(value.Real), realFn(func(x float64) float64 { return 1 / math.Tan(x) }))
	register("degrees", 1, 1, ret(value.Real), realFn(func(x float64) float64 { return x * 180 / math.Pi }))
	register("radians", 1, 1, ret(value.Real), realFn(func(x float64) float64 { return x * math.Pi / 180 }))
	register("gamma", 1, 1, ret(value.Real), realFn(math.Gamma))
	register("loggamma", 1, 1, ret(value.Real), realFn(func(x float64) float64 { v, _ := math.Lgamma(x); return v }))
	register("atan2", 2, 2, ret(value.Real), realFn2(math.Atan2))
	register("pow", 2, 2, ret(value.Real), realFn2(math.Pow))
	register("pi", 0, 0, ret(value.Real), func([]any) any { return math.Pi })
	register("sign", 1, 1, retArg(0), func(a []any) any {
		switch x := a[0].(type) {
		case int64:
			return int64(cmp.Compare(x, 0))
		case float64:
			if math.IsNaN(x) {
				return 0.0
			}
			return float64(cmp.Compare(x, 0))
		}
		return nil
	})
	register("isnan", 1, 1, ret(value.Bool), realTest(math.IsNaN))
	register("isinf", 1, 1, ret(value.Bool), realTest(func(x float64) bool { return math.IsInf(x, 0) }))
	register("isfinite", 1, 1, ret(value.Bool), realTest(func(x float64) bool {
		return !math.IsInf(x, 0) && !math.IsNaN(x)
	}))
	extreme := func(max bool) func([]any) any {
		return func(a []any) any {
			var best any
			for _, v := range a {
				if v != nil && (best == nil || better(value.Compare(v, best), max)) {
					best = v
				}
			}
			return best
		}
	}
	unifyAll := func(args []*cexpr) value.Type { return unify(args...) }
	register("max_of", 1, 64, unifyAll, extreme(true))
	register("min_of", 1, 64, unifyAll, extreme(false))
	shift := func(f func(a, b int64) int64) func([]any) any {
		return typed2(toLong, toLong, func(a, b int64) any {
			if b < 0 || b > 63 {
				return nil
			}
			return f(a, b)
		})
	}
	register("binary_and", 2, 2, ret(value.Long), typed2(toLong, toLong, func(a, b int64) any { return a & b }))
	register("binary_or", 2, 2, ret(value.Long), typed2(toLong, toLong, func(a, b int64) any { return a | b }))
	register("binary_xor", 2, 2, ret(value.Long), typed2(toLong, toLong, func(a, b int64) any { return a ^ b }))
	register("binary_shift_left", 2, 2, ret(value.Long), shift(func(a, b int64) int64 { return a << b }))
	register("binary_shift_right", 2, 2, ret(value.Long), shift(func(a, b int64) int64 { return a >> b }))
	register("binary_not", 1, 1, ret(value.Long), typed1(toLong, func(x int64) any { return ^x }))
	register("bitset_count_ones", 1, 1, ret(value.Long), typed1(toLong, func(x int64) any {
		return int64(bits.OnesCount64(uint64(x)))
	}))
	registerPrepared("tohex", 1, 2, ret(value.String), func(_ *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		// An int is 32 bits wide, so -256 is ffffff00.
		is32 := args[0].typ == value.Int
		return typedRest(toLong, func(x int64, a []any) any {
			u := uint64(x)
			if is32 {
				u = uint64(uint32(x))
			}
			s := strconv.FormatUint(u, 16)
			if len(a) > 1 {
				width, _ := toLong(a[1])
				if n := int(min(width, 16)) - len(s); n > 0 {
					s = strings.Repeat("0", n) + s
				}
			}
			return s
		}), nil
	})
}

func isGUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
