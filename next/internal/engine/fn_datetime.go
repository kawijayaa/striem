package engine

import (
	"strings"
	"time"

	"github.com/kawijayaa/striem/next/internal/value"
)

func dt(v any) (time.Time, bool) {
	d, ok := v.(value.DatetimeValue)
	if !ok {
		if s, isString := v.(string); isString {
			if d, ok = value.ParseDatetime(s); !ok {
				return time.Time{}, false
			}
		} else {
			return time.Time{}, false
		}
	}
	return d.Time(), true
}

func dtFn(f func(time.Time) any) func([]any) any {
	return func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return f(t)
	}
}

func offsetArg(a []any, unit string) int {
	if len(a) < 2 {
		return 0
	}
	n, _ := toLong(a[1])
	if n > 100000 || n < -100000 {
		return 0
	}
	return int(n)
}

func startOfWeek(t time.Time) time.Time {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -int(day.Weekday()))
}

func datePart(part string, t time.Time) (any, bool) {
	switch strings.ToLower(part) {
	case "year":
		return int64(t.Year()), true
	case "quarter":
		return int64((int(t.Month())-1)/3 + 1), true
	case "month":
		return int64(t.Month()), true
	case "week_of_year", "weekofyear", "week":
		_, w := t.ISOWeek()
		return int64(w), true
	case "day":
		return int64(t.Day()), true
	case "dayofyear":
		return int64(t.YearDay()), true
	case "hour":
		return int64(t.Hour()), true
	case "minute":
		return int64(t.Minute()), true
	case "second":
		return int64(t.Second()), true
	case "millisecond":
		return int64(t.Nanosecond() / 1e6), true
	case "microsecond":
		return int64(t.Nanosecond() / 1e3), true
	case "nanosecond":
		return int64(t.Nanosecond()), true
	}
	return nil, false
}

func addPart(part string, n int64, t time.Time) (time.Time, bool) {
	if n > 1e7 || n < -1e7 {
		return time.Time{}, false
	}
	switch strings.ToLower(part) {
	case "year":
		return addMonths(t, n*12), true
	case "quarter":
		return addMonths(t, n*3), true
	case "month":
		return addMonths(t, n), true
	case "week":
		return t.AddDate(0, 0, int(n)*7), true
	case "day":
		return t.AddDate(0, 0, int(n)), true
	case "hour":
		return t.Add(time.Duration(n) * time.Hour), true
	case "minute":
		return t.Add(time.Duration(n) * time.Minute), true
	case "second":
		return t.Add(time.Duration(n) * time.Second), true
	case "millisecond":
		return t.Add(time.Duration(n) * time.Millisecond), true
	case "microsecond":
		return t.Add(time.Duration(n) * time.Microsecond), true
	case "nanosecond":
		return t.Add(time.Duration(n)), true
	}
	return time.Time{}, false
}

// diffPart counts the part boundaries between b and a, as datetime_diff
// does.
func diffPart(part string, a, b time.Time) (int64, bool) {
	switch strings.ToLower(part) {
	case "year":
		return int64(a.Year() - b.Year()), true
	case "quarter":
		return int64((a.Year()*12+int(a.Month())-1)/3 - (b.Year()*12+int(b.Month())-1)/3), true
	case "month":
		return int64((a.Year()*12 + int(a.Month())) - (b.Year()*12 + int(b.Month()))), true
	case "week":
		return int64(startOfWeek(a).Sub(startOfWeek(b)).Hours() / 24 / 7), true
	case "day":
		da := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
		db := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
		return int64(da.Sub(db).Hours() / 24), true
	case "hour":
		return floorDiv(a.Unix(), 3600) - floorDiv(b.Unix(), 3600), true
	case "minute":
		return floorDiv(a.Unix(), 60) - floorDiv(b.Unix(), 60), true
	case "second":
		return a.Unix() - b.Unix(), true
	case "millisecond":
		return floorDiv(a.UnixNano(), 1e6) - floorDiv(b.UnixNano(), 1e6), true
	case "microsecond":
		return floorDiv(a.UnixNano(), 1e3) - floorDiv(b.UnixNano(), 1e3), true
	case "nanosecond":
		return a.UnixNano() - b.UnixNano(), true
	}
	return 0, false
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
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	register("startofday", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(day(t).AddDate(0, 0, offsetArg(a, "day")))
	})
	register("endofday", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(day(t).AddDate(0, 0, offsetArg(a, "day")+1)) - 1
	})
	register("startofweek", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(startOfWeek(t).AddDate(0, 0, 7*offsetArg(a, "week")))
	})
	register("endofweek", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(startOfWeek(t).AddDate(0, 0, 7*offsetArg(a, "week")+7)) - 1
	})
	register("startofmonth", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(time.Date(t.Year(), t.Month()+time.Month(offsetArg(a, "month")), 1, 0, 0, 0, 0, time.UTC))
	})
	register("endofmonth", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(time.Date(t.Year(), t.Month()+time.Month(offsetArg(a, "month"))+1, 1, 0, 0, 0, 0, time.UTC)) - 1
	})
	register("startofyear", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(time.Date(t.Year()+offsetArg(a, "year"), 1, 1, 0, 0, 0, 0, time.UTC))
	})
	register("endofyear", 1, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		if !ok {
			return nil
		}
		return value.FromTime(time.Date(t.Year()+offsetArg(a, "year")+1, 1, 1, 0, 0, 0, 0, time.UTC)) - 1
	})
	register("getyear", 1, 1, ret(value.Long), dtFn(func(t time.Time) any { return int64(t.Year()) }))
	register("getmonth monthofyear", 1, 1, ret(value.Long), dtFn(func(t time.Time) any { return int64(t.Month()) }))
	register("dayofmonth", 1, 1, ret(value.Long), dtFn(func(t time.Time) any { return int64(t.Day()) }))
	register("dayofyear", 1, 1, ret(value.Long), dtFn(func(t time.Time) any { return int64(t.YearDay()) }))
	register("hourofday", 1, 1, ret(value.Long), dtFn(func(t time.Time) any { return int64(t.Hour()) }))
	register("dayofweek", 1, 1, ret(value.Timespan), dtFn(func(t time.Time) any {
		return value.TimespanValue(int64(t.Weekday()) * value.TicksPerDay)
	}))
	register("week_of_year weekofyear", 1, 1, ret(value.Long), dtFn(func(t time.Time) any {
		_, w := t.ISOWeek()
		return int64(w)
	}))
	register("datetime_part datepart", 2, 2, ret(value.Long), func(a []any) any {
		t, ok := dt(a[1])
		if !ok {
			return nil
		}
		v, _ := datePart(str(a[0]), t)
		return v
	})
	register("datetime_add", 3, 3, ret(value.Datetime), func(a []any) any {
		n, ok1 := toLong(a[1])
		t, ok2 := dt(a[2])
		if !ok1 || !ok2 {
			return nil
		}
		r, ok := addPart(str(a[0]), n, t)
		if !ok {
			return nil
		}
		return value.FromTime(r)
	})
	register("datetime_diff", 3, 3, ret(value.Long), func(a []any) any {
		t1, ok1 := dt(a[1])
		t2, ok2 := dt(a[2])
		if !ok1 || !ok2 {
			return nil
		}
		n, ok := diffPart(str(a[0]), t1, t2)
		if !ok {
			return nil
		}
		return n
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
		if parts[0] < 1 || parts[0] > 9999 || parts[1] < 1 || parts[1] > 12 || parts[2] < 1 || parts[2] > 31 {
			return nil
		}
		t := time.Date(int(parts[0]), time.Month(parts[1]), int(parts[2]), int(parts[3]), int(parts[4]), 0, 0, time.UTC)
		return value.DatetimeValue(int64(value.FromTime(t)) + int64(seconds*value.TicksPerSecond))
	})
	register("make_timespan", 1, 5, ret(value.Timespan), func(a []any) any {
		var units []int64
		switch len(a) {
		case 2:
			units = []int64{value.TicksPerHour, value.TicksPerMinute}
		case 3:
			units = []int64{value.TicksPerHour, value.TicksPerMinute, value.TicksPerSecond}
		case 4:
			units = []int64{value.TicksPerDay, value.TicksPerHour, value.TicksPerMinute, value.TicksPerSecond}
		default:
			units = []int64{value.TicksPerDay, value.TicksPerHour, value.TicksPerMinute, value.TicksPerSecond, 1}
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
		return func(a []any) any {
			f, ok := toReal(a[0])
			if !ok {
				return nil
			}
			ticks := f * scale
			if ticks > 2.5e18 || ticks < -6.2e17 {
				return nil
			}
			return value.DatetimeValue(int64(ticks))
		}
	}
	register("unixtime_seconds_todatetime", 1, 1, ret(value.Datetime), unix(value.TicksPerSecond))
	register("unixtime_milliseconds_todatetime", 1, 1, ret(value.Datetime), unix(value.TicksPerMillisecond))
	register("unixtime_microseconds_todatetime", 1, 1, ret(value.Datetime), unix(value.TicksPerMicrosecond))
	register("unixtime_nanoseconds_todatetime", 1, 1, ret(value.Datetime), unix(0.01))
	register("datetime_utc_to_local", 2, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		loc, okZone := zone(str(a[1]))
		if !ok || !okZone {
			return nil
		}
		local := t.In(loc)
		_, offset := local.Zone()
		return value.FromTime(t.Add(time.Duration(offset) * time.Second))
	})
	register("datetime_local_to_utc", 2, 2, ret(value.Datetime), func(a []any) any {
		t, ok := dt(a[0])
		loc, okZone := zone(str(a[1]))
		if !ok || !okZone {
			return nil
		}
		local := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
		return value.FromTime(local.UTC())
	})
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

// formatDatetime implements format_datetime's .NET-style specifiers.
func formatDatetime(t time.Time, format string) string {
	var b strings.Builder
	for i := 0; i < len(format); {
		c := format[i]
		n := 1
		for i+n < len(format) && format[i+n] == c {
			n++
		}
		switch c {
		case 'y':
			switch {
			case n >= 4:
				b.WriteString(pad(t.Year(), 4))
			case n == 1:
				b.WriteString(itoa(t.Year() % 100))
			default:
				b.WriteString(pad(t.Year()%100, 2))
			}
		case 'M':
			writeNumber(&b, int(t.Month()), n)
		case 'd':
			writeNumber(&b, t.Day(), n)
		case 'H':
			writeNumber(&b, t.Hour(), n)
		case 'h':
			hour := t.Hour() % 12
			if hour == 0 {
				hour = 12
			}
			writeNumber(&b, hour, n)
		case 'm':
			writeNumber(&b, t.Minute(), n)
		case 's':
			writeNumber(&b, t.Second(), n)
		case 'f', 'F':
			digits := pad(t.Nanosecond()/100, 7)
			if n > 7 {
				n = 7
			}
			part := digits[:n]
			if c == 'F' {
				part = strings.TrimRight(part, "0")
			}
			b.WriteString(part)
		case 't':
			if t.Hour() < 12 {
				b.WriteString("AM"[:min(n, 2)])
			} else {
				b.WriteString("PM"[:min(n, 2)])
			}
		default:
			b.WriteString(format[i : i+n])
		}
		i += n
	}
	return b.String()
}

func writeNumber(b *strings.Builder, v, n int) {
	if n >= 2 {
		b.WriteString(pad(v, 2))
	} else {
		b.WriteString(itoa(v))
	}
}

func pad(v, width int) string {
	s := itoa(v)
	for len(s) < width {
		s = "0" + s
	}
	return s
}

func formatTimespan(span value.TimespanValue, format string) string {
	ticks := int64(span)
	negative := ticks < 0
	if negative {
		ticks = -ticks
	}
	parts := map[byte]int64{
		'd': ticks / value.TicksPerDay,
		'h': ticks / value.TicksPerHour % 24,
		'H': ticks / value.TicksPerHour % 24,
		'm': ticks / value.TicksPerMinute % 60,
		's': ticks / value.TicksPerSecond % 60,
	}
	var b strings.Builder
	if negative {
		b.WriteByte('-')
	}
	for i := 0; i < len(format); {
		c := format[i]
		n := 1
		for i+n < len(format) && format[i+n] == c {
			n++
		}
		switch c {
		case 'd', 'h', 'H', 'm', 's':
			b.WriteString(pad(int(parts[c]), n))
		case 'f', 'F':
			digits := pad(int(ticks%value.TicksPerSecond), 7)
			part := digits[:min(n, 7)]
			if c == 'F' {
				part = strings.TrimRight(part, "0")
			}
			b.WriteString(part)
		default:
			b.WriteString(format[i : i+n])
		}
		i += n
	}
	return b.String()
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
