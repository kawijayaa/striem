package syntax

// parseScan parses the scan operator body.
func parseScan(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	spec := ScanSpec{}
	failWith := func(message string, span Span) (OperatorBody, []ParseError) {
		return spec, fail("KQLP0359", message, span)
	}
	if len(tokens) >= 3 && lower(tokens[0]) == "with_match_id" && tokens[1].Text == "=" {
		if tokens[2].Kind != IdentifierToken {
			return failWith("with_match_id requires a column name", tokens[2].Span)
		}
		spec.MatchID, tokens = tokens[2].Text, tokens[3:]
	}
	var d diagnostics
	if len(tokens) >= 2 && lower(tokens[0]) == "declare" && tokens[1].Text == "(" {
		close := matchingClose(tokens, 1)
		if close < 0 {
			return failWith("unclosed scan declare", tokens[1].Span)
		}
		for _, part := range splitTopLevel(tokens[2:close], ",") {
			if len(part) < 3 || part[0].Kind != IdentifierToken || part[1].Text != ":" || part[2].Kind != IdentifierToken ||
				len(part) > 3 && (part[3].Text != "=" || len(part) < 5) {
				return failWith("scan declarations are Name:type [= default]", tokensSpan(part))
			}
			declare := ScanDeclare{Name: part[0].Text, Type: lower(part[2]), Span: tokensSpan(part)}
			if len(part) > 3 {
				if declare.Default = d.expr(part[4:]); len(d) > 0 {
					return spec, d
				}
			}
			spec.Declares = append(spec.Declares, declare)
		}
		tokens = tokens[close+1:]
	}
	if len(tokens) < 3 || lower(tokens[0]) != "with" || tokens[1].Text != "(" || matchingClose(tokens, 1) != len(tokens)-1 {
		return failWith("scan requires with (step ...; ...)", op.Span)
	}
	for _, part := range splitTopLevel(tokens[2:len(tokens)-1], ";") {
		if len(part) == 0 {
			continue
		}
		step := ScanStep{Output: "all", Span: tokensSpan(part)}
		if len(part) < 4 || lower(part[0]) != "step" || part[1].Kind != IdentifierToken {
			return failWith("a scan step is step Name: Condition [=> assignments]", step.Span)
		}
		step.Name, part = part[1].Text, part[2:]
		if len(part) >= 3 && lower(part[0]) == "output" && part[1].Text == "=" {
			switch lower(part[2]) {
			case "all", "last", "none":
				step.Output = lower(part[2])
			default:
				return failWith("scan step output must be all, last or none", part[2].Span)
			}
			part = part[3:]
		}
		if len(part) < 2 || part[0].Text != ":" {
			return failWith("a scan step needs : Condition", step.Span)
		}
		part = part[1:]
		// The lexer has no => token, so the arrow is = followed by >.
		condition := part
		if arrow := topLevelIndex(part, func(i int) bool {
			return part[i].Text == "=" && i+1 < len(part) && part[i+1].Text == ">"
		}); arrow >= 0 {
			condition = part[:arrow]
			for _, assignment := range splitTopLevel(part[arrow+2:], ",") {
				if len(assignment) < 3 || assignment[0].Kind != IdentifierToken || assignment[1].Text != "=" {
					return failWith("scan assignments are Column = Value", tokensSpan(assignment))
				}
				value := d.expr(assignment[2:])
				step.Assignments = append(step.Assignments, &NamedExpression{Name: assignment[0].Text, Value: value, Span: tokensSpan(assignment)})
			}
		}
		if len(condition) == 0 {
			return failWith("a scan step needs a condition", step.Span)
		}
		step.Condition = d.expr(condition)
		spec.Steps = append(spec.Steps, step)
	}
	if len(spec.Steps) == 0 {
		return failWith("scan requires at least one step", op.Span)
	}
	return spec, d
}
