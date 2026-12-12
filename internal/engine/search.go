package engine

import (
	"regexp"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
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

// searchEach runs keep over each table a search or find reads, leaving out
// the tables it returns nil for, and returns the parts and their names.
func (x *executor) searchEach(names []string, hasTables bool, node syntax.Node, sc *scope,
	keep func(t *table.Table, e *env) (*table.Table, error)) ([]*table.Table, []string, error) {
	var parts []*table.Table
	var labels []string
	var tables []*table.Table
	names = x.searchTables(names, hasTables, sc)
	absent := map[string]bool{}
	for _, name := range names {
		t, err := x.tableByName(name, node, sc)
		if err != nil {
			return nil, nil, err
		}
		tables = append(tables, t)
		for _, c := range t.Columns {
			absent[c.Name] = true
		}
	}
	for k, name := range names {
		t := tables[k]
		// A column one searched table lacks reads as null there, so
		// search in (A, B) x > 1 or y == "q" works across both; a name
		// no table has is still an error.
		part, err := keep(t, &env{x: x, scope: sc, t: t, absent: absent})
		if err != nil {
			return nil, nil, err
		}
		if part != nil {
			parts, labels = append(parts, part), append(labels, name)
		}
	}
	return parts, labels, nil
}

// withLabels puts first a column naming the part each row comes from.
func withLabels(t *table.Table, name string, parts []*table.Table, labels []string) *table.Table {
	vectors := []table.Vector{}
	for k, p := range parts {
		vectors = append(vectors, table.Const{Value: labels[k], N: p.Rows})
	}
	if len(vectors) == 0 {
		vectors = append(vectors, table.Slice{})
	}
	t.Columns = append([]table.Column{{Name: name, Type: value.String}}, t.Columns...)
	t.Vectors = append([]table.Vector{table.NewConcat(vectors)}, t.Vectors...)
	return t
}

func (x *executor) searchSource(s *syntax.Source, sc *scope) (*table.Table, error) {
	spec := s.Search
	search := func(t *table.Table, e *env) (*table.Table, error) { return x.searchTable(t, *spec, e) }
	parts, labels, err := x.searchEach(spec.Tables, spec.HasTables, s, sc, search)
	if err != nil {
		return nil, err
	}
	return withLabels(unionTables(parts, false), "$table", parts, labels), nil
}

// searchTable keeps the rows of t matching a search predicate.
func (x *executor) searchTable(t *table.Table, spec syntax.SearchSpec, e *env) (*table.Table, error) {
	pred, err := x.compileSearch(spec.Term, e.with(t), spec.Kind == "case_sensitive")
	if err != nil {
		return nil, err
	}
	return x.filter(t, pred), nil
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
			safe := value.SafeNeedle(core) && isASCII(literalCore(term))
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
						if value.MatchLeaves(v, match) {
							return true
						}
						continue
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
						if v := t.Vectors[k].Get(i); v != nil && value.MatchLeaves(v, match) {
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
	return x.compile(node, e)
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
			pattern += regexp.QuoteMeta(part)
		}
		re, err := compileRegex(pattern)
		if err != nil {
			return func(string) bool { return false }
		}
		return re.MatchString
	}
	switch {
	case leading && trailing && caseSensitive:
		return containsCSMatcher(core)
	case leading && trailing:
		return containsMatcher(core)
	}
	// A * frees the edge it sits on.
	return termMatcher(core, caseSensitive, !leading, !trailing)
}

func (x *executor) find(s *syntax.Source, sc *scope) (*table.Table, error) {
	spec := s.Find
	find := func(t *table.Table, e *env) (*table.Table, error) {
		pred, err := x.compileSearch(spec.Term, e, false)
		if err != nil {
			// A predicate on a column the table lacks matches nothing there.
			return nil, nil
		}
		return x.filter(t, pred), nil
	}
	parts, labels, err := x.searchEach(spec.Tables, spec.HasTables, s, sc, find)
	if err != nil {
		return nil, err
	}
	out := &table.Table{}
	for _, p := range parts {
		out.Rows += p.Rows
	}
	withLabels(out, unquoteName(spec.WithSource), parts, labels)
	if !spec.HasProject {
		// project-smart: the columns the predicate names and those every
		// table has come out as columns; the rest go in pack_.
		named := map[string]bool{}
		collectNames(spec.Term, named)
		var picked []string
		seen := map[string]bool{}
		for _, p := range parts {
			for _, c := range p.Columns {
				if seen[c.Name] {
					continue
				}
				common := true
				for _, q := range parts {
					common = common && q.Index(c.Name) >= 0
				}
				if common || named[c.Name] {
					seen[c.Name] = true
					picked = append(picked, c.Name)
				}
			}
		}
		for _, name := range picked {
			var typ value.Type
			typed := false
			var vectors []table.Vector
			for _, p := range parts {
				if k := p.Index(name); k >= 0 {
					if !typed {
						typ, typed = p.Columns[k].Type, true
					} else if typ != p.Columns[k].Type {
						typ = value.Dynamic
					}
					vectors = append(vectors, p.Vectors[k])
				} else {
					vectors = append(vectors, table.Const{N: p.Rows})
				}
			}
			out.Add(table.Column{Name: name, Type: typ}, table.NewConcat(append(vectors, table.Slice{})))
		}
		var packs []table.Vector
		for _, p := range parts {
			packs = append(packs, packVector{t: p, skip: seen})
		}
		out.Add(table.Column{Name: "pack_", Type: value.Dynamic}, table.NewConcat(append(packs, table.Slice{})))
		return out, nil
	}
	if spec.HasProject {
		for _, column := range spec.Project {
			name := unquoteName(column.Name)
			// An unknown type reads as dynamic.
			typ, _ := columnType(column.Type, value.Dynamic, nil)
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
			out.Add(table.Column{Name: name, Type: typ}, table.NewConcat(append(vectors, table.Slice{})))
		}
		if !spec.PackAll {
			return out, nil
		}
	}
	// The other columns go in one bag per row.
	var packs []table.Vector
	for _, p := range parts {
		packs = append(packs, packVector{t: p})
	}
	out.Add(table.Column{Name: "pack_", Type: value.Dynamic}, table.NewConcat(append(packs, table.Slice{})))
	return out, nil
}

// packVector packs each row's non-empty columns into a bag.
type packVector struct {
	t    *table.Table
	skip map[string]bool
}

func (p packVector) Len() int { return p.t.Rows }
func (p packVector) Get(i int) any {
	bag := value.Bag{}
	for k, c := range p.t.Columns {
		if p.skip[c.Name] {
			continue
		}
		v := p.t.Vectors[k].Get(i)
		if v == nil || v == "" {
			continue
		}
		bag[c.Name] = v
	}
	return bag
}
