package value

import (
	"math"
	"strconv"
	"strings"
)

// ToLong converts v as tolong() does; ok is false for null results.
func ToLong(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x >= 9.223372036854775807e18 || x < -9.223372036854775808e18 {
			return 0, false
		}
		return int64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(x)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true
		}
		if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
			if n, err := strconv.ParseUint(s[2:], 16, 64); err == nil {
				return int64(n), true
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return ToLong(f)
		}
		return 0, false
	case DatetimeValue:
		return int64(x) + unixTicks, true
	case TimespanValue:
		return int64(x), true
	}
	return 0, false
}

// ToReal converts v as toreal() does.
func ToReal(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(x)
		switch strings.ToLower(s) {
		case "nan":
			return math.NaN(), true
		case "inf", "+inf", "infinity", "+infinity":
			return math.Inf(1), true
		case "-inf", "-infinity":
			return math.Inf(-1), true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			if n, ok := ToLong(s); ok {
				return float64(n), true
			}
			return 0, false
		}
		return f, true
	case DatetimeValue:
		return float64(int64(x) + unixTicks), true
	case TimespanValue:
		return float64(x), true
	}
	return 0, false
}

// ToBool converts v as tobool() does.
func ToBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case int64:
		return x != 0, true
	case float64:
		return x != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	}
	return false, false
}

// ToDatetime converts v as todatetime() does.
func ToDatetime(v any) (DatetimeValue, bool) {
	switch x := v.(type) {
	case DatetimeValue:
		return x, true
	case string:
		return ParseDatetime(x)
	case int64:
		return DatetimeValue(x - unixTicks), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return DatetimeValue(int64(x) - unixTicks), true
	}
	return 0, false
}

// ToTimespan converts v as totimespan() does.
func ToTimespan(v any) (TimespanValue, bool) {
	switch x := v.(type) {
	case TimespanValue:
		return x, true
	case string:
		return ParseTimespan(x)
	case int64:
		return TimespanValue(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return TimespanValue(int64(x)), true
	}
	return 0, false
}

// Convert converts v to type t, returning nil when it cannot.
func Convert(v any, t Type) any {
	if v == nil {
		return nil
	}
	switch t {
	case Bool:
		if b, ok := ToBool(v); ok {
			return b
		}
	case Int:
		if n, ok := ToLong(v); ok {
			return int64(int32(n))
		}
	case Long:
		if n, ok := ToLong(v); ok {
			return n
		}
	case Real, Decimal:
		if f, ok := ToReal(v); ok {
			return f
		}
	case String, Guid:
		return ToString(v)
	case Datetime:
		if d, ok := ToDatetime(v); ok {
			return d
		}
	case Timespan:
		if d, ok := ToTimespan(v); ok {
			return d
		}
	case Dynamic:
		return v
	}
	return nil
}

// FromDynamic reads a dynamic value as a scalar of type t, as the implicit
// conversions in comparisons and arithmetic do.
func FromDynamic(v any, t Type) any {
	switch t {
	case String, Guid:
		switch x := v.(type) {
		case nil:
			return nil
		case string:
			return x
		}
		return ToString(v)
	case Dynamic:
		return v
	}
	return Convert(v, t)
}

// rank orders values of different kinds when sorting dynamic values.
func rank(v any) int {
	switch v.(type) {
	case nil:
		return 0
	case bool:
		return 1
	case int64, float64:
		return 2
	case DatetimeValue:
		return 3
	case TimespanValue:
		return 4
	case string:
		return 5
	case []any:
		return 6
	case Bag:
		return 7
	}
	return 8
}

// Compare orders two values; nulls sort first. Numbers compare across
// int64 and float64.
func Compare(a, b any) int {
	switch x := a.(type) {
	case int64:
		switch y := b.(type) {
		case int64:
			return cmp3(x, y)
		case float64:
			return cmpFloat(float64(x), y)
		}
	case float64:
		switch y := b.(type) {
		case float64:
			return cmpFloat(x, y)
		case int64:
			return cmpFloat(x, float64(y))
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y)
		}
	case DatetimeValue:
		if y, ok := b.(DatetimeValue); ok {
			return cmp3(x, y)
		}
	case TimespanValue:
		if y, ok := b.(TimespanValue); ok {
			return cmp3(x, y)
		}
	case bool:
		if y, ok := b.(bool); ok {
			return cmp3(b2i(x), b2i(y))
		}
	}
	ra, rb := rank(a), rank(b)
	if ra != rb {
		return cmp3(ra, rb)
	}
	if ra >= 6 {
		return strings.Compare(JSON(a), JSON(b))
	}
	return 0
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cmp3[T int | int64 | DatetimeValue | TimespanValue](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	case a == b:
		return 0
	}
	// NaN sorts before every number.
	an, bn := math.IsNaN(a), math.IsNaN(b)
	switch {
	case an && bn:
		return 0
	case an:
		return -1
	}
	return 1
}

// Equal reports whether two non-null values are equal, comparing numbers
// across int64 and float64.
func Equal(a, b any) bool {
	switch x := a.(type) {
	case int64:
		switch y := b.(type) {
		case int64:
			return x == y
		case float64:
			return float64(x) == y
		}
		return false
	case float64:
		switch y := b.(type) {
		case float64:
			return x == y
		case int64:
			return x == float64(y)
		}
		return false
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case DatetimeValue:
		y, ok := b.(DatetimeValue)
		return ok && x == y
	case TimespanValue:
		y, ok := b.(TimespanValue)
		return ok && x == y
	case Bag, []any:
		switch b.(type) {
		case Bag, []any:
			return JSON(a) == JSON(b)
		}
	}
	return false
}

// HashKey returns a string that is equal for values Equal treats as equal
// (and for nulls), for grouping. Reals that are whole numbers share their
// integer's key.
func HashKey(b []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(b, 0)
	case bool:
		if x {
			return append(b, 1, 1)
		}
		return append(b, 1, 0)
	case int64:
		b = append(b, 2)
		return strconv.AppendInt(b, x, 10)
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<62 {
			b = append(b, 2)
			return strconv.AppendInt(b, int64(x), 10)
		}
		b = append(b, 3)
		return strconv.AppendFloat(b, x, 'g', -1, 64)
	case string:
		b = append(b, 4)
		b = strconv.AppendInt(b, int64(len(x)), 10)
		b = append(b, ':')
		return append(b, x...)
	case DatetimeValue:
		b = append(b, 5)
		return strconv.AppendInt(b, int64(x), 10)
	case TimespanValue:
		b = append(b, 6)
		return strconv.AppendInt(b, int64(x), 10)
	}
	b = append(b, 7)
	j := JSON(v)
	b = strconv.AppendInt(b, int64(len(j)), 10)
	b = append(b, ':')
	return append(b, j...)
}
