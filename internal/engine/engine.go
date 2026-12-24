// Package engine evaluates KQL directly over columnar tables.
package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// Catalog lists the tables a query can read.
type Catalog interface {
	// Table returns the named table.
	Table(name string) (*table.Table, bool)
	// TableNames lists the tables in display order.
	TableNames() []string
}

// TimeRange limits catalog tables to TimeGenerated in [Start, End).
type TimeRange struct {
	Start, End value.DatetimeValue
}

// Options configure one run.
type Options struct {
	Now       time.Time
	TimeRange *TimeRange
	// MaxCells bounds the values a query may materialize at once.
	MaxCells int64
	// MaxRows bounds intermediate row counts produced by expanding
	// operators, such as joins and mv-expand.
	MaxRows int
	// MaxBytes bounds the bytes of strings and dynamic values a query
	// computes and keeps, which cells alone do not measure.
	MaxBytes int64
	// ResultRows, when positive, makes Run read at most that many rows of
	// the result into Result.Rows.
	ResultRows int
	// ResultBytes, when positive, stops reading result rows once their
	// strings pass it. The row that passes it is included, so the caller
	// sees that the result is cut.
	ResultBytes int64
	// Stream, when set, is given the result and returns what takes each of
	// its rows, in place of Result.Rows. A row is valid until the next.
	Stream func(*table.Table) (func(row []any) error, error)
}

// Defaults for Options.
const (
	DefaultMaxCells = 50_000_000
	DefaultMaxRows  = 20_000_000
	DefaultMaxBytes = 512 << 20
)

// Result is a query's output.
type Result struct {
	Table  *table.Table
	Render *Render
	// Rows holds the first Options.ResultRows rows, read while the query's
	// limits still apply, when ResultRows is set.
	Rows [][]any
	// Truncated reports that the table has more rows than Rows.
	Truncated bool
}

// Render is a render operator's visualization and properties.
type Render struct {
	Visualization string              `json:"visualization"`
	Properties    map[string]string   `json:"properties,omitempty"`
	Columns       map[string][]string `json:"columns,omitempty"`
}

// Error is a query error with its position.
type Error struct {
	Message string
	Span    syntax.Span
}

func (e *Error) Error() string { return e.Message }

func errorAt(node syntax.Node, format string, args ...any) *Error {
	var span syntax.Span
	if node != nil {
		span = node.NodeSpan()
	}
	return &Error{Message: fmt.Sprintf(format, args...), Span: span}
}

// ErrBudget reports a query that needed more memory than allowed.
var ErrBudget = errors.New("query needs more memory than the server allows; filter earlier, or add take or summarize")

type executor struct {
	ctx     context.Context
	catalog Catalog
	opts    Options
	now     value.DatetimeValue
	cells   int64
	bytes   int64
	// unchecked counts bytes charged since the context was last checked,
	// so building large values cannot outrun cancellation.
	unchecked int64
	// volatiles counts compiled calls of volatile or stateful functions.
	volatiles int
	render    *Render
	checks    int
	depth     int
	tables    map[string]*table.Table // time-range filtered catalog tables
	// settings holds the values of set statements, by lowercase name.
	settings map[string]any
}

// Run parses and evaluates a query.
func Run(ctx context.Context, catalog Catalog, query string, opts Options) (result *Result, err error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.MaxCells <= 0 {
		opts.MaxCells = DefaultMaxCells
	}
	if opts.MaxRows <= 0 {
		opts.MaxRows = DefaultMaxRows
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	script, errs := syntax.Parse(query)
	if len(errs) > 0 {
		return nil, &Error{Message: parseMessage(errs[0]), Span: errs[0].Span}
	}
	x := &executor{ctx: ctx, catalog: catalog, opts: opts, now: value.FromTime(opts.Now), tables: map[string]*table.Table{}, settings: map[string]any{}}
	defer func() {
		if recovered := recover(); recovered != nil {
			if e, ok := recovered.(stopError); ok {
				result, err = nil, e.err
				return
			}
			result, err = nil, fmt.Errorf("internal error: %v", recovered)
		}
	}()
	sc := newScope(nil)
	var last *table.Table
	for _, statement := range script.Statements {
		switch s := statement.(type) {
		case *syntax.LetStatement:
			if err := x.bindLet(s, sc); err != nil {
				return nil, err
			}
		case *syntax.ExpressionStatement:
			t, err := x.pipeline(s.Pipeline, sc)
			if err != nil {
				return nil, err
			}
			last = t
		case *syntax.SetStatement:
			// Request options tune Kusto's execution; only bin_auto's
			// change results here.
			// Values such as hotcache are names, not expressions.
			if s.Value != nil {
				if c, err := x.compile(s.Value, &env{x: x, scope: sc}); err == nil && c.isConst {
					x.settings[strings.ToLower(s.Name)] = c.eval(0)
				}
			}
		case *syntax.ControlStatement:
			return nil, errorAt(s, "%s statements are not supported", s.Kind)
		}
	}
	if last == nil {
		return nil, &Error{Message: "query has no tabular expression to run"}
	}
	result = &Result{Table: last, Render: x.render}
	if opts.Stream != nil {
		return result, x.stream(last)
	}
	if opts.ResultRows > 0 {
		n := min(last.Rows, opts.ResultRows)
		result.Truncated = last.Rows > n
		result.Rows = make([][]any, n)
		x.charge(n * len(last.Columns))
		var read int64
		for i := range n {
			if opts.ResultBytes > 0 && read > opts.ResultBytes {
				result.Rows, result.Truncated = result.Rows[:i], true
				break
			}
			x.checkNow()
			row := make([]any, len(last.Vectors))
			for c, v := range last.Vectors {
				row[c] = v.Get(i)
				// Columns computed on read build their values here.
				x.chargeValue(row[c])
				read += int64(textSize(row[c]))
				if row[c] == nil && last.Columns[c].Type == value.String {
					// Strings are never null in KQL.
					row[c] = ""
				}
			}
			result.Rows[i] = row
		}
	}
	return result, nil
}

// stream hands t's rows to Options.Stream. They are not kept, so they do not
// count against the query's memory.
func (x *executor) stream(t *table.Table) error {
	take, err := x.opts.Stream(t)
	if err != nil {
		return err
	}
	row := make([]any, len(t.Vectors))
	for i := range t.Rows {
		x.checkNow()
		for c, v := range t.Vectors {
			row[c] = v.Get(i)
			if row[c] == nil && t.Columns[c].Type == value.String {
				row[c] = ""
			}
		}
		if err := take(row); err != nil {
			return err
		}
	}
	return nil
}

func parseMessage(e syntax.ParseError) string {
	message := e.Message
	if message == "" {
		message = "syntax error"
	}
	return message
}

// stopError carries a limit or cancellation out of deeply nested
// evaluation.
type stopError struct{ err error }

// check stops the query when its context ends. It is cheap enough to call
// per row.
func (x *executor) check() {
	x.checks++
	if x.checks&63 == 0 {
		x.checkNow()
	}
}

// checkNow is check without the counter, for steps that can each be slow.
func (x *executor) checkNow() {
	if err := x.ctx.Err(); err != nil {
		panic(stopError{err})
	}
}

// cellBytes is what a materialized value takes: an interface and the
// number or string header it points to.
const cellBytes = 24

// charge accounts for materialized values. They count against the byte
// budget too, so a query cannot use both budgets in full.
func (x *executor) charge(cells int) {
	x.cells += int64(cells)
	if x.cells > x.opts.MaxCells {
		panic(stopError{ErrBudget})
	}
	x.chargeBytes(cells * cellBytes)
}

// chargeBytes accounts for computed bytes, checking the context every
// few megabytes.
func (x *executor) chargeBytes(n int) {
	x.bytes += int64(n)
	if x.bytes > x.opts.MaxBytes {
		panic(stopError{ErrBudget})
	}
	x.pace(n)
}

// pace checks the context after every few megabytes computed, so building
// large values cannot outrun cancellation.
func (x *executor) pace(n int) {
	x.unchecked += int64(n)
	if x.unchecked > 8<<20 {
		x.unchecked = 0
		if err := x.ctx.Err(); err != nil {
			panic(stopError{err})
		}
	}
}

// chargeValue accounts for a computed value's payload.
func (x *executor) chargeValue(v any) {
	if n := payloadSize(v, 3); n > 0 {
		x.chargeBytes(n)
	}
}

// payloadSize estimates the heap bytes of a value beyond its cell,
// looking depth levels into dynamic values.
func payloadSize(v any, depth int) int {
	switch v := v.(type) {
	case string:
		return len(v)
	case value.Bag:
		n := 48 * len(v)
		if depth > 0 {
			for k, item := range v {
				n += len(k) + payloadSize(item, depth-1)
			}
		}
		return n
	case []any:
		n := 16 * len(v)
		if depth > 0 {
			for _, item := range v {
				n += payloadSize(item, depth-1)
			}
		}
		return n
	}
	return 0
}

// textSize is the bytes of v's text when v is a string; an encoded result
// is never smaller.
func textSize(v any) int {
	s, _ := v.(string)
	return len(s)
}

// maxValueDepth bounds how deeply computed dynamic values nest. Encoding,
// hashing and comparing them recurse, and Go cannot recover from an
// exhausted stack.
const maxValueDepth = 256

// deeper reports whether v nests more than limit levels.
func deeper(v any, limit int) bool {
	switch v := v.(type) {
	case value.Bag:
		if limit == 0 {
			return true
		}
		for _, item := range v {
			if deeper(item, limit-1) {
				return true
			}
		}
	case []any:
		if limit == 0 {
			return true
		}
		for _, item := range v {
			if deeper(item, limit-1) {
				return true
			}
		}
	}
	return false
}

func (x *executor) rowLimit(rows int) {
	if rows > x.opts.MaxRows {
		panic(stopError{fmt.Errorf("query produced more than %d intermediate rows; filter earlier, or add take or summarize", x.opts.MaxRows)})
	}
}

// scope holds let bindings. Names are case-sensitive.
type scope struct {
	parent *scope
	vars   map[string]*binding
}

type bindingKind uint8

const (
	bindScalar bindingKind = iota
	bindTabular
	bindFunction
	bindExpr
)

type binding struct {
	kind     bindingKind
	value    any
	typ      value.Type
	pipeline *syntax.Pipeline
	function *syntax.FunctionDefinition
	defined  *scope
	cached   *table.Table
	expr     *cexpr
	tabular  *table.Table // a tabular function argument
	busy     bool
}

func newScope(parent *scope) *scope { return &scope{parent: parent, vars: map[string]*binding{}} }

func (s *scope) lookup(name string) *binding {
	for current := s; current != nil; current = current.parent {
		if b, ok := current.vars[name]; ok {
			return b
		}
	}
	return nil
}

func (x *executor) bindLet(s *syntax.LetStatement, sc *scope) error {
	name := unquoteName(s.Name)
	bind := func(b *binding) error {
		sc.vars[name] = b
		return nil
	}
	tabular := func(p *syntax.Pipeline) error {
		return bind(&binding{kind: bindTabular, pipeline: p, defined: sc})
	}
	tableNamed := func(n *syntax.NameExpression) error {
		return tabular(&syntax.Pipeline{Source: syntax.Source{Kind: "table", Name: n.Name, Span: n.Span}, Span: n.Span})
	}
	switch {
	case s.Function != nil:
		return bind(&binding{kind: bindFunction, function: s.Function, defined: sc})
	case s.Pipeline != nil:
		return tabular(s.Pipeline)
	}
	if p, ok := s.Value.(*syntax.PipelineExpression); ok {
		return tabular(p.Pipeline)
	}
	// materialize(T) binds a table.
	if call, ok := s.Value.(*syntax.CallExpression); ok && isName(call.Function, "materialize") && len(call.Args) == 1 {
		if p, ok := call.Args[0].(*syntax.PipelineExpression); ok {
			return tabular(p.Pipeline)
		}
		if n, ok := call.Args[0].(*syntax.NameExpression); ok {
			return tableNamed(n)
		}
	}
	// A bare table name binds the table.
	if n, ok := s.Value.(*syntax.NameExpression); ok {
		if b := sc.lookup(unquoteName(n.Name)); b != nil {
			if b.kind == bindTabular {
				return bind(b)
			}
		} else if _, found := x.catalogTable(unquoteName(n.Name)); found {
			return tableNamed(n)
		}
	}
	e, err := x.compile(s.Value, &env{x: x, scope: sc})
	if err != nil {
		return err
	}
	if e.agg != nil {
		return errorAt(s.Value, "aggregation functions are only allowed in summarize")
	}
	return bind(&binding{kind: bindScalar, value: e.eval(0), typ: e.typ})
}

// catalogTable returns a catalog table limited to the time range.
func (x *executor) catalogTable(name string) (*table.Table, bool) {
	if t, ok := x.tables[name]; ok {
		return t, true
	}
	t, ok := x.catalog.Table(name)
	if !ok {
		return nil, false
	}
	if r := x.opts.TimeRange; r != nil {
		if index := t.Index("TimeGenerated"); index >= 0 {
			vector := t.Vectors[index]
			var keep []int32
			for i := 0; i < t.Rows; i++ {
				x.check()
				if d, ok := vector.Get(i).(value.DatetimeValue); ok && d >= r.Start && d < r.End {
					keep = append(keep, int32(i))
				}
			}
			t = table.SelectTable(t, keep)
		}
	}
	x.tables[name] = t
	return t, true
}

// tabularBinding evaluates a let-bound table once per query.
func (x *executor) tabularBinding(b *binding, node syntax.Node) (*table.Table, error) {
	if b.tabular != nil {
		return b.tabular, nil
	}
	if b.cached != nil {
		return b.cached, nil
	}
	if b.busy {
		return nil, errorAt(node, "a let statement cannot refer to itself")
	}
	b.busy = true
	defer func() { b.busy = false }()
	t, err := x.pipeline(b.pipeline, b.defined)
	if err != nil {
		return nil, err
	}
	b.cached = t
	return t, nil
}

func isName(e syntax.Expression, name string) bool {
	n, ok := e.(*syntax.NameExpression)
	return ok && strings.EqualFold(n.Name, name)
}

// unquoteName decodes a bracketed name such as ['a b'], which the parser
// keeps quoted.
func unquoteName(name string) string {
	if len(name) >= 2 && (name[0] == '\'' || name[0] == '"' || ((name[0] == '@' || name[0] == 'h' || name[0] == 'H') && len(name) > 2 && (name[1] == '\'' || name[1] == '"'))) {
		if decoded, err := syntax.DecodeString(name); err == nil {
			return decoded
		}
	}
	return name
}

func newTable(columns []table.Column, vectors []table.Vector, rows int) *table.Table {
	return &table.Table{Columns: columns, Vectors: vectors, Rows: rows}
}

// cloneTable copies t's column lists, so columns can be added or replaced.
func cloneTable(t *table.Table) *table.Table {
	return &table.Table{Columns: slices.Clone(t.Columns), Vectors: slices.Clone(t.Vectors), Rows: t.Rows}
}

// iota32 lists the indexes 0 to n-1.
func iota32(n int) []int32 {
	out := make([]int32, n)
	for i := range out {
		out[i] = int32(i)
	}
	return out
}

// sliceOf collects f(0) to f(n-1).
func sliceOf(n int, f func(i int) any) table.Slice {
	out := make(table.Slice, n)
	for i := range out {
		out[i] = f(i)
	}
	return out
}

// orEmpty returns s, or an empty slice for nil, as columns need.
func orEmpty(s table.Slice) table.Slice {
	if s == nil {
		return table.Slice{}
	}
	return s
}
