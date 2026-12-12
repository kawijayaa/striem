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

// Numeric reports whether t is int, long, real or decimal.
func (t Type) Numeric() bool { return t == Int || t == Long || t == Real || t == Decimal }

// Integer reports whether t is int or long.
func (t Type) Integer() bool { return t == Int || t == Long }

// typeAliases maps KQL type names and their aliases to types.
var typeAliases = map[string]Type{
	"bool": Bool, "boolean": Bool, "int": Int, "int32": Int, "long": Long, "int64": Long,
	"real": Real, "double": Real, "float": Real, "decimal": Decimal, "string": String,
	"datetime": Datetime, "date": Datetime, "timespan": Timespan, "time": Timespan,
	"dynamic": Dynamic, "guid": Guid, "uniqueid": Guid,
}

// ParseType resolves a KQL type name and its aliases.
func ParseType(name string) (Type, bool) {
	t, ok := typeAliases[strings.ToLower(name)]
	return t, ok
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
	case Bag:
		return "dictionary"
	case []any:
		return "array"
	}
	return StaticType(v).String()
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

// MatchLeaves applies match to each key and scalar inside a dynamic value,
// decoded, then to its JSON text. Text operators find C:\Windows in
// {"p":"C:\\Windows"} this way, and needles spanning the structure still
// match the JSON.
func MatchLeaves(v any, match func(string) bool) bool {
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case Bag:
			for k, e := range x {
				if match(k) || walk(e) {
					return true
				}
			}
			return false
		case []any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
			return false
		case nil:
			return false
		}
		return match(ToString(v))
	}
	switch v.(type) {
	case Bag, []any:
		return walk(v) || match(ToString(v))
	}
	return match(ToString(v))
}
