package syntax

// Script is a semicolon-delimited KQL statement list.
type Script struct {
	Source     string
	Tokens     []Token
	Statements []Statement
}

// Node is implemented by all syntax nodes.
type Node interface {
	NodeSpan() Span
}

// Statement is a top-level KQL statement.
type Statement interface {
	Node
	statementNode()
}

// ExpressionStatement evaluates a scalar or tabular expression.
type ExpressionStatement struct {
	Pipeline *Pipeline
	Span     Span
}

type FunctionParameter struct {
	Name     string
	Type     string
	Default  Expression
	Span     Span
	Columns  []ColumnDefinition
	Wildcard bool
}

// FunctionDefinition keeps the declaration's typed parameters and local scope.
type FunctionDefinition struct {
	Parameters []FunctionParameter
	Lets       []*LetStatement
	Result     Expression
	Pipeline   *Pipeline
	// View marks let V = view () { ... }, which table-less search and find
	// include.
	View bool
	Span Span
}

func (*ExpressionStatement) statementNode()   {}
func (s *ExpressionStatement) NodeSpan() Span { return s.Span }

// LetStatement binds a scalar, tabular expression, or function declaration.
type LetStatement struct {
	Name     string
	Value    Expression
	Pipeline *Pipeline
	Function *FunctionDefinition
	Raw      []Token
	Span     Span
}

func (*LetStatement) statementNode()   {}
func (s *LetStatement) NodeSpan() Span { return s.Span }

// ControlStatement represents a parsed query/session statement that does not
// directly produce a SQL relation: alias, declare, restrict, or set.
type ControlStatement struct {
	Kind string
	Raw  []Token
	Span Span
}

// PatternStatement is declare pattern Name [= (Params)[Path] { Entries }].
// A pattern without entries is declared empty.
type PatternStatement struct {
	Name    string
	Params  []string
	Path    string
	HasPath bool
	Entries []PatternEntry
	Span    Span
}

// PatternEntry maps argument values (and a path value) to a query.
type PatternEntry struct {
	Args []string
	Path string
	Body *Pipeline
	Span Span
}

func (*PatternStatement) statementNode()   {}
func (s *PatternStatement) NodeSpan() Span { return s.Span }

// SetStatement is set Option [= Value], a request option.
type SetStatement struct {
	Name  string
	Value Expression
	Span  Span
}

func (*SetStatement) statementNode()   {}
func (s *SetStatement) NodeSpan() Span { return s.Span }

// QueryParametersStatement declares request-supplied scalar values.
type QueryParametersStatement struct {
	Parameters []FunctionParameter
	Span       Span
}

func (*QueryParametersStatement) statementNode()   {}
func (s *QueryParametersStatement) NodeSpan() Span { return s.Span }

func (*ControlStatement) statementNode()   {}
func (s *ControlStatement) NodeSpan() Span { return s.Span }

// Pipeline consists of a source followed by zero or more tabular operators.
type Pipeline struct {
	Source    Source
	Operators []Operator
	Span      Span
}

func (p *Pipeline) NodeSpan() Span { return p.Span }

// Source is the left-most pipeline input. Kind is table, print, range,
// datatable, union, externaldata, inline_external_table, entity_group, management,
// or expression. Management command headers retain their own typed AST.
type Source struct {
	Command *ManagementCommand
	Union   *UnionSpec
	Search  *SearchSpec
	Find    *FindSpec
	Kind    string
	Name    string
	Expr    Expression
	Items   []Expression
	Columns []ColumnDefinition
	Rows    [][]Expression
	From    Expression
	To      Expression
	Step    Expression
	Raw     []Token
	Span    Span
}

type ColumnDefinition struct {
	Name string
	Type string
}

func (s Source) NodeSpan() Span { return s.Span }

// Operator is a tabular pipeline operator. Body is one of the typed specs
// below, or RawSpec for recognized syntax not yet semantically lowered.
type Operator struct {
	Kind string
	Body OperatorBody
	Raw  []Token
	Span Span
}

func (o Operator) NodeSpan() Span { return o.Span }

type OperatorBody interface {
	operatorBody()
}

type ExpressionSpec struct{ Expressions []Expression }
type SummarizeSpec struct {
	Aggregates []Expression
	By         []Expression
}
type OrderedExpression struct {
	Expression Expression
	Direction  string
	Nulls      string
}
type SortSpec struct{ Expressions []OrderedExpression }
type TopSpec struct {
	Count Expression
	By    OrderedExpression
	// All holds every sort key; By is the first.
	All []OrderedExpression
}
type JoinSpec struct {
	Kind       string
	Right      *Pipeline
	Conditions []Expression
	Condition  Expression
}
type UnionSpec struct {
	Kind   string
	Inputs []*Pipeline
	// IsFuzzy skips operands that reference missing tables.
	IsFuzzy bool
	// WithSource names a column holding each row's source table.
	WithSource string
}
type MvExpansion struct {
	Name       string
	Expression Expression
	Type       string
	Span       Span
}
type MvExpandSpec struct {
	Kind      string
	ItemIndex string
	Items     []MvExpansion
	Limit     Expression
	Legacy    bool
}
type MvApplySpec struct {
	ItemIndex string
	Items     []MvExpansion
	Limit     Expression
	Operators []Operator
}
type AsSpec struct {
	Name         string
	Materialized *bool
}
type SampleDistinctSpec struct {
	Count  Expression
	Column Expression
}

// SearchSpec contains the scalar term searched across the visible schema.
// PartitionSpec is partition [hint.strategy=S] by Column (SubQuery) or, for
// the legacy strategy, by Column { SubQueryWithSource }. Body applies to each
// partition's rows; WithSource marks a body with its own source, which sees
// Column as the partition's key value.
type PartitionSpec struct {
	Strategy   string
	Key        string
	Body       *Pipeline
	WithSource bool
}

func (PartitionSpec) operatorBody() {}

// ScanSpec is scan [with_match_id=Id] [declare (Col:type [= default], ...)]
// with (step Name [output=all|last|none]: Condition [=> Col = Value, ...]; ...).
type ScanSpec struct {
	MatchID  string
	Declares []ScanDeclare
	Steps    []ScanStep
}

type ScanDeclare struct {
	Name    string
	Type    string
	Default Expression
	Span    Span
}

type ScanStep struct {
	Name        string
	Output      string
	Condition   Expression
	Assignments []*NamedExpression
	Span        Span
}

func (ScanSpec) operatorBody() {}

// TopHittersSpec is top-hitters Count of Value [by Sum].
type TopHittersSpec struct {
	Count Expression
	Value Expression
	By    Expression
}

// TopNestedLevel is one [N] of Expr [with others = Const] by Aggregation
// [asc|desc] clause.
type TopNestedLevel struct {
	Count       Expression
	Value       Expression
	Others      Expression
	Aggregation Expression
	Ascending   bool
	Span        Span
}

type TopNestedSpec struct{ Levels []TopNestedLevel }

// ReduceSpec is reduce [kind = source] by By [with threshold, characters].
type ReduceSpec struct {
	Source     bool
	By         Expression
	Threshold  Expression
	Characters Expression
}

func (ReduceSpec) operatorBody()     {}
func (TopHittersSpec) operatorBody() {}
func (TopNestedSpec) operatorBody()  {}

// FindSpec is find [withsource=Column] [in (Tables)] where Predicate
// [project-smart | project Column[:Type], ... [, pack_all()]].
type FindSpec struct {
	WithSource string
	Tables     []string
	HasTables  bool
	Term       Expression
	Project    []FindColumn
	HasProject bool
	PackAll    bool
}

// FindColumn is one find project column, with an optional result type.
type FindColumn struct {
	Name string
	Type string
	Span Span
}

// SearchSpec is search [kind=CaseSensitivity] [in (Tables)] Predicate.
// Kind is "" or "case_sensitive"; Tables holds table names and * patterns
// when HasTables is set (only for a search that starts a query).
type SearchSpec struct {
	Kind      string
	Tables    []string
	HasTables bool
	Term      Expression
}
type RawSpec struct{ Tokens []Token }

func (ExpressionSpec) operatorBody()     {}
func (SummarizeSpec) operatorBody()      {}
func (SortSpec) operatorBody()           {}
func (TopSpec) operatorBody()            {}
func (JoinSpec) operatorBody()           {}
func (UnionSpec) operatorBody()          {}
func (MvExpandSpec) operatorBody()       {}
func (MvApplySpec) operatorBody()        {}
func (AsSpec) operatorBody()             {}
func (SampleDistinctSpec) operatorBody() {}
func (SearchSpec) operatorBody()         {}
func (RawSpec) operatorBody()            {}

// Expression is a scalar KQL expression.
type Expression interface {
	Node
	expressionNode()
}

// ColumnPatternExpression is only valid in column-selection operators.
type ColumnPatternExpression struct {
	Pattern string
	Order   string
	Span    Span
}

func (*ColumnPatternExpression) expressionNode()  {}
func (e *ColumnPatternExpression) NodeSpan() Span { return e.Span }

type NameExpression struct {
	Name string
	Span Span
}
type LiteralExpression struct {
	Parts []string // Original tokens for concatenated strings.
	Text  string
	Kind  TokenKind
	Span  Span
}
type StarExpression struct{ Span Span }
type UnaryExpression struct {
	Operator string
	Operand  Expression
	Span     Span
}
type BinaryExpression struct {
	Left     Expression
	Operator string
	Right    Expression
	Span     Span
}
type CallExpression struct {
	Function Expression
	Args     []Expression
	Span     Span
}
type IndexExpression struct {
	Value Expression
	Index Expression
	Span  Span
	// Path distinguishes a dot-bracket selector from direct indexing. A path
	// through a join's tuple scope selects a column, not a dynamic property.
	Path bool
}
type NamedExpression struct {
	Name  string
	Value Expression
	Span  Span
}

// CompoundNamedExpression assigns names to successive tuple output columns.
type CompoundNamedExpression struct {
	Names []string
	Value Expression
	Span  Span
}

type ListExpression struct {
	Items []Expression
	Span  Span
}
type DynamicExpression struct {
	Tokens []Token
	Span   Span
}

type PipelineExpression struct {
	Pipeline *Pipeline
	Span     Span
}

func (*PipelineExpression) expressionNode()  {}
func (e *PipelineExpression) NodeSpan() Span { return e.Span }

type RawExpression struct {
	Tokens []Token
	Span   Span
}

func (*NameExpression) expressionNode()          {}
func (*LiteralExpression) expressionNode()       {}
func (*StarExpression) expressionNode()          {}
func (*UnaryExpression) expressionNode()         {}
func (*BinaryExpression) expressionNode()        {}
func (*CallExpression) expressionNode()          {}
func (*IndexExpression) expressionNode()         {}
func (*CompoundNamedExpression) expressionNode() {}
func (*NamedExpression) expressionNode()         {}
func (*ListExpression) expressionNode()          {}
func (*RawExpression) expressionNode()           {}
func (*DynamicExpression) expressionNode()       {}

func (e *NameExpression) NodeSpan() Span          { return e.Span }
func (e *LiteralExpression) NodeSpan() Span       { return e.Span }
func (e *StarExpression) NodeSpan() Span          { return e.Span }
func (e *UnaryExpression) NodeSpan() Span         { return e.Span }
func (e *BinaryExpression) NodeSpan() Span        { return e.Span }
func (e *CallExpression) NodeSpan() Span          { return e.Span }
func (e *IndexExpression) NodeSpan() Span         { return e.Span }
func (e *CompoundNamedExpression) NodeSpan() Span { return e.Span }
func (e *NamedExpression) NodeSpan() Span         { return e.Span }
func (e *ListExpression) NodeSpan() Span          { return e.Span }
func (e *RawExpression) NodeSpan() Span           { return e.Span }
func (e *DynamicExpression) NodeSpan() Span       { return e.Span }
