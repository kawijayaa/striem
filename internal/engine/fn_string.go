package engine

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/value"
)

// MaxStringBuild bounds strings functions such as strrep build.
const MaxStringBuild = 1 << 20

var errTooLong = errors.New("the result would exceed 1 MiB")

func str(v any) string {
	if v == nil {
		return ""
	}
	return toStr(v)
}

// fullText is the text of v with a datetime in its full 7-digit fraction
// form, which reverse() and the hash functions use.
func fullText(v any) string {
	if d, ok := v.(value.DatetimeValue); ok {
		return d.Time().Format("2006-01-02T15:04:05.0000000Z")
	}
	return str(v)
}

func runes(s string) []rune { return []rune(s) }

// constRegex compiles a constant regular expression argument once.
func constRegex(args []*cexpr, k int) (*regexp.Regexp, error) {
	if k >= len(args) || !args[k].isConst {
		return nil, nil
	}
	re, err := compileRegex(str(args[k].eval(0)))
	if err != nil {
		return nil, &Error{Message: "invalid regular expression: " + err.Error()}
	}
	return re, nil
}

func regexArg(fixed *regexp.Regexp, v any) *regexp.Regexp {
	if fixed != nil {
		return fixed
	}
	re, err := cachedRegex(str(v))
	if err != nil {
		return nil
	}
	return re
}

func init() {
	register("strlen", 1, 1, ret(value.Long), func(a []any) any { return int64(utf8.RuneCountInString(str(a[0]))) })
	register("string_size", 1, 1, ret(value.Long), func(a []any) any { return int64(len(str(a[0]))) })
	register("tolower", 1, 1, ret(value.String), func(a []any) any { return strings.ToLower(str(a[0])) })
	register("toupper", 1, 1, ret(value.String), func(a []any) any { return strings.ToUpper(str(a[0])) })
	register("tostring", 1, 1, ret(value.String), func(a []any) any { return str(a[0]) })
	register("reverse", 1, 1, ret(value.String), func(a []any) any {
		r := runes(fullText(a[0]))
		for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
			r[i], r[j] = r[j], r[i]
		}
		return string(r)
	})
	register("substring", 2, 3, ret(value.String), func(a []any) any {
		r := runes(str(a[0]))
		start, ok := toLong(a[1])
		if !ok {
			return nil
		}
		if start < 0 {
			start = 0
		}
		if start > int64(len(r)) {
			return ""
		}
		end := int64(len(r))
		if len(a) > 2 && a[2] != nil {
			n, ok := toLong(a[2])
			if !ok {
				return nil
			}
			if n < 0 {
				return ""
			}
			end = min(end, start+n)
		}
		return string(r[start:end])
	})
	register("strcat", 1, 64, ret(value.String), func(a []any) any {
		var b strings.Builder
		for _, v := range a {
			b.WriteString(str(v))
			if b.Len() > MaxStringBuild {
				return nil
			}
		}
		return b.String()
	})
	register("strcat_delim", 2, 65, ret(value.String), func(a []any) any {
		parts := make([]string, len(a)-1)
		for k, v := range a[1:] {
			parts[k] = str(v)
		}
		return strings.Join(parts, str(a[0]))
	})
	register("strcat_array", 2, 2, ret(value.String), func(a []any) any {
		array, ok := a[0].([]any)
		if !ok {
			return nil
		}
		parts := make([]string, len(array))
		for k, v := range array {
			parts[k] = value.ToString(v)
		}
		return strings.Join(parts, str(a[1]))
	})
	register("strrep", 2, 3, ret(value.String), func(a []any) any {
		n, ok := toLong(a[1])
		if !ok || n < 0 {
			return nil
		}
		s, delim := str(a[0]), ""
		if len(a) > 2 {
			delim = str(a[2])
		}
		if n > 0 && int64(len(s)+len(delim))*n > MaxStringBuild {
			return nil
		}
		if n == 0 || len(s)+len(delim) == 0 {
			return ""
		}
		var b strings.Builder
		b.Grow(int(int64(len(s)+len(delim))*n) - len(delim))
		for k := int64(0); k < n; k++ {
			if k > 0 {
				b.WriteString(delim)
			}
			b.WriteString(s)
		}
		return b.String()
	})
	register("strcmp", 2, 2, ret(value.Long), func(a []any) any { return int64(strings.Compare(str(a[0]), str(a[1]))) })
	register("split", 2, 3, ret(value.Dynamic), func(a []any) any {
		s, d := str(a[0]), str(a[1])
		var parts []string
		if d == "" {
			parts = []string{s}
		} else {
			parts = strings.Split(s, d)
		}
		out := make([]any, len(parts))
		for k, p := range parts {
			out[k] = p
		}
		if len(a) > 2 {
			i, ok := toLong(a[2])
			if !ok || i < 0 || i >= int64(len(out)) {
				return []any{}
			}
			return []any{out[i]}
		}
		return out
	})
	register("replace_string", 3, 3, ret(value.String), func(a []any) any {
		lookup := str(a[1])
		if lookup == "" {
			return str(a[0])
		}
		out := strings.ReplaceAll(str(a[0]), lookup, str(a[2]))
		if len(out) > MaxStringBuild*4 {
			return nil
		}
		return out
	})
	registerPrepared("replace_regex replace", 3, 3, ret(value.String), func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		fixed, err := constRegex(args, 1)
		if err != nil {
			return nil, err
		}
		return func(a []any) any {
			re := regexArg(fixed, a[1])
			if re == nil {
				return nil
			}
			return re.ReplaceAllString(str(a[0]), kustoReplacement(str(a[2])))
		}, nil
	})
	registerPrepared("trim", 2, 2, ret(value.String), trimFn(true, true))
	registerPrepared("trim_start", 2, 2, ret(value.String), trimFn(true, false))
	registerPrepared("trim_end", 2, 2, ret(value.String), trimFn(false, true))
	registerPrepared("extract", 3, 4, func(args []*cexpr) value.Type {
		if len(args) == 4 && args[3].isConst {
			if t, ok := args[3].eval(0).(string); ok {
				if typ, ok := value.ParseType(t); ok {
					return outputType(typ)
				}
			}
			return args[3].typ
		}
		return value.String
	}, func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		fixed, err := constRegex(args, 0)
		if err != nil {
			return nil, err
		}
		var target value.Type = value.String
		if len(args) == 4 {
			if t, ok := args[3].eval(0).(string); ok {
				if typ, ok := value.ParseType(t); ok {
					target = outputType(typ)
				}
			} else {
				target = args[3].typ
			}
		}
		return func(a []any) any {
			re := regexArg(fixed, a[0])
			group, ok := toLong(a[1])
			if re == nil || !ok || group < 0 || int(group) > re.NumSubexp() {
				return nil
			}
			m := re.FindStringSubmatch(str(a[2]))
			if m == nil {
				if target == value.String {
					return ""
				}
				return nil
			}
			if target == value.String {
				return m[group]
			}
			return value.Convert(m[group], target)
		}, nil
	})
	registerPrepared("extract_all extractall", 2, 3, ret(value.Dynamic), func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		fixed, err := constRegex(args, 0)
		if err != nil {
			return nil, err
		}
		return func(a []any) any {
			re := regexArg(fixed, a[0])
			if re == nil {
				return nil
			}
			source := a[len(a)-1]
			var groups []int64
			if len(a) == 3 {
				if array, ok := a[1].([]any); ok {
					for _, g := range array {
						if n, ok := toLong(g); ok && n >= 0 && int(n) <= re.NumSubexp() {
							groups = append(groups, n)
						} else {
							return nil
						}
					}
				}
			}
			matches := re.FindAllStringSubmatch(str(source), 10000)
			if len(matches) == 0 {
				return nil
			}
			out := make([]any, 0, len(matches))
			for _, m := range matches {
				switch {
				case groups != nil:
					row := make([]any, len(groups))
					for k, g := range groups {
						row[k] = m[g]
					}
					out = append(out, row)
				case re.NumSubexp() == 0:
					out = append(out, m[0])
				case re.NumSubexp() == 1:
					out = append(out, m[1])
				default:
					row := make([]any, re.NumSubexp())
					for k := range row {
						row[k] = m[k+1]
					}
					out = append(out, row)
				}
			}
			return out
		}, nil
	})
	registerPrepared("indexof_regex", 2, 5, ret(value.Long), func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		fixed, err := constRegex(args, 1)
		if err != nil {
			return nil, err
		}
		return func(a []any) any {
			re := regexArg(fixed, a[1])
			s := str(a[0])
			if re == nil {
				return nil
			}
			// Matches do not overlap.
			return nthIndex(a[2:], len(s), false, func(from, to int) (int, int) {
				if loc := re.FindStringIndex(s[from:to]); loc != nil {
					return from + loc[0], from + max(loc[1], loc[0]+1)
				}
				return -1, 0
			})
		}, nil
	})
	register("indexof", 2, 5, ret(value.Long), func(a []any) any {
		s, lookup := runes(str(a[0])), str(a[1])
		return nthIndex(a[2:], len(s), true, func(from, to int) (int, int) {
			if i := strings.Index(string(s[from:to]), lookup); i >= 0 {
				at := from + utf8.RuneCountInString(string(s[from:to])[:i])
				return at, at + max(1, utf8.RuneCountInString(lookup))
			}
			return -1, 0
		})
	})
	register("countof", 2, 3, ret(value.Long), func(a []any) any {
		s, search := str(a[0]), str(a[1])
		if search == "" {
			return int64(0)
		}
		if len(a) > 2 && str(a[2]) == "regex" {
			re, err := cachedRegex(search)
			if err != nil {
				return nil
			}
			return int64(len(re.FindAllStringIndex(s, -1)))
		}
		// Overlapping matches count, as in Kusto.
		count := int64(0)
		for i := 0; i+len(search) <= len(s); {
			j := strings.Index(s[i:], search)
			if j < 0 {
				break
			}
			count++
			i += j + 1
		}
		return count
	})
	register("translate", 3, 3, ret(value.String), func(a []any) any {
		from, to := runes(str(a[0])), runes(str(a[1]))
		mapping := map[rune]rune{}
		for k, r := range from {
			switch {
			case len(to) == 0:
				mapping[r] = -1
			case k < len(to):
				mapping[r] = to[k]
			default:
				mapping[r] = to[len(to)-1]
			}
		}
		var b strings.Builder
		for _, r := range str(a[2]) {
			if m, ok := mapping[r]; ok {
				if m >= 0 {
					b.WriteRune(m)
				}
				continue
			}
			b.WriteRune(r)
		}
		return b.String()
	})
	register("isascii", 1, 1, ret(value.Bool), func(a []any) any { return isASCII(str(a[0])) })
	register("isutf8", 1, 1, ret(value.Bool), func(a []any) any { return utf8.ValidString(str(a[0])) })
	register("regex_quote", 1, 1, ret(value.String), func(a []any) any { return regexp.QuoteMeta(str(a[0])) })
	register("unicode_codepoints_from_string to_utf8", 1, 1, ret(value.Dynamic), func(a []any) any {
		var out []any
		for _, r := range str(a[0]) {
			out = append(out, int64(r))
		}
		if out == nil {
			return []any{}
		}
		return out
	})
	register("unicode_codepoints_to_string make_string", 1, 64, ret(value.String), func(a []any) any {
		var b strings.Builder
		var add func(v any) bool
		add = func(v any) bool {
			if array, ok := v.([]any); ok {
				for _, item := range array {
					if !add(item) {
						return false
					}
				}
				return true
			}
			n, ok := toLong(v)
			if !ok || n < 0 || n > utf8.MaxRune {
				return false
			}
			b.WriteRune(rune(n))
			return true
		}
		for _, v := range a {
			if !add(v) {
				return nil
			}
		}
		return b.String()
	})
	register("not", 1, 1, ret(value.Bool), func(a []any) any {
		b, ok := a[0].(bool)
		if !ok {
			return nil
		}
		return !b
	})
	register("has_any_index", 2, 2, ret(value.Long), func(a []any) any {
		array, ok := a[1].([]any)
		if !ok {
			return nil
		}
		s := str(a[0])
		for k, v := range array {
			if hasMatcher(value.ToString(v), false)(s) {
				return int64(k)
			}
		}
		return int64(-1)
	})
}

func trimFn(start, end bool) func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
	return func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		build := func(pattern string) (*regexp.Regexp, *regexp.Regexp, error) {
			var a, b *regexp.Regexp
			var err error
			if start {
				if a, err = compileRegex("^(?:" + pattern + ")+"); err != nil {
					return nil, nil, err
				}
			}
			if end {
				if b, err = compileRegex("(?:" + pattern + ")+$"); err != nil {
					return nil, nil, err
				}
			}
			return a, b, nil
		}
		var fa, fb *regexp.Regexp
		if args[0].isConst {
			var err error
			if fa, fb, err = build(str(args[0].eval(0))); err != nil {
				return nil, &Error{Message: "invalid regular expression: " + err.Error()}
			}
		}
		return func(a []any) any {
			ra, rb := fa, fb
			if !args[0].isConst {
				var err error
				if ra, rb, err = build(str(a[0])); err != nil {
					return nil
				}
			}
			s := str(a[1])
			if ra != nil {
				s = ra.ReplaceAllString(s, "")
			}
			if rb != nil {
				s = rb.ReplaceAllString(s, "")
			}
			return s
		}, nil
	}
}

// kustoReplacement converts \1 group references to Go's ${1}.
func kustoReplacement(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			b.WriteString("$$")
			continue
		}
		if c == '\\' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
			j := i + 1
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			n, _ := strconv.Atoi(s[i+1 : j])
			b.WriteString("${" + strconv.Itoa(n) + "}")
			i = j - 1
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// nthIndex runs the indexof family's search: opts are the optional start,
// length and occurrence. A negative start counts from the end when
// fromEnd is set. Each further occurrence is searched for after the
// previous match, in a window of the same length.
func nthIndex(opts []any, n int, fromEnd bool, find func(from, to int) (at, next int)) any {
	start, length, occurrence := int64(0), int64(-1), int64(1)
	for k, p := range []*int64{&start, &length, &occurrence} {
		if k < len(opts) && opts[k] != nil {
			var ok bool
			if *p, ok = toLong(opts[k]); !ok {
				return nil
			}
		}
	}
	if start < 0 && fromEnd {
		start += int64(n)
	}
	if start < 0 || start > int64(n) || length < -1 || occurrence <= 0 {
		return nil
	}
	for from := int(start); from <= n; {
		to := n
		if length >= 0 {
			to = min(n, from+int(length))
		}
		at, next := find(from, to)
		if at < 0 {
			break
		}
		if occurrence--; occurrence == 0 {
			return int64(at)
		}
		from = next
	}
	return int64(-1)
}
