package syntax

import "strings"

func parseFunctionDefinition(tokens []Token, closeParameters int) (*FunctionDefinition, []ParseError) {
	function := &FunctionDefinition{Span: tokensSpan(tokens)}
	failAt := func(message string, span Span) (*FunctionDefinition, []ParseError) {
		if span.Line == 0 {
			span = function.Span
		}
		return function, fail("KQLP0110", message, span)
	}
	openBody := closeParameters + 1
	if matchingClose(tokens, openBody) != len(tokens)-1 {
		return failAt("function requires one balanced body", function.Span)
	}
	// Bound recursive declaration parsing before descending into local functions.
	depth := 0
	for _, token := range tokens[openBody:] {
		if token.Text == "{" {
			depth++
			if depth > 64 {
				return failAt("function declaration nesting exceeds 64 levels", token.Span)
			}
		} else if token.Text == "}" {
			depth--
		}
	}
	var d diagnostics
	for _, part := range splitList(tokens[1:closeParameters], ",") {
		colon := topLevelToken(part, ":")
		if colon < 1 || colon+1 >= len(part) {
			return failAt("function parameter requires a name and type", tokensSpan(part))
		}
		parameterName, valid := declarationName(part[:colon])
		if !valid {
			return failAt("function parameter requires an identifier", tokensSpan(part))
		}
		parameter := FunctionParameter{Name: parameterName, Span: tokensSpan(part)}
		typeTokens := part[colon+1:]
		if equal := topLevelToken(typeTokens, "="); equal >= 0 {
			parameter.Default = d.expr(typeTokens[equal+1:])
			typeTokens = typeTokens[:equal]
		}
		switch {
		case len(typeTokens) == 1 && typeTokens[0].Kind == IdentifierToken:
			parameter.Type = typeTokens[0].Text
		case len(typeTokens) > 1 && typeTokens[0].Text == "(" && matchingClose(typeTokens, 0) == len(typeTokens)-1:
			parameter.Type = "tabular"
			schema := typeTokens[1 : len(typeTokens)-1]
			if len(schema) == 1 && schema[0].Text == "*" {
				parameter.Wildcard = true
				break
			}
			for _, part := range splitTopLevel(schema, ",") {
				column, problem := columnDefinition(part)
				if problem != "" {
					return failAt("tabular parameter column requires "+problem, parameter.Span)
				}
				column.Type = strings.ToLower(column.Type)
				parameter.Columns = append(parameter.Columns, column)
			}
		default:
			return failAt("invalid function parameter type", parameter.Span)
		}
		function.Parameters = append(function.Parameters, parameter)
	}
	parts := splitTopLevel(tokens[openBody+1:len(tokens)-1], ";")
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 || len(parts[len(parts)-1]) == 0 {
		return failAt("function body requires a result expression", function.Span)
	}
	for _, part := range parts[:len(parts)-1] {
		if len(part) == 0 || lower(part[0]) != "let" {
			return failAt("function body statements must be let declarations", tokensSpan(part))
		}
		statement, statementErrors := parseLet(part)
		d = append(d, statementErrors...)
		function.Lets = append(function.Lets, statement.(*LetStatement))
	}
	result := parts[len(parts)-1]
	if lower(result[0]) == "let" {
		return failAt("function body requires a result after local declarations", tokensSpan(result))
	}
	if isTabular(result) {
		function.Pipeline = d.pipeline(result)
	} else {
		function.Result = d.expr(result)
	}
	return function, d
}
