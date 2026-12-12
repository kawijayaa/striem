package syntax

import (
	"strconv"
	"strings"
)

var binaryPrecedence = map[string]int{
	"or": 1, "and": 2,
	"==": 3, "!=": 3, "<>": 3, "=~": 3, "!~": 3,
	"in": 3, "in~": 3, "!in": 3, "!in~": 3, "between": 3,
	"!between": 3, "has_any": 3, "has_all": 3,
	"<": 4, "<=": 4, ">": 4, ">=": 4,
	"+": 5, "-": 5,
	"*": 6, "/": 6, "%": 6,
	"has": 7, "!has": 7, "has_cs": 7, "!has_cs": 7,
	"hasprefix": 7, "!hasprefix": 7, "hasprefix_cs": 7, "!hasprefix_cs": 7,
	"hassuffix": 7, "!hassuffix": 7, "hassuffix_cs": 7, "!hassuffix_cs": 7,
	"contains": 7, "!contains": 7, "contains_cs": 7, "!contains_cs": 7,
	"containscs": 7, "notcontains": 7, "notcontainscs": 7,
	"startswith": 7, "!startswith": 7, "startswith_cs": 7, "!startswith_cs": 7,
	"endswith": 7, "!endswith": 7, "endswith_cs": 7, "!endswith_cs": 7,
	"like": 7, "notlike": 7, "likecs": 7, "notlikecs": 7,
	"matches regex": 7, ":": 7,
}

func parseExpressionTokens(tokens []Token) (Expression, []ParseError) {
	if len(tokens) == 0 {
		return &RawExpression{}, fail("KQLP0401", "expected expression", Span{})
	}
	p := expressionParser{tokens: tokens}
	expr := p.parse(0)
	if expr == nil {
		expr = &RawExpression{Tokens: tokens, Span: tokensSpan(tokens)}
	}
	if p.position < len(tokens) {
		p.errors.add("KQLP0402", "unexpected token "+tokens[p.position].Text, tokens[p.position].Span)
	}
	return expr, p.errors
}

type expressionParser struct {
	tokens   []Token
	position int
	errors   diagnostics
}

func (p *expressionParser) parse(minPrecedence int) Expression {
	left := p.parsePrefix()
	if left == nil {
		return nil
	}
	for p.position < len(p.tokens) {
		op, width := p.binaryOperator()
		precedence, ok := binaryPrecedence[op]
		if !ok || precedence < minPrecedence {
			break
		}
		p.position += width
		opSpan := p.tokens[p.position-1].Span

		var right Expression
		if isListOperator(op) && p.match("(") {
			right = p.parseList()
		} else if (op == "between" || op == "!between") && p.match("(") {
			right = p.parseRangeList()
		} else {
			right = p.parse(precedence + 1)
		}
		if right == nil {
			// Point at the operator, which is what lacks an operand.
			p.errors.add("KQLP0403", "missing right operand for "+op, opSpan)
			return left
		}
		left = &BinaryExpression{Left: left, Operator: op, Right: right, Span: joinSpan(left.NodeSpan(), right.NodeSpan())}
	}
	return left
}

// subquery parses the group opening at open as a pipeline if it holds a
// tabular expression, and returns nil otherwise.
func (p *expressionParser) subquery(open int, trim bool) (*PipelineExpression, int) {
	close := matchingClose(p.tokens, open)
	if close < 0 {
		return nil, close
	}
	body := p.tokens[open+1 : close]
	if trim {
		body = trimParentheses(body)
	}
	if !isTabular(body) {
		return nil, close
	}
	return &PipelineExpression{Pipeline: p.errors.pipeline(body), Span: tokensSpan(body)}, close
}

func (p *expressionParser) parsePrefix() Expression {
	if p.position >= len(p.tokens) {
		return nil
	}
	token := p.tokens[p.position]
	if token.Text == "+" || token.Text == "-" {
		p.position++
		operand := p.parse(8)
		if operand == nil {
			return nil
		}
		return &UnaryExpression{Operator: token.Text, Operand: operand, Span: joinSpan(token.Span, operand.NodeSpan())}
	}

	var expr Expression
	opensCall := token.Kind == IdentifierToken && p.position+1 < len(p.tokens) && p.tokens[p.position+1].Text == "("
	switch {
	case token.Text == "*":
		p.position++
		expr = &StarExpression{Span: token.Span}
	case opensCall && strings.EqualFold(token.Text, "datatable"):
		closeSchema := matchingClose(p.tokens, p.position+1)
		if closeSchema < 0 || closeSchema+1 >= len(p.tokens) || p.tokens[closeSchema+1].Text != "[" {
			p.errors.add("KQLP0212", "datatable requires schema and bracketed values", token.Span)
			return nil
		}
		closeValues := matchingClose(p.tokens, closeSchema+1)
		if closeValues < 0 {
			p.errors.add("KQLP0214", "unterminated datatable values", token.Span)
			return nil
		}
		source := p.tokens[p.position : closeValues+1]
		expr = &PipelineExpression{Pipeline: p.errors.pipeline(source), Span: tokensSpan(source)}
		p.position = closeValues + 1
	case token.Kind == StringToken:
		start := p.position
		for p.position < len(p.tokens) && p.tokens[p.position].Kind == StringToken {
			p.position++
		}
		literal := &LiteralExpression{Text: token.Text, Kind: StringToken, Span: tokensSpan(p.tokens[start:p.position])}
		if p.position-start > 1 {
			for _, part := range p.tokens[start:p.position] {
				literal.Parts = append(literal.Parts, part.Text)
			}
		}
		expr = literal
	case token.Kind == NumberToken || strings.EqualFold(token.Text, "true") || strings.EqualFold(token.Text, "false") ||
		strings.EqualFold(token.Text, "null"):
		p.position++
		expr = &LiteralExpression{Text: token.Text, Kind: token.Kind, Span: token.Span}
	case token.Text == "(":
		if sub, close := p.subquery(p.position, true); sub != nil {
			sub.Span = tokensSpan(p.tokens[p.position : close+1])
			expr, p.position = sub, close+1
			break
		}
		p.position++
		expr = p.parse(0)
		if !p.match(")") {
			p.errors.add("KQLP0404", "missing closing parenthesis", token.Span)
		}
	case token.Text == "[":
		close := matchingClose(p.tokens, p.position)
		if close < 0 {
			p.errors.add("KQLP0406", "missing closing bracket", token.Span)
			return nil
		}
		nameTokens := p.tokens[p.position : close+1]
		name, valid := declarationName(nameTokens)
		if !valid {
			p.errors.add("KQLP0405", "expected bracketed string name", tokensSpan(nameTokens))
			return nil
		}
		p.position = close + 1
		expr = &NameExpression{Name: name, Span: tokensSpan(nameTokens)}
	case token.Text == "{":
		start := p.position
		for p.position < len(p.tokens) && p.tokens[p.position].Text != "}" {
			p.position++
		}
		p.match("}")
		raw := p.tokens[start:p.position]
		expr = &RawExpression{Tokens: raw, Span: tokensSpan(raw)}
	case opensCall && strings.EqualFold(token.Text, "dynamic"):
		start := p.position + 2
		close := matchingClose(p.tokens, start-1)
		if close < 0 {
			close = len(p.tokens)
			p.errors.add("KQLP0404", "missing closing parenthesis", token.Span)
		}
		p.position = min(close+1, len(p.tokens))
		expr = &DynamicExpression{Tokens: p.tokens[start:close], Span: joinSpan(token.Span, p.tokens[p.position-1].Span)}
	case opensCall && temporalLiteralName(token.Text):
		open := p.position + 1
		close := matchingClose(p.tokens, open)
		if close < 0 || close == open+1 {
			p.errors.add("KQLP0404", "temporal literal requires one balanced value", token.Span)
			return nil
		}
		argument := p.temporalArgument(token, p.tokens[open+1:close])
		if argument == nil {
			return nil
		}
		function := &NameExpression{Name: token.Text, Span: token.Span}
		expr = &CallExpression{Function: function, Args: []Expression{argument}, Span: joinSpan(token.Span, p.tokens[close].Span)}
		p.position = close + 1
	case token.Kind == IdentifierToken:
		p.position++
		expr = &NameExpression{Name: token.Text, Span: token.Span}
	default:
		p.errors.add("KQLP0405", "expected expression", token.Span)
		p.position++
		return nil
	}
	if expr == nil {
		return nil
	}
	return p.parsePostfix(expr)
}

// temporalArgument reads the payload of datetime(...), timespan(...) and
// the other literal constructors.
func (p *expressionParser) temporalArgument(function Token, content []Token) Expression {
	if len(content) == 1 && strings.EqualFold(content[0].Text, "null") {
		return &LiteralExpression{Kind: content[0].Kind, Text: "null", Span: content[0].Span}
	}
	if content[0].Kind == StringToken {
		argument, errs := parseExpressionTokens(content)
		if _, ok := argument.(*LiteralExpression); !ok || len(errs) > 0 {
			p.errors.add("KQLP0405", "temporal literal requires a literal value", tokensSpan(content))
			return nil
		}
		return argument
	}
	// ISO dates contain minus signs and colons. Their payload is literal
	// text, not subtraction or a caller expression. Keep lexical gaps.
	var text strings.Builder
	for i, current := range content {
		if i > 0 && current.Span.Offset > content[i-1].Span.Offset+content[i-1].Span.Length {
			text.WriteByte(' ')
		}
		text.WriteString(current.Text)
	}
	literal := text.String()
	// datetime(2025, 6, 14[, hour, minute, second]) lists the parts.
	if parts := strings.Split(literal, ","); len(parts) >= 3 && len(parts) <= 6 && strings.EqualFold(function.Text, "datetime") {
		for k := range parts {
			parts[k] = strings.TrimSpace(parts[k])
		}
		literal = strings.Join(parts[:3], "-") + " " + strings.Join(append(parts[3:], "0", "0", "0")[:3], ":")
	}
	return &LiteralExpression{Kind: StringToken, Text: strconv.Quote(literal), Span: tokensSpan(content)}
}

// parsePostfix applies calls, indexes and path accessors to expr.
func (p *expressionParser) parsePostfix(expr Expression) Expression {
	pathSelector := false
	for p.position < len(p.tokens) {
		switch p.tokens[p.position].Text {
		case "(":
			name, ok := expr.(*NameExpression)
			if ok && (strings.EqualFold(name.Name, "toscalar") || strings.EqualFold(name.Name, "materialize")) {
				if sub, close := p.subquery(p.position, true); sub != nil {
					expr = &CallExpression{Function: name, Args: []Expression{sub}, Span: joinSpan(name.Span, p.tokens[close].Span)}
					p.position = close + 1
					continue
				}
			}
			start := expr.NodeSpan()
			p.position++
			args := p.parseCommaExpressions(")")
			expr = &CallExpression{Function: expr, Args: args, Span: joinSpan(start, p.tokens[p.position-1].Span)}
		case "[":
			start := expr.NodeSpan()
			p.position++
			index := p.parse(0)
			closed := p.match("]")
			if !closed {
				p.errors.add("KQLP0406", "missing closing bracket", start)
			}
			if index != nil {
				end := index.NodeSpan()
				if closed {
					end = p.tokens[p.position-1].Span
				}
				expr = &IndexExpression{Value: expr, Index: index, Span: joinSpan(start, end), Path: pathSelector}
			}
			pathSelector = false
		case ".":
			// Dot-bracket access accepts both literal keys and key expressions.
			if p.position+1 < len(p.tokens) && p.tokens[p.position+1].Text == "[" {
				p.position++
				pathSelector = true
				continue
			}
			if p.position+1 >= len(p.tokens) || p.tokens[p.position+1].Kind != IdentifierToken {
				return expr
			}
			name := p.tokens[p.position+1]
			p.position += 2
			// Preserve a quoted root as one name, even if it contains dots.
			if left, ok := expr.(*NameExpression); ok && !isQuoted(left.Name) {
				expr = &NameExpression{Name: left.Name + "." + name.Text, Span: joinSpan(left.Span, name.Span)}
			} else {
				index := &LiteralExpression{Text: strconv.Quote(name.Text), Kind: StringToken, Span: name.Span}
				expr = &IndexExpression{Value: expr, Index: index, Span: joinSpan(expr.NodeSpan(), name.Span)}
			}
		default:
			return expr
		}
	}
	return expr
}

func isQuoted(name string) bool {
	_, err := DecodeString(name)
	return err == nil
}

func (p *expressionParser) parseCommaExpressions(close string) []Expression {
	var expressions []Expression
	if p.match(close) {
		return expressions
	}
	for p.position < len(p.tokens) {
		start := p.position
		expr := p.parse(0)
		if equal := p.position; expr != nil && equal < len(p.tokens) && p.tokens[equal].Text == "=" {
			if name, ok := expr.(*NameExpression); ok {
				if _, valid := declarationName(p.tokens[start:equal]); !valid {
					p.errors.add("KQLP0401", "named argument requires an identifier declaration", name.Span)
					return expressions
				}
				p.position++
				if p.position == len(p.tokens) || p.tokens[p.position].Text == close || p.tokens[p.position].Text == "," {
					p.errors.add("KQLP0401", "named argument requires a value", p.tokens[equal].Span)
					return expressions
				}
				value := p.parse(0)
				if value == nil {
					p.errors.add("KQLP0401", "named argument requires a value", name.Span)
					return expressions
				}
				expr = &NamedExpression{Name: name.Name, Value: value, Span: joinSpan(name.Span, value.NodeSpan())}
			}
		}
		if expr != nil {
			expressions = append(expressions, expr)
		}
		if p.match(close) {
			return expressions
		}
		if !p.match(",") {
			break
		}
	}
	if !p.match(close) {
		p.errors.add("KQLP0407", "missing "+close, p.tokens[len(p.tokens)-1].Span)
	}
	return expressions
}

func (p *expressionParser) parseList() Expression {
	open := p.tokens[p.position-1].Span
	// x in (T | project c) tests membership in a tabular subquery's column.
	if sub, close := p.subquery(p.position-1, false); sub != nil {
		p.position = close + 1
		return &ListExpression{Items: []Expression{sub}, Span: joinSpan(open, p.tokens[close].Span)}
	}
	items := p.parseCommaExpressions(")")
	span := open
	if len(items) > 0 {
		span = joinSpan(open, items[len(items)-1].NodeSpan())
	}
	return &ListExpression{Items: items, Span: span}
}

func (p *expressionParser) parseRangeList() Expression {
	open := p.tokens[p.position-1].Span
	left := p.parse(0)
	if !p.match("..") {
		p.errors.add("KQLP0408", "expected '..' in range", open)
	}
	right := p.parse(0)
	if !p.match(")") {
		p.errors.add("KQLP0408", "range is missing its closing parenthesis", open)
	}
	if left == nil || right == nil {
		p.errors.add("KQLP0408", "range requires lower and upper bounds", open)
		return nil
	}
	return &ListExpression{Items: []Expression{left, right}, Span: joinSpan(open, right.NodeSpan())}
}

func (p *expressionParser) binaryOperator() (string, int) {
	if p.position >= len(p.tokens) {
		return "", 0
	}
	op := strings.ToLower(p.tokens[p.position].Text)
	if op == "matches" && p.position+1 < len(p.tokens) && strings.EqualFold(p.tokens[p.position+1].Text, "regex") {
		return "matches regex", 2
	}
	return op, 1
}

func (p *expressionParser) match(text string) bool {
	if p.position < len(p.tokens) && p.tokens[p.position].Text == text {
		p.position++
		return true
	}
	return false
}

func isListOperator(op string) bool {
	switch op {
	case "in", "in~", "!in", "!in~", "has_any", "has_all":
		return true
	default:
		return false
	}
}

func joinSpan(first, last Span) Span {
	if first.Length == 0 {
		return last
	}
	return Span{Offset: first.Offset, Length: last.Offset + last.Length - first.Offset, Line: first.Line, Column: first.Column}
}

func temporalLiteralName(name string) bool {
	switch strings.ToLower(name) {
	case "datetime", "date", "timespan", "time", "guid", "typeof":
		return true
	}
	return false
}
