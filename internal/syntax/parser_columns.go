package syntax

func parseColumnSelection(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	var spec ExpressionSpec
	var d diagnostics
	if len(tokens) == 0 && op.Kind == "project-reorder" {
		return spec, nil
	}
	for _, part := range splitTopLevel(tokens, ",") {
		span := tokensSpan(part)
		order := ""
		if len(part) > 1 && op.Kind == "project-reorder" {
			switch lower(part[len(part)-1]) {
			case "asc", "desc", "granny-asc", "granny-desc":
				order = lower(part[len(part)-1])
				part = part[:len(part)-1]
			}
		}
		// A wildcard identifier is a contiguous sequence, not multiplication.
		if pattern, ok := contiguousPattern(part, true); ok {
			spec.Expressions = append(spec.Expressions, &ColumnPatternExpression{Pattern: pattern, Order: order, Span: span})
			continue
		}
		// Ordering an exact column cannot change its position within its match set.
		errors := len(d)
		expression := d.expr(part)
		if _, ok := expression.(*NameExpression); !ok && len(d) == errors {
			d.add("KQLP0340", "expected column name or wildcard pattern", span)
		}
		spec.Expressions = append(spec.Expressions, expression)
	}
	return spec, d
}
