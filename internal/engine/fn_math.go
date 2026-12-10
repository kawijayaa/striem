package engine

import (
	"math"
	"math/bits"

	"github.com/kawijayaa/striem/internal/value"
)

func realFn(f func(float64) float64) func([]any) any {
	return func(a []any) any {
		x, ok := toReal(a[0])
		if !ok {
			return nil
		}
		return f(x)
	}
}

func longFn2(f func(a, b int64) any) func([]any) any {
	return func(a []any) any {
		x, ok1 := toLong(a[0])
		y, ok2 := toLong(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		return f(x, y)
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
			q := x / s
			if x%s != 0 && x < 0 {
				q--
			}
			return q * s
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
		s, ok := size.(value.TimespanValue)
		if !ok || s <= 0 {
			return nil
		}
		// Bins are aligned to the Unix epoch, so 7d bins start on
		// Thursdays, as in Kusto.
		ticks := int64(x)
		q := ticks / int64(s)
		if ticks%int64(s) != 0 && ticks < 0 {
			q--
		}
		return value.DatetimeValue(q * int64(s))
	case value.TimespanValue:
		s, ok := size.(value.TimespanValue)
		if !ok || s <= 0 {
			return nil
		}
		q := int64(x) / int64(s)
		if int64(x)%int64(s) != 0 && x < 0 {
			q--
		}
		return value.TimespanValue(q * int64(s))
	}
	return nil
}

func init() {
	register("tolong", 1, 1, ret(value.Long), func(a []any) any { return value.Convert(a[0], value.Long) })
	register("toint", 1, 1, ret(value.Int), func(a []any) any { return value.Convert(a[0], value.Int) })
	register("toreal todouble todecimal", 1, 1, ret(value.Real), func(a []any) any { return value.Convert(a[0], value.Real) })
	register("tobool toboolean", 1, 1, ret(value.Bool), func(a []any) any { return value.Convert(a[0], value.Bool) })
	register("todatetime", 1, 1, ret(value.Datetime), func(a []any) any { return value.Convert(a[0], value.Datetime) })
	register("totimespan totime", 1, 1, ret(value.Timespan), func(a []any) any { return value.Convert(a[0], value.Timespan) })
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
		shift := arith("-", v, at)
		var binned any
		switch s := shift.(type) {
		case value.TimespanValue:
			binned = binValue(s, size)
		default:
			binned = binValue(s, size)
		}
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
			p := math.Pow(10, float64(-digits))
			return int64(math.Round(float64(x)/p) * p)
		case float64:
			p := math.Pow(10, float64(digits))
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
	register("atan2", 2, 2, ret(value.Real), func(a []any) any {
		y, ok1 := toReal(a[0])
		x, ok2 := toReal(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		return math.Atan2(y, x)
	})
	register("pow", 2, 2, ret(value.Real), func(a []any) any {
		x, ok1 := toReal(a[0])
		y, ok2 := toReal(a[1])
		if !ok1 || !ok2 {
			return nil
		}
		return math.Pow(x, y)
	})
	register("pi", 0, 0, ret(value.Real), func([]any) any { return math.Pi })
	register("sign", 1, 1, retArg(0), func(a []any) any {
		switch x := a[0].(type) {
		case int64:
			switch {
			case x > 0:
				return int64(1)
			case x < 0:
				return int64(-1)
			}
			return int64(0)
		case float64:
			switch {
			case x > 0:
				return 1.0
			case x < 0:
				return -1.0
			}
			return 0.0
		}
		return nil
	})
	register("isnan", 1, 1, ret(value.Bool), func(a []any) any { x, ok := toReal(a[0]); return ok && math.IsNaN(x) })
	register("isinf", 1, 1, ret(value.Bool), func(a []any) any { x, ok := toReal(a[0]); return ok && math.IsInf(x, 0) })
	register("isfinite", 1, 1, ret(value.Bool), func(a []any) any {
		x, ok := toReal(a[0])
		return ok && !math.IsInf(x, 0) && !math.IsNaN(x)
	})
	extreme := func(max bool) func([]any) any {
		return func(a []any) any {
			var best any
			for _, v := range a {
				if v == nil {
					continue
				}
				if best == nil {
					best = v
					continue
				}
				c := value.Compare(v, best)
				if (max && c > 0) || (!max && c < 0) {
					best = v
				}
			}
			return best
		}
	}
	unifyAll := func(args []*cexpr) value.Type { return unify(args...) }
	register("max_of", 1, 64, unifyAll, extreme(true))
	register("min_of", 1, 64, unifyAll, extreme(false))
	register("binary_and", 2, 2, ret(value.Long), longFn2(func(a, b int64) any { return a & b }))
	register("binary_or", 2, 2, ret(value.Long), longFn2(func(a, b int64) any { return a | b }))
	register("binary_xor", 2, 2, ret(value.Long), longFn2(func(a, b int64) any { return a ^ b }))
	register("binary_shift_left", 2, 2, ret(value.Long), longFn2(func(a, b int64) any {
		if b < 0 || b > 63 {
			return nil
		}
		return a << b
	}))
	register("binary_shift_right", 2, 2, ret(value.Long), longFn2(func(a, b int64) any {
		if b < 0 || b > 63 {
			return nil
		}
		return a >> b
	}))
	register("binary_not", 1, 1, ret(value.Long), func(a []any) any {
		x, ok := toLong(a[0])
		if !ok {
			return nil
		}
		return ^x
	})
	register("bitset_count_ones", 1, 1, ret(value.Long), func(a []any) any {
		x, ok := toLong(a[0])
		if !ok {
			return nil
		}
		return int64(bits.OnesCount64(uint64(x)))
	})
	register("tohex", 1, 2, ret(value.String), func(a []any) any {
		x, ok := toLong(a[0])
		if !ok {
			return nil
		}
		s := hexString(x)
		if len(a) > 1 {
			width, _ := toLong(a[1])
			for int64(len(s)) < width && width <= 64 {
				s = "0" + s
			}
		}
		return s
	})
}

func hexString(x int64) string {
	const digits = "0123456789abcdef"
	u := uint64(x)
	if u == 0 {
		return "0"
	}
	var b []byte
	for u > 0 {
		b = append([]byte{digits[u&15]}, b...)
		u >>= 4
	}
	return string(b)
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
