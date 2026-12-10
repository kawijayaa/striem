// Package value defines Striem's scalar and dynamic values.
//
// A value is a Go value of one of these types: nil (null), bool, int64,
// float64, string, Datetime, Timespan, Bag or []any. Columns carry a Type;
// the same Go value is read according to the column's type, so a long column
// holds int64 and a dynamic column holds any of the types above.
package value

import (
	"strings"
)

// Type is a KQL scalar type.
type Type uint8

const (
	Null Type = iota
	Bool
	Int
	Long
	Real
	String
	Datetime
	Timespan
	Dynamic
	Guid
	Decimal
)

var typeNames = [...]string{"null", "bool", "int", "long", "real", "string", "datetime", "timespan", "dynamic", "guid", "decimal"}

func (t Type) String() string {
	if int(t) < len(typeNames) {
		return typeNames[t]
	}
	return "unknown"
}

// Letter is the one-letter type code shown beside field names.
func (t Type) Letter() string {
	switch t {
	case String, Guid:
		return "s"
	case Int, Long:
		return "l"
	case Real, Decimal:
		return "r"
	case Dynamic:
		return "d"
	case Datetime:
		return "t"
	case Timespan:
		return "p"
	case Bool:
		return "b"
	}
	return "?"
}

// Numeric reports whether t is int, long, real or decimal.
func (t Type) Numeric() bool { return t == Int || t == Long || t == Real || t == Decimal }

// Integer reports whether t is int or long.
func (t Type) Integer() bool { return t == Int || t == Long }

// ParseType resolves a KQL type name and its aliases.
func ParseType(name string) (Type, bool) {
	switch strings.ToLower(name) {
	case "bool", "boolean":
		return Bool, true
	case "int", "int32":
		return Int, true
	case "long", "int64":
		return Long, true
	case "real", "double", "float":
		return Real, true
	case "decimal":
		return Decimal, true
	case "string":
		return String, true
	case "datetime", "date":
		return Datetime, true
	case "timespan", "time":
		return Timespan, true
	case "dynamic":
		return Dynamic, true
	case "guid", "uniqueid":
		return Guid, true
	}
	return Null, false
}

// DatetimeValue is a datetime: 100-nanosecond ticks since the Unix epoch.
type DatetimeValue int64

// TimespanValue is a timespan in 100-nanosecond ticks.
type TimespanValue int64

// Bag is a dynamic property bag. Its keys are written in sorted order.
type Bag map[string]any

// Tick constants.
const (
	TicksPerMicrosecond = 10
	TicksPerMillisecond = 10000
	TicksPerSecond      = 10000000
	TicksPerMinute      = 60 * TicksPerSecond
	TicksPerHour        = 60 * TicksPerMinute
	TicksPerDay         = 24 * TicksPerHour
)

// TypeOf names the dynamic type of a value held in a dynamic column, as
// gettype() reports it.
func TypeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case int64:
		return "long"
	case float64:
		return "real"
	case string:
		return "string"
	case DatetimeValue:
		return "datetime"
	case TimespanValue:
		return "timespan"
	case Bag:
		return "dictionary"
	case []any:
		return "array"
	}
	return "unknown"
}

// StaticType is the column type that holds v as a plain scalar.
func StaticType(v any) Type {
	switch v.(type) {
	case bool:
		return Bool
	case int64:
		return Long
	case float64:
		return Real
	case string:
		return String
	case DatetimeValue:
		return Datetime
	case TimespanValue:
		return Timespan
	case Bag, []any:
		return Dynamic
	}
	return Null
}
