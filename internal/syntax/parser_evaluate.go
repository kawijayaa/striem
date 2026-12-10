package syntax

// EvaluateSpec is the typed body of evaluate Plugin(Args) [: (Schema)].
// Wildcard records a leading * in the output schema.
type EvaluateSpec struct {
	Plugin    string
	Args      []Expression
	Schema    []ColumnDefinition
	Wildcard  bool
	HasSchema bool
	Span      Span
}

func (EvaluateSpec) operatorBody() {}

func parseEvaluate(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := EvaluateSpec{Span: op.Span}
	if len(tokens) < 3 || tokens[0].Kind != IdentifierToken || tokens[1].Text != "(" {
		return spec, fail("KQLP0353", "evaluate requires a plugin call", op.Span)
	}
	close := matchingClose(tokens, 1)
	if close < 0 {
		return spec, fail("KQLP0353", "evaluate plugin call is not closed", tokens[1].Span)
	}
	spec.Plugin = lower(tokens[0])
	if close > 2 {
		args, errs := parseExpressionList(tokens[2:close])
		if len(errs) > 0 {
			return spec, errs
		}
		spec.Args = args
	}
	rest := tokens[close+1:]
	if len(rest) == 0 {
		return spec, nil
	}
	if rest[0].Text != ":" || len(rest) < 3 || rest[1].Text != "(" || matchingClose(rest, 1) != len(rest)-1 {
		return spec, fail("KQLP0353", "evaluate output schema requires : (Name:type, ...)", tokensSpan(rest))
	}
	spec.HasSchema = true
	for i, part := range splitTopLevel(rest[2:len(rest)-1], ",") {
		if len(part) == 1 && part[0].Text == "*" && i == 0 {
			spec.Wildcard = true
			continue
		}
		column, problem := columnDefinition(part)
		if problem != "" {
			return spec, fail("KQLP0353", "evaluate output schema column requires "+problem, tokensSpan(part))
		}
		spec.Schema = append(spec.Schema, column)
	}
	return spec, nil
}
