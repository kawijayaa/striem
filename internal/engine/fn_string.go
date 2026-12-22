package engine

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/value"
)

// MaxStringBuild bounds strings functions such as strrep build.
const MaxStringBuild = 1 << 20

// errTextSize stops a query whose string function would build more text than
// a value may hold.
var errTextSize = &Error{Message: "a string function built more than 4 MiB of text"}

const maxText = 4 * MaxStringBuild

// joinText is strings.Join within the size a value may have.
func joinText(parts []string, delimiter string) string {
	size := 0
	for k, p := range parts {
		if k > 0 {
			size += len(delimiter)
		}
		if size += len(p); size > maxText {
			panic(stopError{errTextSize})
		}
	}
	return strings.Join(parts, delimiter)
}

// replaceAll replaces re's matches within the size a value may have.
func replaceAll(re *regexp.Regexp, s, replacement string) string {
	if longest := len(s) + len(replacement)*4; longest > maxText/16 {
		// References can repeat the whole match, so count them generously.
		size := len(s)
		references := strings.Count(replacement, "$")
		for _, m := range re.FindAllStringIndex(s, -1) {
			if size += len(replacement) + references*(m[1]-m[0]); size > 2*maxText {
				panic(stopError{errTextSize})
			}
		}
	}
	return re.ReplaceAllString(s, replacement)
}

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

// regexFn prepares a function whose argument k is a regular expression,
// which is compiled once when it is constant. An invalid constant one is
// an error; with an invalid computed one the call returns null.
func regexFn(k int, f func(re *regexp.Regexp, a []any) any) prepareFn {
	return func(_ *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		var fixed *regexp.Regexp
		if k < len(args) && args[k].isConst {
			var err error
			if fixed, err = compileRegex(str(args[k].eval(0))); err != nil {
				return nil, &Error{Message: "invalid regular expression: " + err.Error()}
			}
		}
		return func(a []any) any {
			re := fixed
			if re == nil {
				var err error
				if re, err = cachedRegex(str(a[k])); err != nil {
					return nil
				}
			}
			return f(re, a)
		}, nil
	}
}

func init() {
	register("strlen", 1, 1, ret(value.Long), func(a []any) any { return int64(utf8.RuneCountInString(str(a[0]))) })
	register("string_size", 1, 1, ret(value.Long), func(a []any) any { return int64(len(str(a[0]))) })
	register("tolower", 1, 1, ret(value.String), func(a []any) any { return strings.ToLower(str(a[0])) })
	register("toupper", 1, 1, ret(value.String), func(a []any) any { return strings.ToUpper(str(a[0])) })
	register("tostring", 1, 1, ret(value.String), func(a []any) any { return str(a[0]) })
	register("reverse", 1, 1, ret(value.String), func(a []any) any {
		r := []rune(fullText(a[0]))
		for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
			r[i], r[j] = r[j], r[i]
		}
		return string(r)
	})
	register("substring", 2, 3, ret(value.String), func(a []any) any {
		r := []rune(str(a[0]))
		start, ok := toLong(a[1])
		if !ok {
			return nil
		}
		// The length counts from the given start, even a negative one:
		// substring("ABCD", -1, 2) is "A".
		end := int64(len(r))
		if len(a) > 2 && a[2] != nil {
			n, ok := toLong(a[2])
			if !ok {
				return nil
			}
			if n < 0 {
				return ""
			}
			if start < end-n {
				end = start + n
			}
		}
		start = max(start, 0)
		if start >= end {
			return ""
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
		return joinText(parts, str(a[0]))
	})
	register("strcat_array", 2, 2, ret(value.String), typedRest(array, func(x []any, a []any) any {
		parts := make([]string, len(x))
		for k, v := range x {
			parts[k] = value.ToString(v)
		}
		return joinText(parts, str(a[1]))
	}))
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
		out := anyStrings(parts)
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
		s, with := str(a[0]), str(a[2])
		if grow := len(with) - len(lookup); grow > 0 && len(s)+strings.Count(s, lookup)*grow > maxText {
			panic(stopError{errTextSize})
		}
		return strings.ReplaceAll(s, lookup, with)
	})
	registerPrepared("replace_regex replace", 3, 3, ret(value.String), regexFn(1, func(re *regexp.Regexp, a []any) any {
		return replaceAll(re, str(a[0]), kustoReplacement(str(a[2])))
	}))
	for names, ends := range map[string][]string{
		"trim":       {"^(?:%s)+", "(?:%s)+$"},
		"trim_start": {"^(?:%s)+"},
		"trim_end":   {"(?:%s)+$"},
	} {
		registerPrepared(names, 2, 2, ret(value.String), trimFn(ends))
	}
	registerPrepared("extract", 3, 4, func(args []*cexpr) value.Type {
		if len(args) == 4 && args[3].isConst {
			if t, ok := typeName(args[3].eval(0)); ok {
				return t
			}
			return args[3].typ
		}
		return value.String
	}, func(n *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		var target value.Type = value.String
		if len(args) == 4 {
			if t, ok := typeName(args[3].eval(0)); ok {
				target = t
			} else if _, isString := args[3].eval(0).(string); !isString {
				target = args[3].typ
			}
		}
		return regexFn(0, func(re *regexp.Regexp, a []any) any {
			group, ok := toLong(a[1])
			if !ok || group < 0 || int(group) > re.NumSubexp() {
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
		})(n, args)
	})
	registerPrepared("extract_all extractall", 2, 3, ret(value.Dynamic), regexFn(0, func(re *regexp.Regexp, a []any) any {
		source := a[len(a)-1]
		var groups []int64
		if len(a) == 3 {
			if array, ok := a[1].([]any); ok {
				// Groups are numbers or names.
				for _, g := range array {
					n, ok := toLong(g)
					if name, isName := g.(string); isName {
						n = int64(re.SubexpIndex(name))
						ok = n > 0
					}
					if ok && n >= 0 && int(n) <= re.NumSubexp() {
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
	}))
	registerPrepared("indexof_regex", 2, 5, ret(value.Long), regexFn(1, func(re *regexp.Regexp, a []any) any {
		s := str(a[0])
		// Matches do not overlap.
		return nthIndex(a[2:], len(s), false, func(from, to int) (int, int) {
			if loc := re.FindStringIndex(s[from:to]); loc != nil {
				return from + loc[0], from + max(loc[1], loc[0]+1)
			}
			return -1, 0
		})
	}))
	register("indexof", 2, 5, ret(value.Long), func(a []any) any {
		s, lookup := str(a[0]), str(a[1])
		step := max(1, utf8.RuneCountInString(lookup))
		if isASCII(s) {
			return nthIndex(a[2:], len(s), true, func(from, to int) (int, int) {
				if i := strings.Index(s[from:to], lookup); i >= 0 {
					return from + i, from + i + step
				}
				return -1, 0
			})
		}
		// offsets holds where each character starts, and the end.
		offsets := make([]int32, 0, len(s)+1)
		for i := range s {
			offsets = append(offsets, int32(i))
		}
		offsets = append(offsets, int32(len(s)))
		return nthIndex(a[2:], len(offsets)-1, true, func(from, to int) (int, int) {
			start := offsets[from]
			if i := strings.Index(s[start:offsets[to]], lookup); i >= 0 {
				at, _ := slices.BinarySearch(offsets, start+int32(i))
				return at, at + step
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
		from, to := []rune(str(a[0])), []rune(str(a[1]))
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
		out := []any{}
		for _, r := range str(a[0]) {
			out = append(out, int64(r))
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
		if !add(a) {
			return nil
		}
		return b.String()
	})
	register("not", 1, 1, ret(value.Bool), func(a []any) any {
		if b, ok := a[0].(bool); ok {
			return !b
		}
		return nil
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

// trimFn prepares trim, trim_start or trim_end, which remove the matches
// of the forms of their regular expression argument.
func trimFn(forms []string) prepareFn {
	return func(_ *syntax.CallExpression, args []*cexpr) (func([]any) any, error) {
		build := func(pattern string) ([]*regexp.Regexp, error) {
			res := make([]*regexp.Regexp, len(forms))
			for k, form := range forms {
				var err error
				if res[k], err = compileRegex(strings.Replace(form, "%s", pattern, 1)); err != nil {
					return nil, err
				}
			}
			return res, nil
		}
		var fixed []*regexp.Regexp
		if args[0].isConst {
			var err error
			if fixed, err = build(str(args[0].eval(0))); err != nil {
				return nil, &Error{Message: "invalid regular expression: " + err.Error()}
			}
		}
		return func(a []any) any {
			res := fixed
			if !args[0].isConst {
				var err error
				if res, err = build(str(a[0])); err != nil {
					return nil
				}
			}
			s := str(a[1])
			for _, re := range res {
				s = re.ReplaceAllString(s, "")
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
