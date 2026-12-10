package engine

import (
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// joinKey pairs a left and a right key expression.
type joinKey struct {
	left, right *cexpr
}

func (x *executor) joinKeys(conditions []syntax.Expression, left, right *table.Table, sc *scope) ([]joinKey, error) {
	var keys []joinKey
	le, re := &env{x: x, scope: sc, t: left}, &env{x: x, scope: sc, t: right}
	var visit func(c syntax.Expression) error
	visit = func(c syntax.Expression) error {
		switch n := c.(type) {
		case *syntax.NameExpression:
			name := unquoteName(n.Name)
			l, r := le.column(name), re.column(name)
			if l == nil || r == nil {
				return errorAt(n, "join key %s must exist on both sides", name)
			}
			keys = append(keys, joinKey{l, r})
			return nil
		case *syntax.BinaryExpression:
			op := strings.ToLower(n.Operator)
			if op == "and" {
				if err := visit(n.Left); err != nil {
					return err
				}
				return visit(n.Right)
			}
			if op != "==" {
				return errorAt(n, "join conditions compare $left and $right columns with ==")
			}
			lside, lname, lok := sideColumn(n.Left)
			rside, rname, rok := sideColumn(n.Right)
			if !lok || !rok || lside == rside {
				return errorAt(n, "join conditions compare $left.Column == $right.Column")
			}
			if lside == "right" {
				lname, rname = rname, lname
			}
			l, r := le.column(lname), re.column(rname)
			if l == nil {
				return errorAt(n.Left, "unknown column '%s' on the left side", lname)
			}
			if r == nil {
				return errorAt(n.Right, "unknown column '%s' on the right side", rname)
			}
			keys = append(keys, joinKey{l, r})
			return nil
		}
		return errorAt(c, "unsupported join condition")
	}
	for _, c := range conditions {
		if err := visit(c); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// sideColumn reads $left.Name or $right.Name.
func sideColumn(e syntax.Expression) (string, string, bool) {
	switch n := e.(type) {
	case *syntax.NameExpression:
		name := n.Name
		for _, side := range []string{"$left.", "$right."} {
			if strings.HasPrefix(strings.ToLower(name), side) {
				return strings.Trim(side, "$."), unquoteName(name[len(side):]), true
			}
		}
	case *syntax.IndexExpression:
		if base, ok := n.Value.(*syntax.NameExpression); ok {
			side := strings.ToLower(base.Name)
			if side == "$left" || side == "$right" {
				if l, ok := n.Index.(*syntax.LiteralExpression); ok {
					name, err := syntax.StringValue(l)
					if err == nil {
						return side[1:], name, true
					}
				}
			}
		}
	}
	return "", "", false
}

func rowKey(b []byte, keys []joinKey, right bool, i int) ([]byte, bool) {
	for _, k := range keys {
		e := k.left
		if right {
			e = k.right
		}
		v := e.eval(i)
		if v == nil {
			if e.typ != value.String {
				return b, false
			}
			v = ""
		}
		// Numbers compare across int and real; strings exactly.
		b = value.HashKey(b, v)
	}
	return b, true
}

func (x *executor) join(left *table.Table, op *syntax.Operator, sc *scope, lookup bool) (*table.Table, error) {
	spec := op.Body.(syntax.JoinSpec)
	if spec.Right == nil {
		return nil, errorAt(op, "join needs a right table")
	}
	right, err := x.pipeline(spec.Right, sc)
	if err != nil {
		return nil, err
	}
	if spec.Condition != nil {
		return nil, errorAt(spec.Condition, "join ... where is not supported; use on")
	}
	kind := strings.ToLower(spec.Kind)
	switch kind {
	case "anti", "leftantisemi":
		kind = "leftanti"
	case "rightantisemi":
		kind = "rightanti"
	case "":
		kind = "innerunique"
	}
	if lookup && kind != "leftouter" && kind != "inner" {
		return nil, errorAt(op, "lookup kind must be leftouter or inner")
	}
	switch kind {
	case "innerunique", "inner", "leftouter", "rightouter", "fullouter", "leftanti", "rightanti", "leftsemi", "rightsemi":
	default:
		return nil, errorAt(op, "unknown join kind %s", spec.Kind)
	}
	keys, err := x.joinKeys(spec.Conditions, left, right, sc)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errorAt(op, "join needs at least one key")
	}
	// Index the right side.
	index := map[string][]int32{}
	var key []byte
	for i := 0; i < right.Rows; i++ {
		x.check()
		var ok bool
		key, ok = rowKey(key[:0], keys, true, i)
		if !ok {
			continue
		}
		index[string(key)] = append(index[string(key)], int32(i))
	}
	x.charge(right.Rows)
	seenLeft := map[string]bool{}
	matchedRight := make([]bool, right.Rows)
	var leftRows, rightRows []int32
	emit := func(l, r int32) {
		leftRows = append(leftRows, l)
		rightRows = append(rightRows, r)
		if len(leftRows)%4096 == 0 {
			x.rowLimit(len(leftRows))
			x.charge(4096 * 2)
		}
	}
	for i := 0; i < left.Rows; i++ {
		x.check()
		var ok bool
		key, ok = rowKey(key[:0], keys, false, i)
		var matches []int32
		if ok {
			if kind == "innerunique" {
				if seenLeft[string(key)] {
					continue
				}
				seenLeft[string(key)] = true
			}
			matches = index[string(key)]
		}
		switch kind {
		case "leftanti":
			if len(matches) == 0 {
				emit(int32(i), -1)
			}
		case "leftsemi":
			if len(matches) > 0 {
				emit(int32(i), -1)
			}
		case "rightanti", "rightsemi":
			for _, r := range matches {
				matchedRight[r] = true
			}
		default:
			if lookup && len(matches) > 1 {
				matches = matches[:1]
			}
			for _, r := range matches {
				matchedRight[r] = true
				emit(int32(i), r)
			}
			if len(matches) == 0 && (kind == "leftouter" || kind == "fullouter") {
				emit(int32(i), -1)
			}
		}
	}
	switch kind {
	case "rightouter", "fullouter":
		for r := 0; r < right.Rows; r++ {
			if !matchedRight[r] {
				emit(-1, int32(r))
			}
		}
	case "rightanti", "rightsemi":
		for r := 0; r < right.Rows; r++ {
			if matchedRight[r] == (kind == "rightsemi") {
				emit(-1, int32(r))
			}
		}
	}
	x.rowLimit(len(leftRows))
	out := &table.Table{Rows: len(leftRows)}
	switch kind {
	case "leftanti", "leftsemi":
		return table.SelectTable(left, leftRows), nil
	case "rightanti", "rightsemi":
		return table.SelectTable(right, rightRows), nil
	}
	names := newNamer(nil)
	for k, c := range left.Columns {
		out.Columns = append(out.Columns, table.Column{Name: names.unique(c.Name), Type: c.Type})
		out.Vectors = append(out.Vectors, table.Select(left.Vectors[k], leftRows))
	}
	skip := map[int]bool{}
	if lookup {
		for _, k := range keys {
			if k.left.name == k.right.name {
				skip[k.right.column] = true
			}
		}
	}
	for k, c := range right.Columns {
		if skip[k] {
			continue
		}
		out.Columns = append(out.Columns, table.Column{Name: names.unique(c.Name), Type: c.Type})
		out.Vectors = append(out.Vectors, table.Select(right.Vectors[k], rightRows))
	}
	return out, nil
}

func (x *executor) union(first *table.Table, spec *syntax.UnionSpec, node syntax.Node, sc *scope) (*table.Table, error) {
	type input struct {
		name string
		t    *table.Table
	}
	var inputs []input
	if first != nil {
		inputs = append(inputs, input{name: "", t: first})
	}
	for _, p := range spec.Inputs {
		if p.Source.Kind == "table" && len(p.Operators) == 0 {
			name := unquoteName(p.Source.Name)
			if strings.ContainsAny(name, "*?") {
				for _, match := range x.matchTables(name, sc) {
					t, err := x.tableByName(match, p, sc)
					if err != nil {
						return nil, err
					}
					inputs = append(inputs, input{name: match, t: t})
				}
				continue
			}
			t, err := x.tableByName(name, p, sc)
			if err != nil {
				if spec.IsFuzzy {
					continue
				}
				return nil, err
			}
			inputs = append(inputs, input{name: name, t: t})
			continue
		}
		t, err := x.pipeline(p, sc)
		if err != nil {
			if spec.IsFuzzy {
				continue
			}
			return nil, err
		}
		name := ""
		if p.Source.Kind == "table" {
			name = unquoteName(p.Source.Name)
		}
		// A trailing "as T" names the input for withsource.
		for _, op := range p.Operators {
			if spec, ok := op.Body.(syntax.AsSpec); ok {
				name = unquoteName(spec.Name)
			}
		}
		inputs = append(inputs, input{name: name, t: t})
	}
	if len(inputs) == 0 {
		return nil, errorAt(node, "union has no tables")
	}
	tables := make([]*table.Table, len(inputs))
	names := make([]string, len(inputs))
	for k, in := range inputs {
		tables[k], names[k] = in.t, in.name
	}
	out := unionTables(tables, strings.ToLower(spec.Kind) == "inner")
	x.rowLimit(out.Rows)
	if spec.WithSource != "" {
		var parts []table.Vector
		for k, t := range tables {
			label := names[k]
			if label == "" {
				label = "union_arg" + strconv.Itoa(k)
			}
			parts = append(parts, table.Const{Value: label, N: t.Rows})
		}
		out.Columns = append([]table.Column{{Name: unquoteName(spec.WithSource), Type: value.String}}, out.Columns...)
		out.Vectors = append([]table.Vector{table.NewConcat(parts)}, out.Vectors...)
	}
	return out, nil
}

// unionTables concatenates tables. Columns match by name; a name with two
// types becomes one column per type, suffixed with the type.
func unionTables(tables []*table.Table, inner bool) *table.Table {
	var order []table.Column
	typesByName := map[string][]value.Type{}
	present := map[string]int{}
	for _, t := range tables {
		seen := map[string]bool{}
		for _, c := range t.Columns {
			known := false
			for _, typ := range typesByName[c.Name] {
				if typ == c.Type {
					known = true
				}
			}
			if !known {
				typesByName[c.Name] = append(typesByName[c.Name], c.Type)
				order = append(order, c)
			}
			if !seen[c.Name] {
				present[c.Name]++
				seen[c.Name] = true
			}
		}
	}
	out := &table.Table{}
	for _, t := range tables {
		out.Rows += t.Rows
	}
	taken := map[string]bool{}
	for _, c := range order {
		if inner && present[c.Name] != len(tables) {
			continue
		}
		name := c.Name
		if len(typesByName[c.Name]) > 1 {
			// A typed name that is already a column name gets a number,
			// as x_long1 beside a real x_long.
			name = c.Name + "_" + c.Type.String()
			for k := 1; typesByName[name] != nil || taken[name]; k++ {
				name = c.Name + "_" + c.Type.String() + strconv.Itoa(k)
			}
			taken[name] = true
		}
		var parts []table.Vector
		for _, t := range tables {
			k := t.Index(c.Name)
			if k >= 0 && t.Columns[k].Type == c.Type {
				parts = append(parts, t.Vectors[k])
			} else {
				parts = append(parts, table.Const{N: t.Rows})
			}
		}
		out.Columns = append(out.Columns, table.Column{Name: name, Type: c.Type})
		out.Vectors = append(out.Vectors, table.NewConcat(parts))
	}
	return out
}
