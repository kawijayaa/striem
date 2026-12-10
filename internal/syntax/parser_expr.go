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
		return &RawExpression{}, []ParseError{{Code: "KQLP0401", Message: "expected expression"}}
	}
	p := expressionParser{tokens: tokens}
	expr := p.parse(0)
	if expr == nil {
		expr = &RawExpression{Tokens: tokens, Span: tokensSpan(tokens)}
	}
	if p.position < len(tokens) {
		p.errors = append(p.errors, ParseError{Code: "KQLP0402", Message: "unexpected token " + tokens[p.position].Text, Span: tokens[p.position].Span})
	}
	return expr, p.errors
}

type expressionParser struct {
	tokens   []Token
	position int
	errors   []ParseError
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

		var right Expression
		if isListOperator(op) && p.match("(") {
			right = p.parseList()
		} else if (op == "between" || op == "!between") && p.match("(") {
			right = p.parseRangeList()
		} else {
			right = p.parse(precedence + 1)
		}
		if right == nil {
			p.errors = append(p.errors, ParseError{Code: "KQLP0403", Message: "missing right operand for " + op, Span: left.NodeSpan()})
			return left
		}
		left = &BinaryExpression{Left: left, Operator: op, Right: right, Span: joinSpan(left.NodeSpan(), right.NodeSpan())}
	}
	return left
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
	switch {
	case token.Text == "*":
		p.position++
		expr = &StarExpression{Span: token.Span}
	case token.Kind == IdentifierToken && strings.EqualFold(token.Text, "datatable") && p.position+1 < len(p.tokens) && p.tokens[p.position+1].Text == "(":
		closeSchema := matchingClose(p.tokens, p.position+1)
		if closeSchema < 0 || closeSchema+1 >= len(p.tokens) || p.tokens[closeSchema+1].Text != "[" {
			p.errors = append(p.errors, ParseError{Code: "KQLP0212", Message: "datatable requires schema and bracketed values", Span: token.Span})
			return nil
		}
		closeValues := matchingClose(p.tokens, closeSchema+1)
		if closeValues < 0 {
			p.errors = append(p.errors, ParseError{Code: "KQLP0214", Message: "unterminated datatable values", Span: token.Span})
			return nil
		}
		pipeline, errors := parsePipeline(p.tokens[p.position : closeValues+1])
		p.errors = append(p.errors, errors...)
		expr = &PipelineExpression{Pipeline: pipeline, Span: tokensSpan(p.tokens[p.position : closeValues+1])}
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
	case token.Kind == NumberToken || strings.EqualFold(token.Text, "true") || strings.EqualFold(token.Text, "false") || strings.EqualFold(token.Text, "null"):
		p.position++
		expr = &LiteralExpression{Text: token.Text, Kind: token.Kind, Span: token.Span}
	case token.Text == "(":
		if close := matchingClose(p.tokens, p.position); close > p.position {
			body := trimParentheses(p.tokens[p.position+1 : close])
			if hasTopLevel(body, "|") || beginsTabularSource(body) {
				pipeline, errors := parsePipeline(body)
				p.errors = append(p.errors, errors...)
				expr = &PipelineExpression{Pipeline: pipeline, Span: tokensSpan(p.tokens[p.position : close+1])}
				p.position = close + 1
				break
			}
		}
		p.position++
		expr = p.parse(0)
		if !p.consume(")") {
			p.errors = append(p.errors, ParseError{Code: "KQLP0404", Message: "missing closing parenthesis", Span: token.Span})
		}
	case token.Text == "[":
		close := matchingClose(p.tokens, p.position)
		if close < 0 {
			p.errors = append(p.errors, ParseError{Code: "KQLP0406", Message: "missing closing bracket", Span: token.Span})
			return nil
		}
		nameTokens := p.tokens[p.position : close+1]
		name, valid := declarationName(nameTokens)
		if !valid {
			p.errors = append(p.errors, ParseError{Code: "KQLP0405", Message: "expected bracketed string name", Span: tokensSpan(nameTokens)})
			return nil
		}
		p.position = close + 1
		expr = &NameExpression{Name: name, Span: tokensSpan(nameTokens)}
	case token.Text == "{":
		start := p.position
		for p.position < len(p.tokens) && p.tokens[p.position].Text != "}" {
			p.position++
		}
		p.consume("}")
		raw := p.tokens[start:p.position]
		expr = &RawExpression{Tokens: raw, Span: tokensSpan(raw)}
	case token.Kind == IdentifierToken && strings.EqualFold(token.Text, "dynamic") && p.position+1 < len(p.tokens) && p.tokens[p.position+1].Text == "(":
		p.position += 2
		start := p.position
		depth := 1
		for p.position < len(p.tokens) {
			current := p.tokens[p.position]
			if current.Text == "(" {
				depth++
			}
			if current.Text == ")" {
				depth--
				if depth == 0 {
					break
				}
			}
			p.position++
		}
		body := p.tokens[start:p.position]
		if !p.consume(")") {
			p.errors = append(p.errors, ParseError{Code: "KQLP0404", Message: "missing closing parenthesis", Span: token.Span})
		}
		end := token.Span
		if p.position > start {
			end = p.tokens[p.position-1].Span
		}
		expr = &DynamicExpression{Tokens: body, Span: joinSpan(token.Span, end)}
	case token.Kind == IdentifierToken && temporalLiteralName(token.Text) && p.position+1 < len(p.tokens) && p.tokens[p.position+1].Text == "(":
		open := p.position + 1
		close := matchingClose(p.tokens, open)
		if close < 0 || close == open+1 {
			p.errors = append(p.errors, ParseError{Code: "KQLP0404", Message: "temporal literal requires one balanced value", Span: token.Span})
			return nil
		}
		content := p.tokens[open+1 : close]
		var argument Expression
		if len(content) == 1 && strings.EqualFold(content[0].Text, "null") {
			argument = &LiteralExpression{Kind: content[0].Kind, Text: "null", Span: content[0].Span}
		} else if content[0].Kind == StringToken {
			var errs []ParseError
			argument, errs = parseExpressionTokens(content)
			if _, ok := argument.(*LiteralExpression); !ok || len(errs) > 0 {
				p.errors = append(p.errors, ParseError{Code: "KQLP0405", Message: "temporal literal requires a literal value", Span: tokensSpan(content)})
				return nil
			}
		} else {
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
			if parts := strings.Split(literal, ","); len(parts) >= 3 && len(parts) <= 6 && strings.EqualFold(token.Text, "datetime") {
				for k := range parts {
					parts[k] = strings.TrimSpace(parts[k])
				}
				literal = strings.Join(parts[:3], "-") + " " + strings.Join(append(parts[3:], "0", "0", "0")[:3], ":")
			}
			argument = &LiteralExpression{Kind: StringToken, Text: strconv.Quote(literal), Span: tokensSpan(content)}
		}
		expr = &CallExpression{Function: &NameExpression{Name: token.Text, Span: token.Span}, Args: []Expression{argument}, Span: joinSpan(token.Span, p.tokens[close].Span)}
		p.position = close + 1
	case token.Kind == IdentifierToken:
		p.position++
		expr = &NameExpression{Name: token.Text, Span: token.Span}
	default:
		p.errors = append(p.errors, ParseError{Code: "KQLP0405", Message: "expected expression", Span: token.Span})
		p.position++
		return nil
	}

	if expr == nil {
		return nil
	}
	pathSelector := false
	for p.position < len(p.tokens) {
		switch p.tokens[p.position].Text {
		case "(":
			if name, ok := expr.(*NameExpression); ok && (strings.EqualFold(name.Name, "toscalar") || strings.EqualFold(name.Name, "materialize")) {
				if close := matchingClose(p.tokens, p.position); close > p.position {
					body := trimParentheses(p.tokens[p.position+1 : close])
					if hasTopLevel(body, "|") || beginsTabularSource(body) {
						pipeline, errors := parsePipeline(body)
						p.errors = append(p.errors, errors...)
						span := joinSpan(name.Span, p.tokens[close].Span)
						expr = &CallExpression{Function: name, Args: []Expression{&PipelineExpression{Pipeline: pipeline, Span: tokensSpan(body)}}, Span: span}
						p.position = close + 1
						continue
					}
				}
			}
			start := expr.NodeSpan()
			p.position++
			args := p.parseCommaExpressions(")")
			end := start
			if p.position > 0 {
				end = p.tokens[p.position-1].Span
			}
			expr = &CallExpression{Function: expr, Args: args, Span: joinSpan(start, end)}
		case "[":
			start := expr.NodeSpan()
			p.position++
			index := p.parse(0)
			closed := p.consume("]")
			if !closed {
				p.errors = append(p.errors, ParseError{Code: "KQLP0406", Message: "missing closing bracket", Span: start})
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
			leftName, ok := expr.(*NameExpression)
			if ok {
				// Preserve a quoted root as one name, even if it contains dots.
				if _, err := DecodeString(leftName.Name); err == nil {
					ok = false
				}
			}
			if ok {
				expr = &NameExpression{Name: leftName.Name + "." + name.Text, Span: joinSpan(leftName.Span, name.Span)}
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

func (p *expressionParser) parseCommaExpressions(close string) []Expression {
	var expressions []Expression
	if p.consume(close) {
		return expressions
	}
	for p.position < len(p.tokens) {
		start := p.position
		expr := p.parse(0)
		if expr != nil {
			if equal := p.position; equal < len(p.tokens) && p.tokens[equal].Text == "=" {
				if name, ok := expr.(*NameExpression); ok {
					if _, valid := declarationName(p.tokens[start:equal]); !valid {
						p.errors = append(p.errors, ParseError{Code: "KQLP0401", Message: "named argument requires an identifier declaration", Span: name.Span})
						return expressions
					}
					p.position++
					if p.position == len(p.tokens) || p.tokens[p.position].Text == close || p.tokens[p.position].Text == "," {
						p.errors = append(p.errors, ParseError{Code: "KQLP0401", Message: "named argument requires a value", Span: p.tokens[equal].Span})
						return expressions
					}
					value := p.parse(0)
					if value == nil {
						p.errors = append(p.errors, ParseError{Code: "KQLP0401", Message: "named argument requires a value", Span: name.Span})
						return expressions
					}
					expr = &NamedExpression{Name: name.Name, Value: value, Span: joinSpan(name.Span, value.NodeSpan())}
				}
			}
			expressions = append(expressions, expr)
		}
		if p.consume(close) {
			return expressions
		}
		if !p.consume(",") {
			break
		}
	}
	if !p.consume(close) {
		p.errors = append(p.errors, ParseError{Code: "KQLP0407", Message: "missing " + close, Span: p.tokens[len(p.tokens)-1].Span})
	}
	return expressions
}

func (p *expressionParser) parseList() Expression {
	open := p.tokens[p.position-1].Span
	// x in (T | project c) tests membership in a tabular subquery's column.
	if close := matchingClose(p.tokens, p.position-1); close > p.position {
		body := p.tokens[p.position:close]
		if hasTopLevel(body, "|") || beginsTabularSource(body) {
			pipeline, errors := parsePipeline(body)
			p.errors = append(p.errors, errors...)
			p.position = close + 1
			item := &PipelineExpression{Pipeline: pipeline, Span: tokensSpan(body)}
			return &ListExpression{Items: []Expression{item}, Span: joinSpan(open, p.tokens[close].Span)}
		}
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
	if !p.consume("..") {
		p.errors = append(p.errors, ParseError{Code: "KQLP0408", Message: "expected '..' in range", Span: open})
	}
	right := p.parse(0)
	if !p.consume(")") {
		p.errors = append(p.errors, ParseError{Code: "KQLP0408", Message: "range is missing its closing parenthesis", Span: open})
	}
	if left == nil || right == nil {
		p.errors = append(p.errors, ParseError{Code: "KQLP0408", Message: "range requires lower and upper bounds", Span: open})
		return nil
	}
	items := []Expression{left, right}
	return &ListExpression{Items: items, Span: joinSpan(open, right.NodeSpan())}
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

func (p *expressionParser) consume(text string) bool { return p.match(text) }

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
