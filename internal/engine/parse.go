package engine

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

func typeRegex(t value.Type) string {
	switch t {
	case value.Long, value.Int:
		return `-?\d+`
	case value.Real, value.Decimal:
		return `-?\d+(?:\.\d+)?(?:[eE][-+]?\d+)?`
	case value.Bool:
		return `(?i:true|false)`
	}
	return ""
}

func (x *executor) parse(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec, ok := op.Body.(syntax.ParseSpec)
	if !ok || spec.Source == nil {
		return nil, errorAt(op, "parse needs an expression, with, and a pattern")
	}
	source, err := x.compile(spec.Source, e)
	if err != nil {
		return nil, err
	}
	type column struct {
		name string
		typ  value.Type
	}
	var columns []column
	var pattern strings.Builder
	pattern.WriteString("^")
	flags := ""
	if spec.Kind == "regex" {
		for _, f := range spec.Flags {
			switch f {
			case 'U', 'i', 'm', 's':
				flags += string(f)
			default:
				return nil, errorAt(op, "unknown regex flag %c", f)
			}
		}
	} else {
		flags = "s"
	}
	for k, item := range spec.Pattern {
		last := k == len(spec.Pattern)-1
		switch item.Kind {
		case syntax.ParseWildcard:
			if last {
				pattern.WriteString(".*")
			} else {
				pattern.WriteString(".*?")
			}
		case syntax.ParseConstant:
			if spec.Kind == "regex" {
				pattern.WriteString(item.Text)
			} else {
				pattern.WriteString(regexp.QuoteMeta(item.Text))
			}
		case syntax.ParseColumn:
			typ := value.String
			if item.Type != "" {
				var ok bool
				if typ, ok = value.ParseType(item.Type); !ok {
					return nil, errorAt(op, "unknown type %s", item.Type)
				}
				typ = outputType(typ)
			}
			// Named groups keep the user's own groups in regex constants from
			// shifting the columns. Regex mode is greedy unless flags has U;
			// relaxed mode falls back to any text when the type does not match.
			inner := ".*?"
			if last || spec.Kind == "regex" {
				inner = ".*"
			}
			if r := typeRegex(typ); r != "" && spec.Kind == "relaxed" {
				inner = r + "|" + inner
			} else if r != "" {
				inner = r
			}
			fmt.Fprintf(&pattern, "(?P<p%d>%s)", len(columns), inner)
			columns = append(columns, column{name: unquoteName(item.Name), typ: typ})
		}
	}
	text := pattern.String()
	if flags != "" {
		text = "(?" + flags + ")" + text
	}
	re, err := compileRegex(text)
	if err != nil {
		return nil, errorAt(op, "invalid parse pattern: %v", err)
	}
	values := make([]table.Slice, len(columns))
	for k := range values {
		values[k] = make(table.Slice, 0, t.Rows)
	}
	keep := make([]int32, 0, t.Rows)
	where := op.Kind == "parse-where"
	f := source.eval
	x.charge(t.Rows * len(columns))
	groups := make([]int, len(columns))
	for k := range groups {
		groups[k] = re.SubexpIndex(fmt.Sprintf("p%d", k))
	}
	for i := 0; i < t.Rows; i++ {
		x.check()
		// Strict kinds treat a typed column that does not convert as no match.
		match := re.FindStringSubmatch(toStr(f(i)))
		row := make([]any, len(columns))
		failed := match == nil
		for k, c := range columns {
			if failed {
				break
			}
			s := match[groups[k]]
			if c.typ == value.String || c.typ == value.Dynamic {
				row[k] = s
			} else if row[k] = value.Convert(strings.TrimSpace(s), c.typ); row[k] == nil {
				failed = spec.Kind != "relaxed"
			}
		}
		if failed {
			if where {
				continue
			}
			for k, c := range columns {
				row[k] = nil
				if c.typ == value.String {
					row[k] = ""
				}
			}
		}
		for k := range columns {
			values[k] = append(values[k], row[k])
		}
		keep = append(keep, int32(i))
	}
	out := t
	if len(keep) != t.Rows {
		out = table.SelectTable(t, keep)
	}
	out = &table.Table{Columns: append([]table.Column(nil), out.Columns...), Vectors: append([]table.Vector(nil), out.Vectors...), Rows: len(keep)}
	for k, c := range columns {
		if index := out.Index(c.name); index >= 0 {
			out.Columns[index] = table.Column{Name: c.name, Type: c.typ}
			out.Vectors[index] = values[k]
		} else {
			out.Columns = append(out.Columns, table.Column{Name: c.name, Type: c.typ})
			out.Vectors = append(out.Vectors, values[k])
		}
	}
	return out, nil
}

func (x *executor) parseKV(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec := op.Body.(syntax.ParseKVSpec)
	source, err := x.compile(spec.Source, e)
	if err != nil {
		return nil, err
	}
	// quote and escape may repeat; a quote is one character, or an opening
	// and a closing one.
	options := map[string]string{}
	q := kvQuoting{}
	for _, o := range spec.Options {
		v := o.Value.Text
		if o.Value.Kind == syntax.StringToken {
			v, _ = syntax.DecodeString(v)
		}
		options[o.Name] = v
		if o.Name == "quote" && v != "" {
			q.open, q.close = q.open+v[:1], q.close+v[len(v)-1:]
		} else if o.Name == "escape" {
			q.escape += v
		}
	}
	var re *regexp.Regexp
	if pattern, ok := options["regex"]; ok {
		if re, err = compileRegex(pattern); err != nil {
			return nil, errorAt(op, "invalid regex: %v", err)
		}
		if re.NumSubexp() < 2 {
			return nil, errorAt(op, "the parse-kv regex needs two groups, for the key and the value")
		}
	}
	pairDelimiter, hasPair := options["pair_delimiter"]
	kvDelimiter, hasKV := options["kv_delimiter"]
	greedy := strings.EqualFold(options["greedy"], "true")
	if q.open == "" && !(hasPair && hasKV) {
		q.open, q.close = `"'`, `"'`
	}
	type key struct {
		name string
		typ  value.Type
	}
	keys := make([]key, len(spec.Keys))
	for k, item := range spec.Keys {
		typ := value.String
		if item.Type != "" {
			var ok bool
			if typ, ok = value.ParseType(item.Type); !ok {
				return nil, errorAt(op, "unknown type %s", item.Type)
			}
			typ = outputType(typ)
		}
		keys[k] = key{name: unquoteName(item.Name), typ: typ}
	}
	values := make([]table.Slice, len(keys))
	for k := range values {
		values[k] = make(table.Slice, t.Rows)
	}
	x.charge(t.Rows * len(keys))
	f := source.eval
	for i := 0; i < t.Rows; i++ {
		x.check()
		text := toStr(f(i))
		pairs := map[string]string{}
		switch {
		case re != nil:
			for _, m := range re.FindAllStringSubmatch(text, -1) {
				if _, seen := pairs[m[1]]; !seen {
					pairs[m[1]] = m[2]
				}
			}
		case hasPair && hasKV:
			// In greedy mode a part without a key/value delimiter continues
			// the previous value, so values run to the next key.
			last := ""
			for _, part := range q.split(text, pairDelimiter) {
				k, v, found := strings.Cut(part, kvDelimiter)
				if !found {
					if greedy && last != "" {
						pairs[last] += pairDelimiter + part
					}
					continue
				}
				last = ""
				k = q.unquote(k)
				if _, seen := pairs[k]; !seen {
					pairs[k], last = v, k
				}
			}
			for k, v := range pairs {
				pairs[k] = q.unquote(v)
			}
		default:
			// Without delimiters, a key is followed by = or : and its value
			// runs to the next space, comma or semicolon.
			for _, k := range keys {
				if v, ok := q.find(text, k.name); ok {
					pairs[k.name] = v
				}
			}
		}
		for k, kk := range keys {
			v, ok := pairs[kk.name]
			if !ok {
				if kk.typ == value.String {
					values[k][i] = ""
				}
				continue
			}
			if kk.typ == value.String {
				values[k][i] = v
			} else {
				values[k][i] = value.Convert(v, kk.typ)
			}
		}
	}
	out := &table.Table{Columns: append([]table.Column(nil), t.Columns...), Vectors: append([]table.Vector(nil), t.Vectors...), Rows: t.Rows}
	for k, kk := range keys {
		if index := out.Index(kk.name); index >= 0 {
			out.Columns[index] = table.Column{Name: kk.name, Type: kk.typ}
			out.Vectors[index] = values[k]
		} else {
			out.Columns = append(out.Columns, table.Column{Name: kk.name, Type: kk.typ})
			out.Vectors = append(out.Vectors, values[k])
		}
	}
	return out, nil
}

// kvQuoting holds parse-kv's quote pairs (open[k] closes with close[k]) and
// escape characters.
type kvQuoting struct{ open, close, escape string }

// quoted returns the end of the quoted value starting at s[0] (just past its
// closing quote), or 0 when s does not start a closed one.
func (q kvQuoting) quoted(s string) int {
	k := -1
	if s != "" {
		k = strings.IndexByte(q.open, s[0])
	}
	if k < 0 {
		return 0
	}
	for i := 1; i < len(s); i++ {
		if strings.IndexByte(q.escape, s[i]) >= 0 {
			i++
		} else if s[i] == q.close[k] {
			return i + 1
		}
	}
	return 0
}

func (q kvQuoting) split(s, delimiter string) []string {
	if delimiter == "" {
		return []string{s}
	}
	var parts []string
	start := 0
	for i := 0; i < len(s); i++ {
		if n := q.quoted(s[i:]); n > 0 {
			i += n - 1
		} else if strings.HasPrefix(s[i:], delimiter) {
			parts = append(parts, s[start:i])
			i += len(delimiter) - 1
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// unquote trims a key or value and strips its quotes and escapes.
func (q kvQuoting) unquote(v string) string {
	v = strings.TrimSpace(v)
	if n := q.quoted(v); n != len(v) {
		return v
	}
	var b strings.Builder
	for i := 1; i < len(v)-1; i++ {
		if strings.IndexByte(q.escape, v[i]) >= 0 && i+1 < len(v)-1 {
			i++
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

func (q kvQuoting) find(text, key string) (string, bool) {
	for from := 0; from < len(text); {
		i := strings.Index(text[from:], key)
		if i < 0 {
			return "", false
		}
		i += from
		end := i + len(key)
		if (i == 0 || !isAlnum(text[i-1])) && end < len(text) && (text[end] == '=' || text[end] == ':') {
			rest := strings.TrimLeft(text[end+1:], " \t")
			if n := q.quoted(rest); n > 0 {
				return q.unquote(rest[:n]), true
			}
			stop := strings.IndexAny(rest, " \t,;")
			if stop < 0 {
				stop = len(rest)
			}
			return rest[:stop], true
		}
		from = i + 1
	}
	return "", false
}
