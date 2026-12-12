package syntax

import (
	"fmt"
	"strings"
)

// ParseError is a stable syntax diagnostic.
type ParseError struct {
	Code    string
	Message string
	Span    Span
}

func (e ParseError) Error() string {
	return fmt.Sprintf("%s: %s at %s", e.Code, e.Message, e.Span)
}

// fail returns a single parse error.
func fail(code, message string, span Span) []ParseError {
	return []ParseError{{Code: code, Message: message, Span: span}}
}

// diagnostics collects the errors of several sub-parses in order.
type diagnostics []ParseError

func (d *diagnostics) add(code, message string, span Span) {
	*d = append(*d, ParseError{Code: code, Message: message, Span: span})
}

// fail returns the collected errors followed by one final error, so the
// first error a parse meets stays first.
func (d diagnostics) fail(code, message string, span Span) []ParseError {
	return append(d, ParseError{Code: code, Message: message, Span: span})
}

func (d *diagnostics) expr(tokens []Token) Expression {
	expr, errs := parseExpressionTokens(tokens)
	*d = append(*d, errs...)
	return expr
}

func (d *diagnostics) list(tokens []Token) []Expression {
	exprs, errs := parseExpressionList(tokens)
	*d = append(*d, errs...)
	return exprs
}

func (d *diagnostics) pipeline(tokens []Token) *Pipeline {
	pipeline, errs := parsePipeline(tokens)
	*d = append(*d, errs...)
	return pipeline
}

// operatorParser parses the tokens after an operator keyword into its body.
type operatorParser func(op Operator, tokens []Token) (OperatorBody, []ParseError)

// queryOperators holds every pipe operator keyword. Its parser is looked up
// by canonical kind; a nil parser keeps the body as RawSpec.
var queryOperators map[string]operatorParser

var operatorAliases = map[string]string{"filter": "where", "limit": "take", "mvexpand": "mv-expand", "mvapply": "mv-apply"}

func init() {
	queryOperators = map[string]operatorParser{
		"where": parseSingleExpression, "take": parseSingleExpression, "sample": parseSingleExpression,
		"project": parseExpressionOperator, "project-by-names": parseExpressionOperator,
		"project-rename": parseExpressionOperator, "extend": parseExpressionOperator,
		"distinct": parseExpressionOperator, "serialize": parseExpressionOperator,
		"project-away": parseColumnSelection, "project-keep": parseColumnSelection, "project-reorder": parseColumnSelection,
		"as": parseAs, "evaluate": parseEvaluate, "invoke": parseInvoke, "join": parseJoin,
		"lookup": parseJoin, "make-series": parseMakeSeries, "mv-apply": parseMvApply, "mv-expand": parseMvExpand,
		"parse": parseParseOperator, "parse-kv": parseParseKV, "parse-where": parseParseOperator,
		"partition": parsePartition, "render": parseRender, "sample-distinct": parseSampleDistinct,
		"scan": parseScan, "search": parseSearchOperator, "sort": parseSort, "summarize": parseSummarize,
		"top": parseTop, "top-hitters": parseTopHitters, "top-nested": parseTopNested, "union": parseUnion,
		// Aliases and operators whose body stays raw.
		"filter": nil, "limit": nil, "mvapply": nil, "mvexpand": nil, "order": nil,
		"assert-schema": nil, "consume": nil, "count": nil, "facet": nil, "find": nil, "fork": nil,
		"getschema": nil, "graph-mark-components": nil, "graph-match": nil, "graph-shortest-paths": nil,
		"graph-to-table": nil, "graph-where-edges": nil, "graph-where-nodes": nil, "macro-expand": nil,
		"make-graph": nil, "reduce": nil, "__executeandcache": nil, "__partitionby": nil,
	}
}

var sourceKeywords = map[string]string{
	"datatable": "datatable", "externaldata": "externaldata",
	"external_data": "externaldata", "inline_external_table": "inline_external_table",
	"inline-external-table": "inline_external_table", "print": "print",
	"range": "range", "entity_group": "entity_group", "union": "union",
	"__contextual_datatable":    "contextual_datatable",
	"materialized-view-combine": "materialized_view_combine",
}

// Parse lexes and parses a KQL script.
func Parse(source string) (*Script, []ParseError) {
	tokens, lexErrors := Lex(source)
	errs := make([]ParseError, 0, len(lexErrors))
	for _, err := range lexErrors {
		errs = append(errs, ParseError{Code: "KQLP0001", Message: err.Message, Span: err.Span})
	}

	content := tokens[:len(tokens)-1]
	script := &Script{Source: source, Tokens: tokens}
	for _, part := range splitTopLevel(content, ";") {
		if len(part) == 0 {
			continue
		}
		statement, statementErrs := parseStatement(part)
		for _, e := range statementErrs {
			// The lexer already reported invalid characters.
			if !invalidAt(tokens, e.Span.Offset) {
				errs = append(errs, e)
			}
		}
		if statement != nil {
			script.Statements = append(script.Statements, statement)
		}
	}
	if len(script.Statements) == 0 && len(content) == 0 {
		errs = append(errs, ParseError{Code: "KQLP0002", Message: "query is empty", Span: tokens[len(tokens)-1].Span})
	}
	return script, errs
}

func parseStatement(tokens []Token) (Statement, []ParseError) {
	span := tokensSpan(tokens)
	first := lower(tokens[0])
	switch first {
	case "let":
		return parseLet(tokens)
	case "set":
		return parseSet(tokens)
	case "alias", "declare", "restrict":
		// declare pattern and declare query_parameters are not run, so
		// the kind keeps the second word for the engine's error.
		if first == "declare" && len(tokens) > 1 {
			first += " " + lower(tokens[1])
		}
		return &ControlStatement{Kind: first, Span: span}, nil
	default:
		pipeline, errs := parsePipeline(tokens)
		return &ExpressionStatement{Pipeline: pipeline, Span: span}, errs
	}
}

// parseSet parses set Option [= Value]; an option without a value is true.
func parseSet(tokens []Token) (Statement, []ParseError) {
	statement := &SetStatement{Span: tokensSpan(tokens)}
	if len(tokens) < 2 || tokens[1].Kind != IdentifierToken {
		return statement, fail("KQLP0103", "set requires an option name", statement.Span)
	}
	statement.Name = tokens[1].Text
	switch {
	case len(tokens) == 2:
		statement.Value = &LiteralExpression{Text: "true", Kind: IdentifierToken, Span: tokens[1].Span}
	case tokens[2].Text == "=" && len(tokens) > 3:
		value, errs := parseExpressionTokens(tokens[3:])
		statement.Value = value
		return statement, errs
	default:
		return statement, fail("KQLP0103", "set requires Option = Value", statement.Span)
	}
	return statement, nil
}

func parseLet(tokens []Token) (Statement, []ParseError) {
	statement := &LetStatement{Span: tokensSpan(tokens)}
	equal := topLevelToken(tokens, "=")
	if equal < 2 {
		return statement, fail("KQLP0101", "expected 'let name = expression'", statement.Span)
	}
	name, valid := declarationName(tokens[1:equal])
	if !valid {
		return statement, fail("KQLP0101", "let requires an identifier declaration", tokensSpan(tokens[1:equal]))
	}
	statement.Name = name
	if tokens[1].Text == "[" {
		statement.Name, _ = DecodeString(name)
	}
	value := trimParentheses(tokens[equal+1:])
	if len(value) == 0 {
		return statement, fail("KQLP0102", "let requires a value", tokens[equal].Span)
	}
	// let V = view () { ... } declares a parameterless view function.
	view := false
	if len(value) > 1 && lower(value[0]) == "view" && value[1].Text == "(" {
		value, view = value[1:], true
	}
	if value[0].Text == "(" {
		close := matchingClose(value, 0)
		if close >= 0 && close+1 < len(value) && value[close+1].Text == "{" {
			function, errs := parseFunctionDefinition(value, close)
			function.View = view
			statement.Function = function
			return statement, errs
		}
	}
	var d diagnostics
	if isTabular(value) {
		statement.Pipeline = d.pipeline(value)
	} else {
		statement.Value = d.expr(value)
	}
	return statement, d
}

func parsePipeline(tokens []Token) (*Pipeline, []ParseError) {
	pipeline := &Pipeline{Span: tokensSpan(tokens)}
	tokens, errs := flattenPipelineParentheses(tokens)
	if len(errs) > 0 {
		return pipeline, errs
	}
	parts := splitTopLevel(tokens, "|")
	if len(parts[0]) == 0 {
		return pipeline, fail("KQLP0201", "missing pipeline source", pipeline.Span)
	}

	pipeline.Source, errs = parseSource(parts[0])
	// next is the index of the pipe before each part, to point errors at it.
	next := len(parts[0])
	for _, part := range parts[1:] {
		pipe := tokens[next]
		next += 1 + len(part)
		if len(part) == 0 {
			errs = append(errs, ParseError{Code: "KQLP0202", Message: "missing query operator after pipe", Span: pipe.Span})
			continue
		}
		op, opErrs := parseOperator(part)
		errs = append(errs, opErrs...)
		pipeline.Operators = append(pipeline.Operators, op)
	}
	return pipeline, errs
}

// Parentheses around the initial tabular expression only group its operators;
// their order is unchanged when the wrappers are removed. Find all leading
// wrappers in one pass, avoiding recursion and repeated scans for deeply nested
// pipelines. Parentheses inside scalar expressions and operator bodies remain.
func flattenPipelineParentheses(tokens []Token) ([]Token, []ParseError) {
	prefix := 0
	for prefix < len(tokens) && tokens[prefix].Text == "(" {
		prefix++
	}
	if prefix == 0 {
		return tokens, nil
	}
	closes := make([]bool, len(tokens))
	var stack []int
	for i, token := range tokens {
		switch token.Text {
		case "(", "[", "{":
			stack = append(stack, i)
		case ")", "]", "}":
			if len(stack) == 0 {
				return tokens, fail("KQLP0203", "unexpected closing delimiter", token.Span)
			}
			open := stack[len(stack)-1]
			if closers[tokens[open].Text] != token.Text {
				return tokens, fail("KQLP0203", "mismatched closing delimiter", token.Span)
			}
			stack = stack[:len(stack)-1]
			if open < prefix {
				// A grouped scalar with a suffix (accessor/arithmetic/etc.) must
				// keep its parentheses for normal expression parsing.
				if i+1 < len(tokens) && tokens[i+1].Text != "|" && tokens[i+1].Text != ")" {
					return tokens, nil
				}
				closes[i] = true
			}
		}
	}
	if len(stack) > 0 {
		return tokens, fail("KQLP0203", "unterminated parenthesized pipeline", tokens[stack[0]].Span)
	}
	flat := make([]Token, 0, len(tokens)-2*prefix)
	for i := prefix; i < len(tokens); i++ {
		if !closes[i] {
			flat = append(flat, tokens[i])
		}
	}
	return flat, nil
}

func parseSource(tokens []Token) (Source, []ParseError) {
	source := Source{Kind: "expression", Span: tokensSpan(tokens)}
	keyword := lower(tokens[0])
	kind, isKeyword := sourceKeywords[keyword]
	switch {
	case tokens[0].Text == ".":
		return parseManagement(source, tokens)
	case keyword == "find" && len(tokens) > 1:
		spec, errs := parseFindSpec(tokens[1:], source.Span)
		source.Kind, source.Find = "find", &spec
		return source, errs
	case keyword == "search":
		spec, errs := parseSearchSpec(tokens[1:], source.Span)
		source.Kind, source.Search = "search", &spec
		return source, errs
	case keyword == "union":
		spec, errs := parseUnion(Operator{Kind: "union", Span: source.Span}, tokens[1:])
		union := spec.(UnionSpec)
		source.Kind, source.Union = "union", &union
		return source, errs
	case kind == "print":
		source.Kind = kind
		items, errs := parseExpressionList(tokens[1:])
		source.Items = items
		return source, errs
	case kind == "range":
		source.Kind = kind
		return parseRangeSource(source, tokens[1:])
	case kind == "datatable":
		source.Kind = kind
		return parseDatatableSource(source, tokens[1:])
	case isKeyword:
		source.Kind = kind
		return source, nil
	}
	expr, errs := parseExpressionTokens(tokens)
	source.Expr = expr
	if name, ok := expr.(*NameExpression); ok {
		source.Kind = "table"
		source.Name = name.Name
	}
	return source, errs
}

func parseRangeSource(source Source, tokens []Token) (Source, []ParseError) {
	fromAt, toAt, stepAt := topLevelKeyword(tokens, "from"), topLevelKeyword(tokens, "to"), topLevelKeyword(tokens, "step")
	if fromAt != 1 || toAt <= fromAt+1 || stepAt <= toAt+1 || stepAt == len(tokens)-1 {
		return source, fail("KQLP0210", "expected 'range name from expression to expression step expression'", source.Span)
	}
	var d diagnostics
	source.Name = tokens[0].Text
	source.From = d.expr(tokens[fromAt+1 : toAt])
	source.To = d.expr(tokens[toAt+1 : stepAt])
	source.Step = d.expr(tokens[stepAt+1:])
	return source, d
}

func parseDatatableSource(source Source, tokens []Token) (Source, []ParseError) {
	if len(tokens) < 4 || tokens[0].Text != "(" {
		return source, fail("KQLP0211", "datatable requires a parenthesized schema", source.Span)
	}
	closeSchema := matchingClose(tokens, 0)
	if closeSchema < 0 || closeSchema+1 >= len(tokens) || tokens[closeSchema+1].Text != "[" {
		return source, fail("KQLP0212", "datatable requires a bracketed value list", source.Span)
	}
	for _, definition := range splitTopLevel(tokens[1:closeSchema], ",") {
		column, problem := columnDefinition(definition)
		if problem != "" {
			span := tokensSpan(definition)
			if len(definition) == 0 {
				span = tokens[closeSchema].Span
			}
			return source, fail("KQLP0213", "datatable column requires "+problem, span)
		}
		column.Type = strings.ToLower(column.Type)
		source.Columns = append(source.Columns, column)
	}
	closeValues := matchingClose(tokens, closeSchema+1)
	if closeValues < 0 {
		return source, fail("KQLP0214", "unterminated datatable value list", source.Span)
	}
	values, errs := parseExpressionList(tokens[closeSchema+2 : closeValues])
	if len(source.Columns) == 0 || len(values)%len(source.Columns) != 0 {
		errs = append(errs, ParseError{Code: "KQLP0215", Message: "datatable values must fill complete rows", Span: source.Span})
		return source, errs
	}
	for len(values) > 0 {
		source.Rows = append(source.Rows, append([]Expression(nil), values[:len(source.Columns)]...))
		values = values[len(source.Columns):]
	}
	return source, errs
}

// columnDefinition parses Name:type, where Name is an identifier or a
// bracketed string name. On failure it names what the column requires.
func columnDefinition(tokens []Token) (ColumnDefinition, string) {
	colon := topLevelToken(tokens, ":")
	if colon < 1 || colon+2 != len(tokens) || tokens[colon+1].Kind != IdentifierToken {
		return ColumnDefinition{}, "Name:type"
	}
	name, valid := declarationName(tokens[:colon])
	if !valid {
		return ColumnDefinition{}, "an identifier"
	}
	return ColumnDefinition{Name: name, Type: tokens[colon+1].Text}, ""
}

var closers = map[string]string{"(": ")", "[": "]", "{": "}"}

func matchingClose(tokens []Token, open int) int {
	if open >= len(tokens) {
		return -1
	}
	close, ok := closers[tokens[open].Text]
	if !ok {
		return -1
	}
	depth := 0
	for i := open; i < len(tokens); i++ {
		if tokens[i].Text == tokens[open].Text {
			depth++
		} else if tokens[i].Text == close {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func parseOperator(tokens []Token) (Operator, []ParseError) {
	keyword := lower(tokens[0])
	kind := keyword
	if alias, ok := operatorAliases[kind]; ok {
		kind = alias
	} else if kind == "order" && len(tokens) > 1 && lower(tokens[1]) == "by" {
		kind = "sort"
		tokens = append([]Token{tokens[0]}, tokens[2:]...)
	}
	op := Operator{Kind: kind, Raw: tokens, Span: tokensSpan(tokens)}
	if _, ok := queryOperators[keyword]; !ok {
		op.Body = RawSpec{Tokens: tokens[1:]}
		return op, fail("KQLP0301", "unknown query operator "+tokens[0].Text, tokens[0].Span)
	}
	body := tokens[1:]
	// as hint.materialized is semantic, partition reads its own strategy
	// hint, and scan accepts none.
	if kind != "as" && kind != "partition" && kind != "scan" {
		body = stripQueryHints(body)
	}
	parse := queryOperators[kind]
	if parse == nil {
		op.Body = RawSpec{Tokens: body}
		return op, nil
	}
	var errs []ParseError
	op.Body, errs = parse(op, body)
	return op, errs
}

func parseSingleExpression(_ Operator, tokens []Token) (OperatorBody, []ParseError) {
	expr, errs := parseExpressionTokens(tokens)
	return ExpressionSpec{Expressions: []Expression{expr}}, errs
}

func parseExpressionOperator(_ Operator, tokens []Token) (OperatorBody, []ParseError) {
	exprs, errs := parseExpressionList(tokens)
	return ExpressionSpec{Expressions: exprs}, errs
}

func parseInvoke(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	if len(tokens) == 0 {
		return nil, fail("KQLP0121", "invoke requires a function call", op.Span)
	}
	return parseSingleExpression(op, tokens)
}

func parseSearchOperator(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	if len(tokens) == 0 {
		return RawSpec{Tokens: tokens}, nil
	}
	spec, errs := parseSearchSpec(tokens, op.Span)
	if spec.HasTables && len(errs) == 0 {
		errs = fail("KQLP0356", "search in (...) cannot follow a tabular input", op.Span)
	}
	return spec, errs
}

func parseSort(_ Operator, tokens []Token) (OperatorBody, []ParseError) {
	if len(tokens) > 0 && lower(tokens[0]) == "by" {
		tokens = tokens[1:]
	}
	return parseOrderedList(tokens)
}

func parseMvExpand(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec, errs := parseMvExpansions(tokens, true)
	spec.Legacy = lower(op.Raw[0]) == "mvexpand"
	if spec.Legacy && spec.Limit == nil {
		spec.Limit = &LiteralExpression{Text: "128", Kind: NumberToken, Span: op.Span}
	}
	return spec, errs
}

func parseMvApply(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	expansions, subquery, _ := cutKeyword(tokens, "on")
	inner := trimParentheses(subquery)
	if len(inner) == len(subquery) || len(inner) == 0 {
		return MvApplySpec{}, fail("KQLP0330", "mv-apply requires an on (...) subquery", op.Span)
	}
	expand, errs := parseMvExpansions(expansions, false)
	spec := MvApplySpec{ItemIndex: expand.ItemIndex, Items: expand.Items, Limit: expand.Limit}
	for _, part := range splitTopLevel(inner, "|") {
		if len(part) == 0 {
			continue
		}
		operator, operatorErrs := parseOperator(part)
		spec.Operators = append(spec.Operators, operator)
		errs = append(errs, operatorErrs...)
	}
	if len(spec.Operators) == 0 {
		errs = append(errs, ParseError{Code: "KQLP0331", Message: "mv-apply subquery must contain an operator", Span: op.Span})
	}
	return spec, errs
}

func parseMvExpansions(tokens []Token, allowKind bool) (MvExpandSpec, diagnostics) {
	spec := MvExpandSpec{Kind: "bag"}
	var d diagnostics
	span := tokensSpan(tokens)
	for len(tokens) > 2 && tokens[1].Text == "=" {
		name, value := lower(tokens[0]), lower(tokens[2])
		if name == "with_itemindex" && tokens[2].Kind != IdentifierToken {
			d.add("KQLP0332", "with_itemindex requires a column name", tokens[2].Span)
		} else if name == "with_itemindex" {
			spec.ItemIndex = tokens[2].Text
		} else if !allowKind || name != "kind" && name != "bagexpansion" {
			break
		} else if value != "bag" && value != "array" {
			d.add("KQLP0332", "unsupported multi-value expansion parameter", tokens[0].Span)
		} else {
			spec.Kind = value
		}
		tokens = tokens[3:]
	}
	if len(tokens) == 0 {
		d.add("KQLP0333", "multi-value expansion requires an expression", span)
		return spec, d
	}
	if limit := topLevelKeyword(tokens, "limit"); limit == len(tokens)-1 {
		d.add("KQLP0334", "limit requires a row count", tokens[limit].Span)
		tokens = tokens[:limit]
	} else if limit >= 0 {
		spec.Limit = d.expr(tokens[limit+1:])
		tokens = tokens[:limit]
	}
	for _, part := range splitTopLevel(tokens, ",") {
		if len(part) == 0 {
			continue
		}
		item := MvExpansion{Span: tokensSpan(part)}
		expressionTokens, typeTokens, hasType := cutKeyword(part, "to")
		if hasType && (len(typeTokens) != 4 || lower(typeTokens[0]) != "typeof" || typeTokens[1].Text != "(" || typeTokens[3].Text != ")") {
			d.add("KQLP0335", "expected to typeof(type)", tokensSpan(part[len(expressionTokens):]))
		} else if hasType {
			item.Type = lower(typeTokens[2])
		}
		if equal := topLevelToken(expressionTokens, "="); equal >= 0 {
			if equal != 1 || expressionTokens[0].Kind != IdentifierToken {
				d.add("KQLP0336", "expected name = array expression", tokensSpan(expressionTokens))
				continue
			}
			item.Name = expressionTokens[0].Text
			expressionTokens = expressionTokens[2:]
		}
		item.Expression = d.expr(expressionTokens)
		if name, ok := item.Expression.(*NameExpression); ok && item.Name == "" {
			item.Name = name.Name
		}
		spec.Items = append(spec.Items, item)
	}
	if len(spec.Items) == 0 {
		d.add("KQLP0333", "multi-value expansion requires an expression", tokensSpan(tokens))
	}
	return spec, d
}

func parseAs(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := AsSpec{}
	if len(tokens) >= 5 && lower(tokens[0]) == "hint" && tokens[1].Text == "." && lower(tokens[2]) == "materialized" && tokens[3].Text == "=" {
		value := lower(tokens[4])
		if value != "true" && value != "false" {
			return spec, fail("KQLP0337", "hint.materialized must be true or false", tokens[4].Span)
		}
		materialized := value == "true"
		spec.Materialized = &materialized
		tokens = tokens[5:]
	}
	// The alias is an identifier or a bracket-quoted name, as in
	// as ['Count of events'].
	name, ok := declarationName(tokens)
	if !ok {
		return spec, fail("KQLP0338", "as requires one alias name", op.Span)
	}
	if tokens[0].Text == "[" {
		name, _ = DecodeString(name)
	}
	spec.Name = name
	return spec, nil
}

func parseSampleDistinct(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	count, column, _ := cutKeyword(tokens, "of")
	if len(count) == 0 || len(column) == 0 {
		return SampleDistinctSpec{}, fail("KQLP0339", "expected sample-distinct count of column", op.Span)
	}
	var d diagnostics
	spec := SampleDistinctSpec{Count: d.expr(count), Column: d.expr(column)}
	if _, ok := spec.Column.(*NameExpression); !ok {
		d.add("KQLP0340", "sample-distinct requires a column name", tokensSpan(column))
	}
	return spec, d
}

func parseJoin(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := JoinSpec{Kind: "innerunique"}
	if op.Kind == "lookup" {
		spec.Kind = "leftouter"
	}
	for len(tokens) > 2 && tokens[0].Kind == IdentifierToken && tokens[1].Text == "=" {
		if lower(tokens[0]) == "kind" {
			spec.Kind = lower(tokens[2])
		}
		tokens = tokens[3:]
	}
	conditionAt := topLevelKeyword(tokens, "on")
	if whereAt := topLevelKeyword(tokens, "where"); conditionAt < 0 || whereAt >= 0 && whereAt < conditionAt {
		conditionAt = whereAt
	}
	if conditionAt < 0 {
		return spec, fail("KQLP0310", "join requires an on condition", op.Span)
	}
	rightTokens := trimParentheses(tokens[:conditionAt])
	if len(rightTokens) == 0 {
		return spec, fail("KQLP0311", "join requires a right input", op.Span)
	}
	var d diagnostics
	spec.Right = d.pipeline(rightTokens)
	conditionTokens := tokens[conditionAt+1:]
	switch {
	case len(conditionTokens) == 0:
		d.add("KQLP0310", "join requires a condition expression", tokens[conditionAt].Span)
	case lower(tokens[conditionAt]) == "where":
		spec.Condition = d.expr(conditionTokens)
	default:
		spec.Conditions = d.list(conditionTokens)
		if len(spec.Conditions) == 0 && len(d) == 0 {
			d.add("KQLP0310", "join requires a condition expression", tokensSpan(conditionTokens))
		}
	}
	return spec, d
}

func parseUnion(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := UnionSpec{Kind: "outer"}
	var d diagnostics
	for len(tokens) > 2 && tokens[0].Kind == IdentifierToken && tokens[1].Text == "=" {
		name, value := lower(tokens[0]), lower(tokens[2])
		switch {
		case name == "kind":
			spec.Kind = value
		case (name == "withsource" || name == "with_source") && tokens[2].Kind == IdentifierToken:
			spec.WithSource = tokens[2].Text
		case name == "isfuzzy" && (value == "true" || value == "false"):
			spec.IsFuzzy = value == "true"
		default:
			d.add("KQLP0320", "unsupported union parameter "+tokens[0].Text, tokens[0].Span)
		}
		tokens = tokens[3:]
	}
	for _, inputTokens := range splitTopLevel(tokens, ",") {
		inputTokens = trimParentheses(inputTokens)
		span := tokensSpan(inputTokens)
		if len(inputTokens) == 0 {
			d.add("KQLP0321", "union requires a table expression", op.Span)
		} else if pattern, ok := contiguousPattern(inputTokens, false); ok {
			spec.Inputs = append(spec.Inputs, &Pipeline{Source: Source{Kind: "table", Name: pattern, Span: span}, Span: span})
		} else {
			spec.Inputs = append(spec.Inputs, d.pipeline(inputTokens))
		}
	}
	return spec, d
}

// contiguousPattern joins adjacent identifier and * tokens (and numbers, if
// allowed), such as View* or *_Logs, into a name pattern. It reports whether
// the tokens form a pattern with a wildcard.
func contiguousPattern(tokens []Token, numbers bool) (string, bool) {
	var pattern strings.Builder
	for i, token := range tokens {
		if i > 0 && tokens[i-1].Span.Offset+tokens[i-1].Span.Length != token.Span.Offset {
			return "", false
		}
		if token.Kind != IdentifierToken && token.Text != "*" && (!numbers || token.Kind != NumberToken) {
			return "", false
		}
		pattern.WriteString(token.Text)
	}
	return pattern.String(), strings.Contains(pattern.String(), "*")
}

// Strip all balanced outer parentheses in one pass. Recording the first close
// at each leading depth prevents interior groups from being mistaken for wrappers.
func trimParentheses(tokens []Token) []Token {
	prefix := 0
	for prefix < len(tokens) && tokens[prefix].Text == "(" {
		prefix++
	}
	if prefix == 0 {
		return tokens
	}
	closes := make([]int, prefix)
	for i := range closes {
		closes[i] = -1
	}
	depth := 0
	for i, token := range tokens {
		switch token.Text {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return tokens
			}
			if depth < prefix && closes[depth] < 0 {
				closes[depth] = i
			}
		}
	}
	if depth != 0 {
		return tokens
	}
	layers := 0
	for layers < prefix && closes[layers] == len(tokens)-1-layers {
		layers++
	}
	return tokens[layers : len(tokens)-layers]
}

func parseSummarize(_ Operator, tokens []Token) (OperatorBody, []ParseError) {
	aggregates, by, _ := cutKeyword(tokens, "by")
	var d diagnostics
	return SummarizeSpec{Aggregates: d.list(aggregates), By: d.list(by)}, d
}

func parseTop(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	count, by, _ := cutKeyword(tokens, "by")
	if len(count) == 0 || len(by) == 0 {
		return RawSpec{Tokens: tokens}, fail("KQLP0302", "expected 'top count by expression'", op.Span)
	}
	var d diagnostics
	spec := TopSpec{Count: d.expr(count)}
	ordered, errs := parseOrderedList(by)
	spec.All, d = ordered.Expressions, append(d, errs...)
	if len(spec.All) > 0 {
		spec.By = spec.All[0]
	}
	return spec, d
}

func parseOrderedList(tokens []Token) (SortSpec, []ParseError) {
	var spec SortSpec
	var d diagnostics
	for _, part := range splitTopLevel(tokens, ",") {
		ordered := OrderedExpression{Direction: "desc", Nulls: "last"}
		end := len(part)
		explicitNulls := false
		if end >= 2 && lower(part[end-2]) == "nulls" && (lower(part[end-1]) == "first" || lower(part[end-1]) == "last") {
			ordered.Nulls = lower(part[end-1])
			explicitNulls = true
			end -= 2
		}
		if end > 0 {
			switch direction := lower(part[end-1]); direction {
			case "asc", "granny-asc":
				if !explicitNulls {
					ordered.Nulls = "first"
				}
				fallthrough
			case "desc", "granny-desc":
				ordered.Direction = direction
				end--
			}
		}
		ordered.Expression = d.expr(part[:end])
		spec.Expressions = append(spec.Expressions, ordered)
	}
	return spec, d
}

func parseExpressionList(tokens []Token) ([]Expression, []ParseError) {
	var expressions []Expression
	var d diagnostics
	for _, part := range splitTopLevel(tokens, ",") {
		if len(part) == 0 {
			continue
		}
		equal := topLevelToken(part, "=")
		if equal <= 0 {
			expressions = append(expressions, d.expr(part))
			continue
		}
		if part[0].Text == "(" && matchingClose(part, 0) == equal-1 {
			var names []string
			for _, nameTokens := range splitTopLevel(part[1:equal-1], ",") {
				name, ok := declarationName(nameTokens)
				if !ok {
					names = nil
					break
				}
				names = append(names, name)
			}
			if len(names) == 0 || equal+1 == len(part) {
				d.add("KQLP0401", "tuple assignment requires names and a value", tokensSpan(part))
				continue
			}
			value := d.expr(part[equal+1:])
			expressions = append(expressions, &CompoundNamedExpression{Names: names, Value: value, Span: tokensSpan(part)})
		} else if name, valid := declarationName(part[:equal]); !valid {
			expressions = append(expressions, d.expr(part))
		} else if equal+1 == len(part) {
			d.add("KQLP0401", "named expression requires a value", part[equal].Span)
		} else {
			value := d.expr(part[equal+1:])
			expressions = append(expressions, &NamedExpression{Name: name, Value: value, Span: tokensSpan(part)})
		}
	}
	return expressions, d
}

// isTabular reports whether tokens form a tabular expression rather than a
// scalar one.
func isTabular(tokens []Token) bool {
	if len(tokens) == 0 {
		return false
	}
	if hasTopLevel(tokens, "|") {
		return true
	}
	kind, ok := sourceKeywords[lower(tokens[0])]
	// range(start, stop, step) is the scalar array function; the tabular
	// operator always names its column first.
	if kind == "range" && len(tokens) > 1 && tokens[1].Text == "(" {
		return false
	}
	return ok
}

func splitTopLevel(tokens []Token, separator string) [][]Token {
	var result [][]Token
	start, depth := 0, 0
	for i, token := range tokens {
		switch token.Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && token.Text == separator {
				result = append(result, tokens[start:i])
				start = i + 1
			}
		}
	}
	result = append(result, tokens[start:])
	return result
}

// splitList is splitTopLevel, except that no tokens make an empty list.
func splitList(tokens []Token, separator string) [][]Token {
	if len(tokens) == 0 {
		return nil
	}
	return splitTopLevel(tokens, separator)
}

// topLevelIndex finds the first token outside brackets that matches.
func topLevelIndex(tokens []Token, match func(i int) bool) int {
	depth := 0
	for i, token := range tokens {
		switch token.Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		default:
			if depth == 0 && match(i) {
				return i
			}
		}
	}
	return -1
}

func topLevelKeyword(tokens []Token, keyword string) int {
	return topLevelIndex(tokens, func(i int) bool { return lower(tokens[i]) == keyword })
}

func topLevelToken(tokens []Token, text string) int {
	return topLevelIndex(tokens, func(i int) bool { return tokens[i].Text == text })
}

func hasTopLevel(tokens []Token, text string) bool { return topLevelToken(tokens, text) >= 0 }

// cutKeyword splits tokens around the first top-level keyword, like
// strings.Cut. If the keyword is missing, before holds all tokens.
func cutKeyword(tokens []Token, keyword string) (before, after []Token, found bool) {
	if i := topLevelKeyword(tokens, keyword); i >= 0 {
		return tokens[:i], tokens[i+1:], true
	}
	return tokens, nil, false
}

func tokensSpan(tokens []Token) Span {
	if len(tokens) == 0 {
		return Span{}
	}
	first, last := tokens[0].Span, tokens[len(tokens)-1].Span
	return Span{Offset: first.Offset, Length: last.Offset + last.Length - first.Offset, Line: first.Line, Column: first.Column}
}

func lower(token Token) string { return strings.ToLower(token.Text) }

// stripQueryHints drops top-level hint.<name> = <value> parameters, such as
// summarize hint.strategy=shuffle or join hint.remote=auto. They tune
// distributed execution and never change results. as hint.materialized is
// semantic and is parsed by its operator instead.
func stripQueryHints(tokens []Token) []Token {
	result := make([]Token, 0, len(tokens))
	depth := 0
	for i := 0; i < len(tokens); i++ {
		switch tokens[i].Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		}
		if depth == 0 && i+4 < len(tokens) && lower(tokens[i]) == "hint" && tokens[i+1].Text == "." &&
			tokens[i+2].Kind == IdentifierToken && tokens[i+3].Text == "=" &&
			(tokens[i+4].Kind == IdentifierToken || tokens[i+4].Kind == NumberToken || tokens[i+4].Kind == StringToken) {
			i += 4
			continue
		}
		result = append(result, tokens[i])
	}
	return result
}

func invalidAt(tokens []Token, offset int) bool {
	for _, t := range tokens {
		if t.Kind == InvalidToken && t.Span.Offset == offset {
			return true
		}
	}
	return false
}
