package engine

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/kawijayaa/striem/internal/value"
)

// dt reads a datetime, or a string that parses as one.
func dt(v any) (time.Time, bool) {
	if s, ok := v.(string); ok {
		d, ok := value.ParseDatetime(s)
		return d.Time(), ok
	}
	d, ok := v.(value.DatetimeValue)
	return d.Time(), ok
}

func offsetArg(a []any) int {
	if len(a) < 2 {
		return 0
	}
	n, _ := toLong(a[1])
	if n > 100000 || n < -100000 {
		return 0
	}
	return int(n)
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func startOfWeek(t time.Time) time.Time {
	day := startOfDay(t)
	return day.AddDate(0, 0, -int(day.Weekday()))
}

// datePart is a unit of datetime_part, datetime_add and datetime_diff.
// The units only datetime_part knows have no add and diff.
type datePart struct {
	get func(t time.Time) int
	// nanos is the length of a fixed unit; calendar units use add.
	nanos int64
	add   func(t time.Time, n int64) time.Time
	// diff counts the unit's boundaries between b and a.
	diff func(a, b time.Time) int64
}

func months(t time.Time) int { return t.Year()*12 + int(t.Month()) - 1 }

func isoWeek(t time.Time) int {
	_, w := t.ISOWeek()
	return w
}

var dateParts = map[string]datePart{
	"year": {
		get:  time.Time.Year,
		add:  func(t time.Time, n int64) time.Time { return addMonths(t, n*12) },
		diff: func(a, b time.Time) int64 { return int64(a.Year() - b.Year()) },
	},
	"quarter": {
		get:  func(t time.Time) int { return (int(t.Month())-1)/3 + 1 },
		add:  func(t time.Time, n int64) time.Time { return addMonths(t, n*3) },
		diff: func(a, b time.Time) int64 { return int64(months(a)/3 - months(b)/3) },
	},
	"month": {
		get:  func(t time.Time) int { return int(t.Month()) },
		add:  addMonths,
		diff: func(a, b time.Time) int64 { return int64(months(a) - months(b)) },
	},
	"week": {
		get:   isoWeek,
		nanos: 7 * 24 * int64(time.Hour),
		// Weeks start on Sunday; the Unix epoch is a Thursday.
		diff: func(a, b time.Time) int64 {
			const week, shift = 7 * value.TicksPerDay, 4 * value.TicksPerDay
			return floorDiv(int64(value.FromTime(a))+shift, week) - floorDiv(int64(value.FromTime(b))+shift, week)
		},
	},
	"day":          clockPart(24*time.Hour, time.Time.Day),
	"week_of_year": {get: isoWeek},
	"weekofyear":   {get: isoWeek},
	"dayofyear":    {get: time.Time.YearDay},
	"hour":         clockPart(time.Hour, time.Time.Hour),
	"minute":       clockPart(time.Minute, time.Time.Minute),
	"second":       clockPart(time.Second, time.Time.Second),
	"millisecond":  clockPart(time.Millisecond, func(t time.Time) int { return t.Nanosecond() / 1e6 }),
	"microsecond":  clockPart(time.Microsecond, func(t time.Time) int { return t.Nanosecond() / 1e3 }),
	"nanosecond":   clockPart(time.Nanosecond, time.Time.Nanosecond),
}

// checkedTime converts a time, or returns null outside the datetime range.
func checkedTime(t time.Time) any {
	if t.Year() < 1 || t.Year() > 9999 {
		return nil
	}
	return value.FromTime(t)
}

// clockPart is a unit of fixed length.
func clockPart(unit time.Duration, get func(time.Time) int) datePart {
	return datePart{
		get:   get,
		nanos: int64(unit),
		diff: func(a, b time.Time) int64 {
			ta, tb := int64(value.FromTime(a)), int64(value.FromTime(b))
			if unit >= 100 {
				per := int64(unit) / 100
				return floorDiv(ta, per) - floorDiv(tb, per)
			}
			// Nanoseconds: a tick is 100 of them. Past about 292 years
			// the count does not fit a long.
			d := ta - tb
			if d > math.MaxInt64/100 || d < math.MinInt64/100 {
				return math.MinInt64
			}
			return d * 100
		},
	}
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

var zoneCache = newLRU[string, *time.Location](64)

func zone(name string) (*time.Location, bool) {
	if loc, ok := zoneCache.get(name); ok {
		// Unknown names are cached as nil, so a query repeating one does
		// not read the zone database for every row.
		return loc, loc != nil
	}
	if name == "" || len(name) > 64 || strings.Contains(name, "..") {
		return nil, false
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = nil
	}
	zoneCache.put(name, loc)
	return loc, loc != nil
}

func init() {
	// startof<unit>(t, n) is the start of the unit n units after t's;
	// endof<unit> is the last tick before the next one starts.
	starts := map[string]func(t time.Time, n int) time.Time{
		"day":  func(t time.Time, n int) time.Time { return startOfDay(t).AddDate(0, 0, n) },
		"week": func(t time.Time, n int) time.Time { return startOfWeek(t).AddDate(0, 0, 7*n) },
		"month": func(t time.Time, n int) time.Time {
			return time.Date(t.Year(), t.Month()+time.Month(n), 1, 0, 0, 0, 0, time.UTC)
		},
		"year": func(t time.Time, n int) time.Time { return time.Date(t.Year()+n, 1, 1, 0, 0, 0, 0, time.UTC) },
	}
	for unit, start := range starts {
		register("startof"+unit, 1, 2, ret(value.Datetime), typedRest(dt, func(t time.Time, a []any) any {
			return value.FromTime(start(t, offsetArg(a)))
		}))
		register("endof"+unit, 1, 2, ret(value.Datetime), typedRest(dt, func(t time.Time, a []any) any {
			return value.FromTime(start(t, offsetArg(a)+1)) - 1
		}))
	}
	getters := map[string]string{
		"getyear": "year", "getmonth monthofyear": "month", "dayofmonth": "day", "dayofyear": "dayofyear",
		"hourofday": "hour", "week_of_year weekofyear": "week",
	}
	for names, part := range getters {
		get := dateParts[part].get
		register(names, 1, 1, ret(value.Long), typed1(dt, func(t time.Time) any { return int64(get(t)) }))
	}
	register("dayofweek", 1, 1, ret(value.Timespan), typed1(dt, func(t time.Time) any {
		return value.TimespanValue(int64(t.Weekday()) * value.TicksPerDay)
	}))
	register("datetime_part datepart", 2, 2, ret(value.Long), func(a []any) any {
		t, ok := dt(a[1])
		if part := dateParts[strings.ToLower(str(a[0]))]; ok && part.get != nil {
			return int64(part.get(t))
		}
		return nil
	})
	register("datetime_add", 3, 3, ret(value.Datetime), func(a []any) any {
		n, ok1 := toLong(a[1])
		t, ok2 := dt(a[2])
		part := dateParts[strings.ToLower(str(a[0]))]
		if !ok1 || !ok2 || part.add == nil && part.nanos == 0 {
			return nil
		}
		if part.nanos > 0 {
			// No datetime is more than 10,000 years from another.
			if math.Abs(float64(n)*float64(part.nanos)) > 4e20 {
				return nil
			}
			var ticks int64
			if part.nanos >= 100 {
				ticks = n * (part.nanos / 100)
			} else {
				ticks = n / (100 / part.nanos)
			}
			return shiftDatetime(value.FromTime(t), ticks)
		}
		if n > 12e4 || n < -12e4 {
			return nil
		}
		return checkedTime(part.add(t, n))
	})
	register("datetime_diff", 3, 3, ret(value.Long), func(a []any) any {
		t1, ok1 := dt(a[1])
		t2, ok2 := dt(a[2])
		part := dateParts[strings.ToLower(str(a[0]))]
		if !ok1 || !ok2 || part.diff == nil {
			return nil
		}
		if d := part.diff(t1, t2); d != math.MinInt64 {
			return d
		}
		return nil
	})
	register("make_datetime", 1, 7, ret(value.Datetime), func(a []any) any {
		parts := [7]int64{0, 1, 1, 0, 0, 0, 0}
		var seconds float64
		for k, v := range a {
			if k == 5 {
				f, ok := toReal(v)
				if !ok {
					return nil
				}
				seconds = f
				continue
			}
			n, ok := toLong(v)
			if !ok {
				return nil
			}
			parts[k] = n
		}
		if parts[0] < 1 || parts[0] > 9999 || parts[1] < 1 || parts[1] > 12 || parts[2] < 1 ||
			parts[2] > int64(time.Date(int(parts[0]), time.Month(parts[1])+1, 0, 0, 0, 0, 0, time.UTC).Day()) ||
			parts[3] < 0 || parts[3] > 23 || parts[4] < 0 || parts[4] > 59 || !(seconds >= 0 && seconds < 60) {
			return nil
		}
		t := time.Date(int(parts[0]), time.Month(parts[1]), int(parts[2]), int(parts[3]), int(parts[4]), 0, 0, time.UTC)
		return value.DatetimeValue(int64(value.FromTime(t)) + int64(seconds*value.TicksPerSecond))
	})
	register("make_timespan", 1, 5, ret(value.Timespan), func(a []any) any {
		// Two to four arguments start with hours, or with days.
		units := []int64{value.TicksPerDay, value.TicksPerHour, value.TicksPerMinute, value.TicksPerSecond, 1}
		switch len(a) {
		case 2, 3:
			units = units[1:]
		}
		total := int64(0)
		for k, v := range a {
			f, ok := toReal(v)
			if !ok {
				return nil
			}
			total += int64(f * float64(units[k]))
		}
		return value.TimespanValue(total)
	})
	unix := func(scale float64) func([]any) any {
		return typed1(toReal, func(f float64) any {
			ticks := f * scale
			if ticks > 2.5e18 || ticks < -6.2e17 {
				return nil
			}
			return value.DatetimeValue(int64(ticks))
		})
	}
	register("unixtime_seconds_todatetime", 1, 1, ret(value.Datetime), unix(value.TicksPerSecond))
	register("unixtime_milliseconds_todatetime", 1, 1, ret(value.Datetime), unix(value.TicksPerMillisecond))
	register("unixtime_microseconds_todatetime", 1, 1, ret(value.Datetime), unix(value.TicksPerMicrosecond))
	register("unixtime_nanoseconds_todatetime", 1, 1, ret(value.Datetime), unix(0.01))
	// zoned converts a datetime with the time zone its second argument
	// names.
	zoned := func(convert func(t time.Time, loc *time.Location) time.Time) func([]any) any {
		zoneArg := func(v any) (*time.Location, bool) { return zone(str(v)) }
		return typed2(dt, zoneArg, func(t time.Time, loc *time.Location) any { return value.FromTime(convert(t, loc)) })
	}
	register("datetime_utc_to_local", 2, 2, ret(value.Datetime), zoned(func(t time.Time, loc *time.Location) time.Time {
		_, offset := t.In(loc).Zone()
		return t.Add(time.Duration(offset) * time.Second)
	}))
	register("datetime_local_to_utc", 2, 2, ret(value.Datetime), zoned(func(t time.Time, loc *time.Location) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc).UTC()
	}))
	register("format_datetime", 2, 2, ret(value.String), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return ""
		}
		return formatDatetime(t, str(a[1]))
	})
	register("format_timespan", 2, 2, ret(value.String), func(a []any) any {
		span, ok := a[0].(value.TimespanValue)
		if !ok {
			return ""
		}
		return formatTimespan(span, str(a[1]))
	})
}

// formatRuns writes format with each run of n copies of a specifier
// letter c replaced by spec(c, n), which reports false for other letters.
// The runs of f and F write the first n digits of the 7-digit fraction,
// F without trailing zeros.
func formatRuns(format string, fraction int, spec func(c byte, n int) (string, bool)) string {
	var b strings.Builder
	for i := 0; i < len(format); {
		c, n := format[i], 1
		for i+n < len(format) && format[i+n] == c {
			n++
		}
		s, ok := spec(c, n)
		switch {
		case ok:
		case c == 'f' || c == 'F':
			s = pad(fraction, 7)[:min(n, 7)]
			if c == 'F' {
				s = strings.TrimRight(s, "0")
			}
		default:
			s = format[i : i+n]
		}
		b.WriteString(s)
		i += n
	}
	return b.String()
}

// formatDatetime implements format_datetime's .NET-style specifiers.
func formatDatetime(t time.Time, format string) string {
	return formatRuns(format, t.Nanosecond()/100, func(c byte, n int) (string, bool) {
		var v int
		switch c {
		case 'y':
			switch {
			case n >= 4:
				return pad(t.Year(), 4), true
			case n == 1:
				return strconv.Itoa(t.Year() % 100), true
			}
			return pad(t.Year()%100, 2), true
		case 't':
			if t.Hour() < 12 {
				return "AM"[:min(n, 2)], true
			}
			return "PM"[:min(n, 2)], true
		case 'M':
			v = int(t.Month())
		case 'd':
			v = t.Day()
		case 'H':
			v = t.Hour()
		case 'h':
			// 12-hour clock: 0 and 12 are 12.
			v = (t.Hour()+11)%12 + 1
		case 'm':
			v = t.Minute()
		case 's':
			v = t.Second()
		default:
			return "", false
		}
		if n >= 2 {
			return pad(v, 2), true
		}
		return strconv.Itoa(v), true
	})
}

func pad(v, width int) string {
	s := strconv.Itoa(v)
	if n := width - len(s); n > 0 {
		s = strings.Repeat("0", n) + s
	}
	return s
}

func formatTimespan(span value.TimespanValue, format string) string {
	ticks, sign := int64(span), ""
	if ticks < 0 {
		ticks, sign = -ticks, "-"
	}
	return sign + formatRuns(format, int(ticks%value.TicksPerSecond), func(c byte, n int) (string, bool) {
		var v int64
		switch c {
		case 'd':
			v = ticks / value.TicksPerDay
		case 'h', 'H':
			v = ticks / value.TicksPerHour % 24
		case 'm':
			v = ticks / value.TicksPerMinute % 60
		case 's':
			v = ticks / value.TicksPerSecond % 60
		default:
			return "", false
		}
		return pad(int(v), n), true
	})
}

// addMonths adds months as .NET does, clamping the day to the last day of
// the resulting month.
func addMonths(t time.Time, n int64) time.Time {
	y, m, d := t.Date()
	total := int64(y)*12 + int64(m-1) + n
	year, month := int(total/12), time.Month(total%12+1)
	if last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day(); d > last {
		d = last
	}
	return time.Date(year, month, d, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}
