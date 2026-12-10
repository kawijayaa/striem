package syntax

// parseTopHitters parses top-hitters Count of Value [by Sum].
func parseTopHitters(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := TopHittersSpec{}
	var d diagnostics
	failWith := func(message string) (OperatorBody, []ParseError) {
		return spec, d.fail("KQLP0360", message, op.Span)
	}
	count, value, _ := cutKeyword(tokens, "of")
	if len(count) == 0 || len(value) == 0 {
		return failWith("top-hitters requires Count of Value")
	}
	spec.Count = d.expr(count)
	if before, by, found := cutKeyword(value, "by"); found {
		if len(by) == 0 {
			return failWith("top-hitters by requires an expression")
		}
		spec.By, value = d.expr(by), before
	}
	values := d.list(value)
	if len(values) != 1 {
		return failWith("top-hitters requires one value expression")
	}
	spec.Value = values[0]
	return spec, d
}

// parseTopNested parses [N] of Expr [with others = Const] by Aggregation
// [asc|desc] clauses separated by ", top-nested".
func parseTopNested(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := TopNestedSpec{}
	failWith := func(message string, span Span) (OperatorBody, []ParseError) {
		return spec, fail("KQLP0361", message, span)
	}
	var clauses [][]Token
	for i, part := range splitTopLevel(tokens, ",") {
		if i > 0 {
			if len(part) == 0 || lower(part[0]) != "top-nested" {
				// A comma inside an aggregation belongs to the previous clause.
				previous := clauses[len(clauses)-1]
				clauses[len(clauses)-1] = append(append(previous, Token{Kind: PunctuationToken, Text: ","}), part...)
				continue
			}
			part = part[1:]
		}
		clauses = append(clauses, part)
	}
	var d diagnostics
	for _, clause := range clauses {
		level := TopNestedLevel{Span: tokensSpan(clause)}
		count, rest, found := cutKeyword(clause, "of")
		if !found {
			return failWith("a top-nested clause requires of Expr", level.Span)
		}
		if len(count) > 0 {
			level.Count = d.expr(count)
		}
		valueTokens, aggregation, _ := cutKeyword(rest, "by")
		if len(valueTokens) == 0 || len(aggregation) == 0 {
			return failWith("a top-nested clause requires by Aggregation", level.Span)
		}
		if before, others, found := cutKeyword(valueTokens, "with"); found {
			if len(others) < 3 || lower(others[0]) != "others" || others[1].Text != "=" {
				return failWith("top-nested requires with others = Value", level.Span)
			}
			level.Others, valueTokens = d.expr(others[2:]), before
		}
		if n := len(aggregation); n > 1 && (lower(aggregation[n-1]) == "asc" || lower(aggregation[n-1]) == "desc") {
			level.Ascending, aggregation = lower(aggregation[n-1]) == "asc", aggregation[:n-1]
		}
		values, aggregates := d.list(valueTokens), d.list(aggregation)
		if len(values) != 1 || len(aggregates) != 1 {
			return failWith("a top-nested clause has one value and one aggregation", level.Span)
		}
		level.Value, level.Aggregation = values[0], aggregates[0]
		spec.Levels = append(spec.Levels, level)
	}
	return spec, d
}
