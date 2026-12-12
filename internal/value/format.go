package value

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FormatReal writes a real as Kusto does: plain decimals for moderate
// exponents, otherwise mantissa E±dd.
func FormatReal(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "Infinity"
	case math.IsInf(v, -1):
		return "-Infinity"
	case v == 0:
		return "0"
	}
	scientific := strconv.FormatFloat(v, 'e', -1, 64)
	mantissa, exponentText, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(exponentText)
	if exponent >= -4 && exponent < 15 {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	sign := "+"
	if exponent < 0 {
		sign, exponent = "-", -exponent
	}
	digits := strconv.Itoa(exponent)
	if len(digits) < 2 {
		digits = "0" + digits
	}
	return mantissa + "E" + sign + digits
}

// unixTicks is the number of ticks between 0001-01-01 and the Unix epoch.
const unixTicks = 621355968000000000

// MinDatetime and MaxDatetime bound KQL datetimes (0001-01-01 to 9999-12-31).
const (
	MinDatetime DatetimeValue = -unixTicks
	MaxDatetime DatetimeValue = 3155378975999999999 - unixTicks
)

// Time converts a datetime to a UTC time.Time.
func (d DatetimeValue) Time() time.Time {
	seconds := int64(d) / TicksPerSecond
	ticks := int64(d) % TicksPerSecond
	if ticks < 0 {
		seconds--
		ticks += TicksPerSecond
	}
	return time.Unix(seconds, ticks*100).UTC()
}

// FromTime converts a time.Time to a datetime, truncated to whole ticks.
func FromTime(t time.Time) DatetimeValue {
	return DatetimeValue(t.Unix()*TicksPerSecond + int64(t.Nanosecond()/100))
}

// FormatDatetime writes yyyy-MM-ddTHH:mm:ss[.fffffff]Z.
func FormatDatetime(d DatetimeValue) string {
	t := d.Time()
	b := make([]byte, 0, 28)
	b = t.AppendFormat(b, "2006-01-02T15:04:05")
	b = appendFraction(b, uint64(t.Nanosecond()/100))
	return string(append(b, 'Z'))
}

// appendFraction writes a nonzero fraction of a second, in ticks, as
// .fffffff.
func appendFraction(b []byte, ticks uint64) []byte {
	if ticks == 0 {
		return b
	}
	digits := strconv.FormatUint(ticks, 10)
	b = append(b, '.')
	b = append(b, "0000000"[len(digits):]...)
	return append(b, digits...)
}

// FormatTimespan writes [-][d.]hh:mm:ss[.fffffff].
func FormatTimespan(t TimespanValue) string {
	ticks := int64(t)
	sign := ""
	magnitude := uint64(ticks)
	if ticks < 0 {
		sign, magnitude = "-", uint64(-ticks)
	}
	b := make([]byte, 0, 24)
	b = append(b, sign...)
	if days := magnitude / TicksPerDay; days > 0 {
		b = strconv.AppendUint(b, days, 10)
		b = append(b, '.')
	}
	two := func(n uint64) {
		b = append(b, byte('0'+n/10), byte('0'+n%10))
	}
	two(magnitude / TicksPerHour % 24)
	b = append(b, ':')
	two(magnitude / TicksPerMinute % 60)
	b = append(b, ':')
	two(magnitude / TicksPerSecond % 60)
	return string(appendFraction(b, magnitude%TicksPerSecond))
}

var timespanUnits = map[string]*big.Rat{
	"d": big.NewRat(TicksPerDay, 1), "day": big.NewRat(TicksPerDay, 1), "days": big.NewRat(TicksPerDay, 1),
	"h": big.NewRat(TicksPerHour, 1), "hr": big.NewRat(TicksPerHour, 1), "hrs": big.NewRat(TicksPerHour, 1), "hour": big.NewRat(TicksPerHour, 1), "hours": big.NewRat(TicksPerHour, 1),
	"m": big.NewRat(TicksPerMinute, 1), "min": big.NewRat(TicksPerMinute, 1), "minute": big.NewRat(TicksPerMinute, 1), "minutes": big.NewRat(TicksPerMinute, 1),
	"s": big.NewRat(TicksPerSecond, 1), "sec": big.NewRat(TicksPerSecond, 1), "second": big.NewRat(TicksPerSecond, 1), "seconds": big.NewRat(TicksPerSecond, 1),
	"ms": big.NewRat(TicksPerMillisecond, 1), "milli": big.NewRat(TicksPerMillisecond, 1), "millis": big.NewRat(TicksPerMillisecond, 1), "millisec": big.NewRat(TicksPerMillisecond, 1), "millisecond": big.NewRat(TicksPerMillisecond, 1), "milliseconds": big.NewRat(TicksPerMillisecond, 1),
	"microsec": big.NewRat(10, 1), "microsecond": big.NewRat(10, 1), "microseconds": big.NewRat(10, 1),
	"nanosec": big.NewRat(1, 100), "nanosecond": big.NewRat(1, 100), "nanoseconds": big.NewRat(1, 100),
	"tick": big.NewRat(1, 1), "ticks": big.NewRat(1, 1),
}

var (
	timespanUnitPattern  = regexp.MustCompile(`^(-?)(\d+(?:\.\d+)?)\s*([A-Za-z]+)$`)
	timespanClockPattern = regexp.MustCompile(`^(-?)(?:(\d+)\.)?(\d{1,2}):(\d{2})(?::(\d{2})(?:\.(\d{1,7}))?)?$`)
	timespanDaysPattern  = regexp.MustCompile(`^(-?)(\d+(?:\.\d+)?)$`)
)

// ParseTimespan parses 1.5h, 10ms, [-][d.]hh:mm[:ss[.f]] or a number of
// days. Fractions round to the nearest tick.
func ParseTimespan(text string) (TimespanValue, bool) {
	text = strings.TrimSpace(text)
	if len(text) > 64 {
		return 0, false
	}
	scaled := func(sign, number string, unit *big.Rat) (TimespanValue, bool) {
		v, ok := new(big.Rat).SetString(number)
		if !ok {
			return 0, false
		}
		v.Mul(v, unit)
		v.Add(v, big.NewRat(1, 2))
		ticks := new(big.Int).Quo(v.Num(), v.Denom())
		if !ticks.IsInt64() {
			return 0, false
		}
		if sign == "-" {
			return TimespanValue(-ticks.Int64()), true
		}
		return TimespanValue(ticks.Int64()), true
	}
	if m := timespanUnitPattern.FindStringSubmatch(text); m != nil {
		unit, ok := timespanUnits[strings.ToLower(m[3])]
		if !ok {
			return 0, false
		}
		return scaled(m[1], m[2], unit)
	}
	if m := timespanClockPattern.FindStringSubmatch(text); m != nil {
		var ticks int64
		for i, part := range []string{m[2], m[3], m[4], m[5]} {
			n, _ := strconv.ParseInt(part, 10, 64)
			if (i == 1 && n > 23) || (i > 1 && n > 59) || (i == 0 && n > 10675199) {
				return 0, false
			}
			ticks += n * []int64{TicksPerDay, TicksPerHour, TicksPerMinute, TicksPerSecond}[i]
		}
		if m[6] != "" {
			n, _ := strconv.ParseInt((m[6] + "0000000")[:7], 10, 64)
			ticks += n
		}
		if m[1] == "-" {
			ticks = -ticks
		}
		return TimespanValue(ticks), true
	}
	if m := timespanDaysPattern.FindStringSubmatch(text); m != nil {
		return scaled(m[1], m[2], big.NewRat(TicksPerDay, 1))
	}
	return 0, false
}

var datetimeLayouts = []string{
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z0700",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04Z07:00",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006-01",
	"2006",
	"2006/01/02 15:04:05.999999999",
	"2006/01/02 15:04",
	"2006/01/02",
	"20060102",
	"20060102 15:04",
	"20060102 15:04:05.999999999",
	time.RFC1123,
	time.RFC1123Z,
	time.RFC850,
	time.RFC822,
	time.RFC822Z,
	time.ANSIC,
	"Mon, 2 Jan 2006 15:04:05 MST",
	"2 Jan 2006 15:04:05 MST",
	"Mon, 2 Jan 2006 15:04:05",
	"01/02/2006 15:04:05.999999999",
	"01/02/2006 15:04:05",
	"01/02/2006",
	"1/2/2006 3:04:05 PM",
	"1/2/2006 15:04:05",
	"1/2/2006",
	"Jan 2 2006 15:04:05",
	"Jan 2, 2006 15:04:05",
	"2 January 2006",
	"2006-1-2",
	"2006-1-2 15:4:5",
	"1-2-2006",
}

// zoneNames are the RFC 822 zone names. time.Parse knows a name's offset
// only when it is the local zone's, and otherwise reads it as UTC.
var zoneNames = map[string]int{
	"UT": 0, "UTC": 0, "GMT": 0, "Z": 0,
	"EST": -5, "EDT": -4, "CST": -6, "CDT": -5, "MST": -7, "MDT": -6, "PST": -8, "PDT": -7,
}

// applyZoneName gives a time parsed with a zone name that name's offset.
// Unknown names are rejected rather than read as UTC.
func applyZoneName(t time.Time) (time.Time, bool) {
	name, offset := t.Zone()
	if offset != 0 || name == "" {
		return t, true
	}
	hours, ok := zoneNames[strings.ToUpper(name)]
	if !ok {
		return t, false
	}
	y, mo, d := t.Date()
	return time.Date(y, mo, d, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.FixedZone(name, hours*3600)), true
}

// ParseDatetime parses the datetime forms todatetime() accepts. Text without
// a zone is UTC.
func ParseDatetime(text string) (DatetimeValue, bool) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 64 {
		return 0, false
	}
	if strings.HasSuffix(text, "z") {
		text = text[:len(text)-1] + "Z"
	}
	for _, layout := range datetimeLayouts {
		if t, err := time.Parse(layout, text); err == nil {
			t, ok := applyZoneName(t)
			if !ok || t.Year() < 1 || t.Year() > 9999 {
				return 0, false
			}
			return FromTime(t), true
		}
	}
	// A trailing Z on a layout without a zone.
	if trimmed, found := strings.CutSuffix(text, "Z"); found {
		for _, layout := range datetimeLayouts[:12] {
			if t, err := time.Parse(layout, trimmed); err == nil {
				return FromTime(t), true
			}
		}
	}
	return 0, false
}

// ToString converts a value to text as tostring() does. Dynamic arrays and
// bags become JSON.
func ToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return FormatReal(x)
	case DatetimeValue:
		return FormatDatetime(x)
	case TimespanValue:
		return FormatTimespan(x)
	case Bag, []any:
		return JSON(x)
	}
	return ""
}
