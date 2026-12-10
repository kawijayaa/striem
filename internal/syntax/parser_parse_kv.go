package syntax

// ParseKVOption is one name=value entry of a parse-kv with clause. Value is a
// string literal token or a bool identifier.
type ParseKVOption struct {
	Name  string
	Value Token
	Span  Span
}

// ParseKVSpec is the typed body of parse-kv. Keys use ParseColumn items.
type ParseKVSpec struct {
	Source  Expression
	Keys    []ParseItem
	Options []ParseKVOption
}

func (ParseKVSpec) operatorBody() {}

func parseParseKV(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := ParseKVSpec{}
	var d diagnostics
	failWith := func(message string, span Span) (OperatorBody, []ParseError) {
		return spec, d.fail("KQLP0351", message, span)
	}
	as := topLevelKeyword(tokens, "as")
	if as <= 0 || as+1 >= len(tokens) || tokens[as+1].Text != "(" {
		return failWith("parse-kv requires an expression followed by as (keys)", op.Span)
	}
	spec.Source = d.expr(tokens[:as])
	close := matchingClose(tokens, as+1)
	if close < 0 {
		return failWith("parse-kv key list is not closed", tokens[as+1].Span)
	}
	if close == as+2 {
		return failWith("parse-kv requires at least one key", tokens[as+1].Span)
	}
	for _, part := range splitTopLevel(tokens[as+2:close], ",") {
		if len(spec.Keys) >= maxParsePatternItems {
			return failWith("parse-kv key list exceeds 256 keys", tokensSpan(part))
		}
		item := ParseItem{Kind: ParseColumn, Span: tokensSpan(part)}
		nameTokens := part
		if colon := topLevelToken(part, ":"); colon >= 0 {
			if colon+2 != len(part) || part[colon+1].Kind != IdentifierToken {
				return failWith("parse-kv key type requires a scalar type name", item.Span)
			}
			item.Type, nameTokens = part[colon+1].Text, part[:colon]
		}
		name, valid := declarationName(nameTokens)
		if !valid {
			return failWith("parse-kv key requires an identifier", item.Span)
		}
		item.Name = name
		spec.Keys = append(spec.Keys, item)
	}
	rest := tokens[close+1:]
	if len(rest) == 0 {
		return spec, d
	}
	if lower(rest[0]) != "with" || len(rest) < 2 || rest[1].Text != "(" || matchingClose(rest, 1) != len(rest)-1 {
		return failWith("parse-kv options require with (name=value, ...)", tokensSpan(rest))
	}
	for _, part := range splitList(rest[2:len(rest)-1], ",") {
		if len(part) != 3 || part[0].Kind != IdentifierToken || part[1].Text != "=" || (part[2].Kind != StringToken && part[2].Kind != IdentifierToken) {
			return failWith("parse-kv option requires name=value", tokensSpan(part))
		}
		spec.Options = append(spec.Options, ParseKVOption{Name: lower(part[0]), Value: part[2], Span: tokensSpan(part)})
	}
	return spec, d
}
