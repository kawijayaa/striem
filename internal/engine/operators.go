package engine

import (
	"path"
	"sort"
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

func (x *executor) operator(t *table.Table, op *syntax.Operator, sc *scope) (*table.Table, error) {
	x.check()
	e := &env{x: x, scope: sc, t: t}
	switch op.Kind {
	case "where":
		return x.where(t, op, e)
	case "take":
		return x.take(t, op, e)
	case "sample":
		return x.sample(t, op, e)
	case "project":
		return x.project(t, op, e)
	case "project-away", "project-keep", "project-reorder":
		return x.selectColumns(t, op)
	case "project-rename":
		return x.projectRename(t, op)
	case "extend":
		return x.extend(t, op.Body.(syntax.ExpressionSpec).Expressions, e)
	case "serialize":
		return x.extend(t, op.Body.(syntax.ExpressionSpec).Expressions, e)
	case "distinct":
		return x.distinct(t, op, e)
	case "summarize":
		return x.summarize(t, op, e)
	case "sort":
		return x.sort(t, op.Body.(syntax.SortSpec).Expressions, e, -1)
	case "top":
		spec, ok := op.Body.(syntax.TopSpec)
		if !ok {
			return nil, errorAt(op, "expected top N by expression")
		}
		count, err := x.compile(spec.Count, e.with(nil))
		if err != nil {
			return nil, err
		}
		n, ok := toLong(count.eval(0))
		if !ok || n < 0 {
			return nil, errorAt(spec.Count, "top needs a non-negative count")
		}
		keys := spec.All
		if len(keys) == 0 {
			keys = []syntax.OrderedExpression{spec.By}
		}
		return x.sort(t, keys, e, int(n))
	case "count":
		return newTable([]table.Column{{Name: "Count", Type: value.Long}}, []table.Vector{table.Slice{int64(t.Rows)}}, 1), nil
	case "join":
		return x.join(t, op, sc, false)
	case "lookup":
		return x.join(t, op, sc, true)
	case "union":
		spec := op.Body.(syntax.UnionSpec)
		return x.union(t, &spec, op, sc)
	case "mv-expand":
		return x.mvExpand(t, op.Body.(syntax.MvExpandSpec), op, e)
	case "mv-apply":
		return x.mvApply(t, op.Body.(syntax.MvApplySpec), op, e)
	case "as":
		spec := op.Body.(syntax.AsSpec)
		sc.vars[spec.Name] = &binding{kind: bindTabular, cached: t}
		return t, nil
	case "parse", "parse-where":
		return x.parse(t, op, e)
	case "parse-kv":
		return x.parseKV(t, op, e)
	case "render":
		return x.renderOp(t, op)
	case "evaluate":
		return x.evaluate(t, op, e)
	case "make-series":
		return x.makeSeries(t, op, e)
	case "invoke":
		spec := op.Body.(syntax.ExpressionSpec)
		call, ok := spec.Expressions[0].(*syntax.CallExpression)
		if !ok {
			return nil, errorAt(op, "invoke needs a function call")
		}
		name, _ := callName(call)
		b := sc.lookup(name)
		if b == nil || b.kind != bindFunction {
			return nil, errorAt(call, "unknown function %s()", name)
		}
		return x.callUserTabular(call, b, sc, t)
	case "getschema":
		return getschema(t), nil
	case "search":
		spec, ok := op.Body.(syntax.SearchSpec)
		if !ok {
			return nil, errorAt(op, "search needs a predicate")
		}
		return x.searchTable(t, spec, op, e, "")
	case "top-nested":
		return x.topNested(t, op.Body.(syntax.TopNestedSpec), e)
	case "top-hitters":
		return x.topHitters(t, op.Body.(syntax.TopHittersSpec), e)
	case "partition":
		return x.partition(t, op.Body.(syntax.PartitionSpec), op, sc)
	case "scan":
		return x.scan(t, op.Body.(syntax.ScanSpec), op, e)
	case "sample-distinct":
		spec := op.Body.(syntax.SampleDistinctSpec)
		count, err := x.compile(spec.Count, e.with(nil))
		if err != nil {
			return nil, err
		}
		n, _ := toLong(count.eval(0))
		d, err := x.distinctOf(t, []syntax.Expression{spec.Column}, e)
		if err != nil {
			return nil, err
		}
		return limitTable(d, int(n)), nil
	case "project-by-names":
		return x.projectByNames(t, op, e)
	case "consume":
		return newTable(nil, nil, 0), nil
	}
	return nil, errorAt(op, "the %s operator is not supported", op.Kind)
}

func (x *executor) where(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec := op.Body.(syntax.ExpressionSpec)
	pred, err := x.compile(spec.Expressions[0], e)
	if err != nil {
		return nil, err
	}
	if pred.agg != nil {
		return nil, errorAt(op, "aggregations are only allowed in summarize")
	}
	if pred.typ != value.Bool && pred.typ != value.Dynamic {
		return nil, errorAt(spec.Expressions[0], "where needs a bool expression, not %s", pred.typ)
	}
	if pred.isConst {
		if truthy(pred.eval(0)) {
			return t, nil
		}
		return limitTable(t, 0), nil
	}
	keep := x.filterRows(t, spec.Expressions[0], e, pred)
	return table.SelectTable(t, keep), nil
}

// filterRows evaluates a predicate, using the term index for has and
// search terms when the table offers one.
func (x *executor) filterRows(t *table.Table, node syntax.Expression, e *env, pred *cexpr) []int32 {
	f := pred.eval
	candidates := x.indexCandidates(t, node, e)
	keep := make([]int32, 0, 64)
	if candidates != nil {
		for _, i := range candidates {
			x.check()
			if truthy(f(int(i))) {
				keep = append(keep, i)
			}
		}
		return keep
	}
	for i := 0; i < t.Rows; i++ {
		x.check()
		if truthy(f(i)) {
			keep = append(keep, int32(i))
		}
	}
	return keep
}

func limitTable(t *table.Table, n int) *table.Table {
	if n >= t.Rows {
		return t
	}
	if n < 0 {
		n = 0
	}
	out := &table.Table{Columns: t.Columns, Vectors: make([]table.Vector, len(t.Vectors)), Rows: n}
	for k, v := range t.Vectors {
		out.Vectors[k] = table.Range{Base: v, N: n}
	}
	return out
}

func (x *executor) take(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec := op.Body.(syntax.ExpressionSpec)
	c, err := x.compile(spec.Expressions[0], e.with(nil))
	if err != nil {
		return nil, err
	}
	n, ok := toLong(c.eval(0))
	if !ok || n < 0 {
		return nil, errorAt(op, "take needs a non-negative number")
	}
	return limitTable(t, int(min(n, int64(t.Rows)))), nil
}

func (x *executor) sample(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	spec := op.Body.(syntax.ExpressionSpec)
	c, err := x.compile(spec.Expressions[0], e.with(nil))
	if err != nil {
		return nil, err
	}
	n, ok := toLong(c.eval(0))
	if !ok || n < 0 {
		return nil, errorAt(op, "sample needs a non-negative number")
	}
	if int(n) >= t.Rows {
		return t, nil
	}
	// Reservoir sampling keeps input order.
	picked := make([]int32, n)
	for i := range picked {
		picked[i] = int32(i)
	}
	for i := int(n); i < t.Rows; i++ {
		x.check()
		if j := int(randUint64() % uint64(i+1)); j < int(n) {
			picked[j] = int32(i)
		}
	}
	sort.Slice(picked, func(a, b int) bool { return picked[a] < picked[b] })
	return table.SelectTable(t, picked), nil
}

// materialize evaluates an expression over all rows.
func (x *executor) materialize(c *cexpr, rows int) table.Vector {
	if c.isConst {
		return table.Const{Value: c.eval(0), N: rows}
	}
	x.charge(rows)
	out := make(table.Slice, rows)
	f := c.eval
	// Column references share stored values; computed values are new.
	computed := c.vector == nil
	for i := range out {
		x.check()
		out[i] = f(i)
		if computed {
			x.chargeValue(out[i])
		}
	}
	return out
}

// deferredShare is the share of the byte budget one computed column may
// take before it is computed on read instead of stored.
const deferredShare = 4

// materializeOrDefer stores a computed column, unless its values grow past
// a share of the byte budget: then a deterministic expression is left to
// be computed again on each read, which costs time but keeps memory flat
// for queries like extend s = tostring(RawData) | where s has "x".
func (x *executor) materializeOrDefer(c *cexpr, rows int) table.Vector {
	if c.isConst || c.vector != nil || c.volatile {
		return x.materialize(c, rows)
	}
	x.charge(rows)
	out := make(table.Slice, rows)
	f := c.eval
	limit := x.opts.MaxBytes / deferredShare
	var stored int64
	for i := range out {
		x.check()
		out[i] = f(i)
		n := payloadSize(out[i], 3)
		stored += int64(n)
		if stored > limit {
			// Give back what was charged for the stored values.
			x.bytes -= stored - int64(n)
			return deferred{n: rows, f: func(i int) any {
				v := f(i)
				x.pace(payloadSize(v, 0))
				return v
			}}
		}
		if n > 0 {
			x.chargeBytes(n)
		}
	}
	return out
}

// deferred is a column computed on each read.
type deferred struct {
	n int
	f evalFn
}

func (d deferred) Len() int      { return d.n }
func (d deferred) Get(i int) any { return d.f(i) }

// materializeTyped converts results to the declared type, so a column of
// type real never holds an int64.
func (x *executor) materializeTyped(c *cexpr, rows int) table.Vector {
	v := x.materializeOrDefer(c, rows)
	if c.typ == value.Real {
		if d, ok := v.(deferred); ok {
			f := d.f
			return deferred{n: d.n, f: func(i int) any {
				v := f(i)
				if n, ok := v.(int64); ok {
					return float64(n)
				}
				return v
			}}
		}
		if s, ok := v.(table.Slice); ok {
			for i, item := range s {
				if n, ok := item.(int64); ok {
					s[i] = float64(n)
				}
			}
		}
	}
	return v
}

// assignments compiles project/extend items into names and expressions.
type assignment struct {
	name  string
	names []string
	expr  *cexpr
	node  syntax.Expression
}

func (x *executor) assignments(items []syntax.Expression, e *env) ([]assignment, error) {
	var out []assignment
	for _, item := range items {
		before, start := x.volatiles, len(out)
		switch n := item.(type) {
		case *syntax.NamedExpression:
			c, err := x.compile(n.Value, e)
			if err != nil {
				return nil, err
			}
			out = append(out, assignment{name: unquoteName(n.Name), expr: c, node: n})
		case *syntax.CompoundNamedExpression:
			c, err := x.compile(n.Value, e)
			if err != nil {
				return nil, err
			}
			names := make([]string, len(n.Names))
			for k, name := range n.Names {
				names[k] = unquoteName(name)
			}
			if tuple := tupleNames(n.Value); tuple != nil {
				for k := range tuple {
					if k < len(names) {
						tuple[k] = names[k]
					}
					out = append(out, assignment{name: tuple[k], expr: tupleItem(c, k), node: n})
				}
				break
			}
			out = append(out, assignment{names: names, expr: c, node: n})
		case *syntax.ColumnPatternExpression:
			if e.t == nil {
				return nil, errorAt(n, "column patterns need input columns")
			}
			for _, k := range matchColumns(e.t, n.Pattern) {
				out = append(out, assignment{name: e.t.Columns[k].Name, expr: e.column(e.t.Columns[k].Name), node: n})
			}
		default:
			c, err := x.compile(item, e)
			if err != nil {
				return nil, err
			}
			tuple := tupleNames(item)
			for k, name := range tuple {
				out = append(out, assignment{name: name, expr: tupleItem(c, k), node: item})
			}
			if tuple == nil {
				out = append(out, assignment{name: c.name, expr: c, node: item})
			}
		}
		if x.volatiles != before {
			for k := start; k < len(out); k++ {
				out[k].expr.volatile = true
			}
		}
	}
	for _, a := range out {
		if a.expr.agg != nil {
			return nil, errorAt(a.node, "aggregations are only allowed in summarize")
		}
	}
	return out, nil
}

func matchColumns(t *table.Table, pattern string) []int {
	var out []int
	for k, c := range t.Columns {
		if ok, _ := path.Match(pattern, c.Name); ok {
			out = append(out, k)
		}
	}
	return out
}

// projectByNames keeps the columns named by strings, arrays of strings
// and * patterns, in order; names that match nothing are ignored.
func (x *executor) projectByNames(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	out := &table.Table{Rows: t.Rows}
	seen := map[int]bool{}
	for _, node := range op.Body.(syntax.ExpressionSpec).Expressions {
		c, err := x.compile(node, e.with(nil))
		if err != nil {
			return nil, err
		}
		names, ok := c.eval(0).([]any)
		if !ok {
			names = []any{c.eval(0)}
		}
		for _, name := range names {
			for _, k := range matchColumns(t, toStr(name)) {
				if !seen[k] {
					seen[k] = true
					out.Columns = append(out.Columns, t.Columns[k])
					out.Vectors = append(out.Vectors, t.Vectors[k])
				}
			}
		}
	}
	return out, nil
}

// columnNamesOf compiles column_names_of(T) to T's column names.
func (x *executor) columnNamesOf(n *syntax.CallExpression, e *env) (*cexpr, bool, error) {
	if len(n.Args) != 1 {
		return nil, true, errorAt(n, "column_names_of() takes 1 argument")
	}
	t, err := x.tabularArgument(n.Args[0], e.scope)
	if err != nil {
		return nil, true, err
	}
	names := make([]any, len(t.Columns))
	for k, c := range t.Columns {
		names[k] = c.Name
	}
	return constant(names, value.Dynamic), true, nil
}

func (x *executor) project(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	items, err := x.assignments(op.Body.(syntax.ExpressionSpec).Expressions, e)
	if err != nil {
		return nil, err
	}
	names := newNamer(nil)
	out := &table.Table{Rows: t.Rows}
	for _, a := range items {
		if a.names != nil {
			return nil, errorAt(a.node, "tuple assignment needs a function that returns several values")
		}
		name := a.name
		if name == "" {
			name = names.column()
		} else {
			name = names.unique(name)
		}
		var vector table.Vector
		if a.expr.column >= 0 && a.expr.typ == t.Columns[a.expr.column].Type && !a.expr.isConst && a.expr.agg == nil && isPlainColumn(a.expr, t) {
			vector = t.Vectors[a.expr.column]
		} else {
			vector = x.materializeTyped(a.expr, t.Rows)
		}
		out.Columns = append(out.Columns, table.Column{Name: name, Type: outputType(a.expr.typ)})
		out.Vectors = append(out.Vectors, vector)
	}
	return out, nil
}

func isPlainColumn(c *cexpr, t *table.Table) bool {
	return c.column >= 0 && c.column < len(t.Columns) && c.name == t.Columns[c.column].Name
}

func (x *executor) extend(t *table.Table, items []syntax.Expression, e *env) (*table.Table, error) {
	out := &table.Table{Rows: t.Rows, Columns: append([]table.Column(nil), t.Columns...), Vectors: append([]table.Vector(nil), t.Vectors...)}
	names := newNamer(t.Columns)
	// Each item sees the columns the earlier items added.
	for _, item := range items {
		inner := e.with(out)
		inner.packed = len(t.Columns)
		assigned, err := x.assignments([]syntax.Expression{item}, inner)
		if err != nil {
			return nil, err
		}
		next := &table.Table{Rows: out.Rows, Columns: append([]table.Column(nil), out.Columns...), Vectors: append([]table.Vector(nil), out.Vectors...)}
		for _, a := range assigned {
			if a.names != nil {
				return nil, errorAt(a.node, "tuple assignment needs a function that returns several values")
			}
			vector := x.materializeTyped(a.expr, t.Rows)
			name := a.name
			switch {
			case name == "":
				name = names.column()
			case !isAssignment(item) && next.Index(name) >= 0:
				name = names.unique(name)
			}
			if index := next.Index(name); index >= 0 {
				next.Columns[index] = table.Column{Name: name, Type: outputType(a.expr.typ)}
				next.Vectors[index] = vector
			} else {
				names.used[name] = true
				next.Columns = append(next.Columns, table.Column{Name: name, Type: outputType(a.expr.typ)})
				next.Vectors = append(next.Vectors, vector)
			}
		}
		out = next
	}
	return out, nil
}

func isAssignment(item syntax.Expression) bool {
	_, ok := item.(*syntax.NamedExpression)
	return ok
}

func (x *executor) selectColumns(t *table.Table, op *syntax.Operator) (*table.Table, error) {
	spec := op.Body.(syntax.ExpressionSpec)
	var selected []int
	seen := map[int]bool{}
	for _, item := range spec.Expressions {
		var matched []int
		switch n := item.(type) {
		case *syntax.ColumnPatternExpression:
			matched = matchColumns(t, n.Pattern)
			if n.Order != "" {
				sort.SliceStable(matched, func(a, b int) bool {
					less := strings.Compare(t.Columns[matched[a]].Name, t.Columns[matched[b]].Name) < 0
					if strings.HasSuffix(n.Order, "desc") {
						return strings.Compare(t.Columns[matched[a]].Name, t.Columns[matched[b]].Name) > 0
					}
					return less
				})
			}
		case *syntax.NameExpression:
			k := t.Index(unquoteName(n.Name))
			if k < 0 {
				return nil, errorAt(n, "unknown column '%s'", unquoteName(n.Name))
			}
			matched = []int{k}
		default:
			return nil, errorAt(item, "expected a column name or pattern")
		}
		for _, k := range matched {
			if !seen[k] {
				seen[k] = true
				selected = append(selected, k)
			}
		}
	}
	out := &table.Table{Rows: t.Rows}
	add := func(k int) {
		out.Columns = append(out.Columns, t.Columns[k])
		out.Vectors = append(out.Vectors, t.Vectors[k])
	}
	switch op.Kind {
	case "project-away":
		for k := range t.Columns {
			if !seen[k] {
				add(k)
			}
		}
	case "project-keep":
		for k := range t.Columns {
			if seen[k] {
				add(k)
			}
		}
	case "project-reorder":
		for _, k := range selected {
			add(k)
		}
		for k := range t.Columns {
			if !seen[k] {
				add(k)
			}
		}
	}
	return out, nil
}

func (x *executor) projectRename(t *table.Table, op *syntax.Operator) (*table.Table, error) {
	spec := op.Body.(syntax.ExpressionSpec)
	out := &table.Table{Rows: t.Rows, Columns: append([]table.Column(nil), t.Columns...), Vectors: t.Vectors}
	for _, item := range spec.Expressions {
		n, ok := item.(*syntax.NamedExpression)
		if !ok {
			return nil, errorAt(item, "project-rename needs NewName = ExistingName")
		}
		old, ok := n.Value.(*syntax.NameExpression)
		if !ok {
			return nil, errorAt(n.Value, "project-rename needs an existing column name")
		}
		k := t.Index(unquoteName(old.Name))
		if k < 0 {
			return nil, errorAt(old, "unknown column '%s'", unquoteName(old.Name))
		}
		out.Columns[k].Name = unquoteName(n.Name)
	}
	seen := map[string]bool{}
	for _, c := range out.Columns {
		if seen[c.Name] {
			return nil, errorAt(op, "project-rename would create two columns named %s", c.Name)
		}
		seen[c.Name] = true
	}
	return out, nil
}

func (x *executor) distinct(t *table.Table, op *syntax.Operator, e *env) (*table.Table, error) {
	return x.distinctOf(t, op.Body.(syntax.ExpressionSpec).Expressions, e)
}

func (x *executor) distinctOf(t *table.Table, items []syntax.Expression, e *env) (*table.Table, error) {
	var keys []assignment
	if len(items) == 1 {
		if _, star := items[0].(*syntax.StarExpression); star {
			for k, c := range t.Columns {
				keys = append(keys, assignment{name: c.Name, expr: e.column(t.Columns[k].Name)})
			}
		}
	}
	if keys == nil {
		var err error
		if keys, err = x.assignments(items, e); err != nil {
			return nil, err
		}
	}
	groups := x.group(t, keys)
	out := &table.Table{Rows: len(groups.first)}
	names := newNamer(nil)
	for k, a := range keys {
		name := a.name
		if name == "" {
			name = names.column()
		} else {
			name = names.unique(name)
		}
		out.Columns = append(out.Columns, table.Column{Name: name, Type: outputType(a.expr.typ)})
		out.Vectors = append(out.Vectors, groups.keys[k])
	}
	return out, nil
}

func getschema(t *table.Table) *table.Table {
	n := len(t.Columns)
	names, ordinals, types, csl := make(table.Slice, n), make(table.Slice, n), make(table.Slice, n), make(table.Slice, n)
	for k, c := range t.Columns {
		names[k], ordinals[k] = c.Name, int64(k)
		types[k], csl[k] = netType(c.Type), c.Type.String()
	}
	return newTable([]table.Column{
		{Name: "ColumnName", Type: value.String}, {Name: "ColumnOrdinal", Type: value.Long},
		{Name: "DataType", Type: value.String}, {Name: "ColumnType", Type: value.String},
	}, []table.Vector{names, ordinals, types, csl}, n)
}

func netType(t value.Type) string {
	switch t {
	case value.Bool:
		return "System.Boolean"
	case value.Int:
		return "System.Int32"
	case value.Long:
		return "System.Int64"
	case value.Real:
		return "System.Double"
	case value.String:
		return "System.String"
	case value.Datetime:
		return "System.DateTime"
	case value.Timespan:
		return "System.TimeSpan"
	case value.Guid:
		return "System.Guid"
	}
	return "System.Object"
}

func (x *executor) renderOp(t *table.Table, op *syntax.Operator) (*table.Table, error) {
	spec := op.Body.(syntax.RenderSpec)
	r := &Render{Visualization: spec.Visualization, Properties: map[string]string{}, Columns: map[string][]string{}}
	for _, p := range spec.Properties {
		var values []string
		for _, tokens := range p.Values {
			var b strings.Builder
			for _, token := range tokens {
				if token.Kind == syntax.StringToken {
					s, _ := syntax.DecodeString(token.Text)
					b.WriteString(s)
				} else {
					b.WriteString(token.Text)
				}
			}
			values = append(values, b.String())
		}
		if len(values) > 1 || p.Name == "xcolumn" || p.Name == "ycolumns" || p.Name == "series" {
			r.Columns[p.Name] = values
			continue
		}
		if len(values) == 1 {
			r.Properties[p.Name] = values[0]
		}
	}
	if len(r.Properties) == 0 {
		r.Properties = nil
	}
	if len(r.Columns) == 0 {
		r.Columns = nil
	}
	x.render = r
	return t, nil
}

func (x *executor) management(s *syntax.Source) (*table.Table, error) {
	cmd := s.Command
	if cmd == nil || (cmd.Kind != "show.tables" && cmd.Kind != "show.tables.details") {
		if cmd != nil && strings.HasPrefix(cmd.Kind, "show") && cmd.Table != "" {
			t, ok := x.catalog.Table(cmd.Table)
			if !ok {
				return nil, errorAt(s, "unknown table '%s'", cmd.Table)
			}
			return getschema(t), nil
		}
		return nil, errorAt(s, "only .show tables is supported")
	}
	var names table.Slice
	for _, name := range x.catalog.TableNames() {
		names = append(names, name)
	}
	n := len(names)
	return newTable([]table.Column{
		{Name: "TableName", Type: value.String}, {Name: "DatabaseName", Type: value.String},
		{Name: "Folder", Type: value.String}, {Name: "DocString", Type: value.String},
	}, []table.Vector{names, table.Const{Value: "striem", N: n}, table.Const{Value: "", N: n}, table.Const{Value: "", N: n}}, n), nil
}
