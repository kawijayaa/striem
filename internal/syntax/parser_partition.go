package syntax

// parsePartition parses partition [hints] by Column ( SubQuery ) and the
// legacy by Column { SubQueryWithSource } form.
func parsePartition(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := PartitionSpec{Strategy: "legacy"}
	var d diagnostics
	failWith := func(message string, span Span) (OperatorBody, []ParseError) {
		return spec, d.fail("KQLP0358", message, span)
	}
	for len(tokens) >= 5 && lower(tokens[0]) == "hint" && tokens[1].Text == "." && tokens[3].Text == "=" {
		if lower(tokens[2]) == "strategy" {
			switch lower(tokens[4]) {
			case "legacy", "native", "shuffle":
				spec.Strategy = lower(tokens[4])
			default:
				return failWith("partition hint.strategy must be legacy, native or shuffle", tokens[4].Span)
			}
		}
		tokens = tokens[5:]
	}
	if len(tokens) < 4 || lower(tokens[0]) != "by" || tokens[1].Kind != IdentifierToken {
		return failWith("partition requires by Column followed by a subquery", op.Span)
	}
	spec.Key, tokens = tokens[1].Text, tokens[2:]
	if tokens[0].Text != "(" && tokens[0].Text != "{" {
		return failWith("partition subquery must be in parentheses or braces", tokens[0].Span)
	}
	close := matchingClose(tokens, 0)
	if close != len(tokens)-1 || close < 2 {
		return failWith("partition subquery must end the operator", tokens[0].Span)
	}
	inner := tokens[1:close]
	spec.WithSource = tokens[0].Text == "{"
	if spec.WithSource && spec.Strategy != "legacy" {
		return failWith("a partition subquery with its own source requires the legacy strategy", tokens[0].Span)
	}
	if spec.WithSource {
		spec.Body = d.pipeline(inner)
		return spec, d
	}
	// The implicit source is the partition: parse the operators alone.
	spec.Body = &Pipeline{Span: tokensSpan(inner)}
	for _, part := range splitTopLevel(inner, "|") {
		if len(part) == 0 {
			return spec, fail("KQLP0358", "missing query operator in partition subquery", tokensSpan(inner))
		}
		operator, operatorErrs := parseOperator(part)
		d = append(d, operatorErrs...)
		spec.Body.Operators = append(spec.Body.Operators, operator)
	}
	return spec, d
}
