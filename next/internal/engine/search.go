package engine

import (
	"strings"

	"github.com/kawijayaa/striem/next/internal/syntax"
	"github.com/kawijayaa/striem/next/internal/table"
	"github.com/kawijayaa/striem/next/internal/value"
)

// AllEventsTable names the table holding every dataset, which table-less
// search and find skip so rows are not repeated.
const AllEventsTable = "Events"

// searchTables lists the tables a table-less search or find reads.
func (x *executor) searchTables(names []string, hasTables bool, sc *scope) []string {
	if !hasTables {
		var out []string
		for _, name := range x.catalog.TableNames() {
			if name != AllEventsTable {
				out = append(out, name)
			}
		}
		return out
	}
	var out []string
	for _, n := range names {
		out = append(out, x.matchTables(unquoteName(n), sc)...)
	}
	return out
}

func (x *executor) searchSource(s *syntax.Source, sc *scope) (*table.Table, error) {
	spec := s.Search
	var parts []*table.Table
	var labels []string
	for _, name := range x.searchTables(spec.Tables, spec.HasTables, sc) {
		t, err := x.tableByName(name, s, sc)
		if err != nil {
			return nil, err
		}
		matched, err := x.searchTable(t, *spec, s, &env{x: x, scope: sc, t: t}, name)
		if err != nil {
			return nil, err
		}
		parts = append(parts, matched)
		labels = append(labels, name)
	}
	if len(parts) == 0 {
		return newTable([]table.Column{{Name: "$table", Type: value.String}}, []table.Vector{table.Slice{}}, 0), nil
	}
	out := unionTables(parts, false)
	var sources []table.Vector
	for k, p := range parts {
		sources = append(sources, table.Const{Value: labels[k], N: p.Rows})
	}
	out.Columns = append([]table.Column{{Name: "$table", Type: value.String}}, out.Columns...)
	out.Vectors = append([]table.Vector{table.NewConcat(sources)}, out.Vectors...)
	return out, nil
}

// searchTable keeps the rows of t matching a search predicate.
func (x *executor) searchTable(t *table.Table, spec syntax.SearchSpec, node syntax.Node, e *env, name string) (*table.Table, error) {
	pred, err := x.compileSearch(spec.Term, e.with(t), spec.Kind == "case_sensitive")
	if err != nil {
		return nil, err
	}
	keep := x.filterRows(t, spec.Term, e.with(t), pred)
	return table.SelectTable(t, keep), nil
}

// compileSearch compiles a search predicate, where a bare string matches
// any column and Column:"term" matches one.
func (x *executor) compileSearch(node syntax.Expression, e *env, caseSensitive bool) (*cexpr, error) {
	switch n := node.(type) {
	case *syntax.LiteralExpression:
		if n.Kind == syntax.StringToken {
			term, err := syntax.StringValue(n)
			if err != nil {
				return nil, errorAt(n, "invalid string")
			}
			match := searchMatcher(term, caseSensitive)
			t := e.t
			// Stored columns rule out rows that lack the term's longest
			// literal run without decoding them, and match dynamic values
			// token by token in place. Typed columns whose text cannot
			// hold the run are skipped.
			core := strings.ToLower(literalCore(term))
			safe := value.SafeNeedle(core)
			inner := strings.Contains(strings.Trim(term, "*"), "*")
			// A term without wildcards matches as has does, at term
			// boundaries; wildcards free the edge they sit on.
			start := !inner && !strings.HasPrefix(term, "*")
			end := !inner && !strings.HasSuffix(term, "*")
			want := &needle{lower: core, terms: value.NeedleTerms(core, start, end)}
			filters := make([]func(int, *needle) bool, len(t.Columns))
			texts := make([]func(int, func(string) bool) bool, len(t.Columns))
			skip := make([]bool, len(t.Columns))
			// RawData holds every stored column's text, so columns it
			// covers need no separate check.
			cover := -1
			for k, c := range t.Columns {
				if c.Type == value.Dynamic && covered(t.Vectors[k], t.Vectors[k]) {
					cover = k
					break
				}
			}
			for k, c := range t.Columns {
				switch {
				case cover >= 0 && k != cover && (c.Type == value.String || c.Type == value.Dynamic) && covered(t.Vectors[k], t.Vectors[cover]):
					skip[k] = true
				case safe && (c.Type == value.String || c.Type == value.Dynamic):
					filters[k] = containsFilter(t.Vectors[k])
					if c.Type == value.Dynamic && !inner {
						texts[k] = textMatcher(t.Vectors[k])
					}
				case core != "":
					skip[k] = !typeCanHold(c.Type, core)
				}
			}
			return dynamicExpr(value.Bool, func(i int) any {
				for k, c := range t.Columns {
					if skip[k] || (filters[k] != nil && !filters[k](i, want)) {
						continue
					}
					if texts[k] != nil {
						if texts[k](i, match) {
							return true
						}
						continue
					}
					v := t.Vectors[k].Get(i)
					if v == nil {
						continue
					}
					if c.Type == value.Dynamic {
						if s, ok := v.(string); ok {
							if match(s) {
								return true
							}
							continue
						}
					}
					if match(value.ToString(v)) {
						return true
					}
				}
				return false
			}), nil
		}
	case *syntax.BinaryExpression:
		op := strings.ToLower(n.Operator)
		switch op {
		case "and", "or":
			left, err := x.compileSearch(n.Left, e, caseSensitive)
			if err != nil {
				return nil, err
			}
			right, err := x.compileSearch(n.Right, e, caseSensitive)
			if err != nil {
				return nil, err
			}
			lf, rf := left.eval, right.eval
			if op == "and" {
				return dynamicExpr(value.Bool, func(i int) any { return truthy(lf(i)) && truthy(rf(i)) }), nil
			}
			return dynamicExpr(value.Bool, func(i int) any { return truthy(lf(i)) || truthy(rf(i)) }), nil
		case ":":
			column, err := x.compile(n.Left, e)
			if err != nil {
				return nil, err
			}
			term, err := x.compile(n.Right, e)
			if err != nil {
				return nil, err
			}
			match := searchMatcher(toStr(term.eval(0)), caseSensitive)
			f := column.eval
			return dynamicExpr(value.Bool, func(i int) any { return match(toStr(f(i))) }), nil
		}
		if _, star := n.Left.(*syntax.StarExpression); star {
			if pred, negated, ok := stringOperator(op); ok {
				term, err := x.compile(n.Right, e)
				if err != nil {
					return nil, err
				}
				match := pred(toStr(term.eval(0)))
				t := e.t
				return dynamicExpr(value.Bool, func(i int) any {
					for k := range t.Columns {
						if v := t.Vectors[k].Get(i); v != nil && match(toStr(v)) {
							return !negated
						}
					}
					return negated
				}), nil
			}
		}
	case *syntax.CallExpression:
		if name, _ := callName(n); strings.EqualFold(name, "not") && len(n.Args) == 1 {
			inner, err := x.compileSearch(n.Args[0], e, caseSensitive)
			if err != nil {
				return nil, err
			}
			f := inner.eval
			return dynamicExpr(value.Bool, func(i int) any { return !truthy(f(i)) }), nil
		}
	}
	c, err := x.compile(node, e)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// searchMatcher interprets a search term: a plain term matches a whole
// token, and * at either end matches any prefix or suffix.
func searchMatcher(term string, caseSensitive bool) func(string) bool {
	leading := strings.HasPrefix(term, "*")
	trailing := strings.HasSuffix(term, "*") && len(term) > 1
	core := strings.Trim(term, "*")
	if core == "" {
		return func(string) bool { return true }
	}
	if strings.Contains(core, "*") {
		pattern := "(?s)"
		if !caseSensitive {
			pattern += "(?i)"
		}
		for k, part := range strings.Split(core, "*") {
			if k > 0 {
				pattern += ".*"
			}
			pattern += regexpQuote(part)
		}
		re, err := compileRegex(pattern)
		if err != nil {
			return func(string) bool { return false }
		}
		return re.MatchString
	}
	switch {
	case leading && trailing:
		if caseSensitive {
			return func(s string) bool { return strings.Contains(s, core) }
		}
		lower := strings.ToLower(core)
		return func(s string) bool { return containsFold(s, lower) }
	case trailing:
		return hasPrefixMatcher(core, caseSensitive)
	case leading:
		return hasSuffixMatcher(core, caseSensitive)
	}
	return hasMatcher(core, caseSensitive)
}

func (x *executor) find(s *syntax.Source, sc *scope) (*table.Table, error) {
	spec := s.Find
	var parts []*table.Table
	var labels []string
	for _, name := range x.searchTables(spec.Tables, spec.HasTables, sc) {
		t, err := x.tableByName(name, s, sc)
		if err != nil {
			return nil, err
		}
		e := &env{x: x, scope: sc, t: t}
		pred, err := x.compileSearch(spec.Term, e, false)
		if err != nil {
			// A predicate on a column the table lacks matches nothing there.
			continue
		}
		matched := table.SelectTable(t, x.filterRows(t, spec.Term, e, pred))
		parts = append(parts, matched)
		labels = append(labels, name)
	}
	out := &table.Table{}
	var sources []table.Vector
	for k, p := range parts {
		sources = append(sources, table.Const{Value: labels[k], N: p.Rows})
		out.Rows += p.Rows
	}
	out.Columns = []table.Column{{Name: unquoteName(spec.WithSource), Type: value.String}}
	out.Vectors = []table.Vector{table.NewConcat(append(sources, table.Slice{}))}
	if spec.HasProject {
		for _, column := range spec.Project {
			name := unquoteName(column.Name)
			typ := value.Dynamic
			if column.Type != "" {
				if t, ok := value.ParseType(column.Type); ok {
					typ = outputType(t)
				}
			}
			var vectors []table.Vector
			for _, p := range parts {
				if k := p.Index(name); k >= 0 {
					if column.Type == "" {
						typ = p.Columns[k].Type
					}
					vectors = append(vectors, p.Vectors[k])
				} else {
					vectors = append(vectors, table.Const{N: p.Rows})
				}
			}
			out.Columns = append(out.Columns, table.Column{Name: name, Type: typ})
			out.Vectors = append(out.Vectors, table.NewConcat(append(vectors, table.Slice{})))
		}
		if !spec.PackAll {
			return out, nil
		}
	}
	// The other columns go in one bag per row.
	var packs []table.Vector
	for _, p := range parts {
		p := p
		packs = append(packs, packVector{t: p})
	}
	out.Columns = append(out.Columns, table.Column{Name: "pack_", Type: value.Dynamic})
	out.Vectors = append(out.Vectors, table.NewConcat(append(packs, table.Slice{})))
	return out, nil
}

// packVector packs each row's non-empty columns into a bag.
type packVector struct{ t *table.Table }

func (p packVector) Len() int { return p.t.Rows }
func (p packVector) Get(i int) any {
	bag := value.Bag{}
	for k, c := range p.t.Columns {
		v := p.t.Vectors[k].Get(i)
		if v == nil || v == "" {
			continue
		}
		bag[c.Name] = v
	}
	return bag
}

func regexpQuote(s string) string {
	const special = `\.+*?()|[]{}^$`
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(special, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// indexCandidates returns rows that may satisfy a predicate according to a
// term index, or nil to scan every row.
func (x *executor) indexCandidates(t *table.Table, node syntax.Expression, e *env) []int32 {
	return nil
}
