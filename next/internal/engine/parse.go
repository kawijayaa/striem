package engine

import (
	"regexp"
	"strings"

	"github.com/kawijayaa/striem/next/internal/syntax"
	"github.com/kawijayaa/striem/next/internal/table"
	"github.com/kawijayaa/striem/next/internal/value"
)

func typeRegex(t value.Type) string {
	switch t {
	case value.Long, value.Int:
		return `(-?\d+)`
	case value.Real, value.Decimal:
		return `(-?\d+(?:\.\d+)?(?:[eE][-+]?\d+)?)`
	case value.Bool:
		return `((?i:true|false))`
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
			columns = append(columns, column{name: unquoteName(item.Name), typ: typ})
			if r := typeRegex(typ); r != "" && spec.Kind != "relaxed" {
				pattern.WriteString(r)
			} else if last {
				pattern.WriteString("(.*)")
			} else {
				pattern.WriteString("(.*?)")
			}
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
	for i := 0; i < t.Rows; i++ {
		x.check()
		match := re.FindStringSubmatch(toStr(f(i)))
		if match == nil {
			if where {
				continue
			}
			for k, c := range columns {
				var v any
				if c.typ == value.String {
					v = ""
				}
				values[k] = append(values[k], v)
			}
			keep = append(keep, int32(i))
			continue
		}
		failed := false
		row := make([]any, len(columns))
		for k, c := range columns {
			s := ""
			if k+1 < len(match) {
				s = match[k+1]
			}
			if c.typ == value.String || c.typ == value.Dynamic {
				row[k] = s
				continue
			}
			v := value.Convert(s, c.typ)
			if v == nil && spec.Kind != "relaxed" {
				failed = true
			}
			row[k] = v
		}
		if failed && where {
			continue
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
	options := map[string]string{}
	for _, o := range spec.Options {
		v := o.Value.Text
		if o.Value.Kind == syntax.StringToken {
			v, _ = syntax.DecodeString(v)
		}
		options[o.Name] = v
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
	quote := options["quote"]
	escape := options["escape"]
	greedy := strings.EqualFold(options["greedy"], "true")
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
			for _, part := range splitQuoted(text, pairDelimiter, quote, escape) {
				k, v, found := strings.Cut(part, kvDelimiter)
				if !found {
					continue
				}
				k = strings.TrimSpace(k)
				if !greedy {
					v = strings.TrimSpace(v)
				}
				if _, seen := pairs[k]; !seen {
					pairs[k] = unquote(v, quote)
				}
			}
		default:
			// Without delimiters, a key is followed by = or : and its value
			// runs to the next space, comma or semicolon.
			for _, k := range keys {
				if v, ok := findValue(text, k.name, quote); ok {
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

func splitQuoted(s, delimiter, quote, escape string) []string {
	if delimiter == "" {
		return []string{s}
	}
	var parts []string
	var current strings.Builder
	var inQuote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escape != "" && c == escape[0] && i+1 < len(s) {
			current.WriteByte(c)
			current.WriteByte(s[i+1])
			i++
			continue
		}
		if quote != "" && strings.IndexByte(quote, c) >= 0 {
			if inQuote == 0 {
				inQuote = c
			} else if inQuote == c {
				inQuote = 0
			}
		}
		if inQuote == 0 && strings.HasPrefix(s[i:], delimiter) {
			parts = append(parts, current.String())
			current.Reset()
			i += len(delimiter) - 1
			continue
		}
		current.WriteByte(c)
	}
	return append(parts, current.String())
}

func unquote(v, quote string) string {
	if len(v) >= 2 && quote != "" && strings.IndexByte(quote, v[0]) >= 0 && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

func findValue(text, key, quote string) (string, bool) {
	for from := 0; from < len(text); {
		i := strings.Index(text[from:], key)
		if i < 0 {
			return "", false
		}
		i += from
		end := i + len(key)
		if (i == 0 || !isAlnum(text[i-1])) && end < len(text) && (text[end] == '=' || text[end] == ':') {
			rest := text[end+1:]
			if quote == "" {
				quote = `"'`
			}
			if len(rest) > 0 && strings.IndexByte(quote, rest[0]) >= 0 {
				if close := strings.IndexByte(rest[1:], rest[0]); close >= 0 {
					return rest[1 : close+1], true
				}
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
