package syntax

import "strings"

// parseSearchSpec parses [kind=CaseSensitivity] [in (Tables)] Predicate.
func parseSearchSpec(tokens []Token, span Span) (SearchSpec, []ParseError) {
	spec := SearchSpec{}
	if len(tokens) >= 3 && lower(tokens[0]) == "kind" && tokens[1].Text == "=" {
		switch lower(tokens[2]) {
		case "default", "case_insensitive":
		case "case_sensitive":
			spec.Kind = "case_sensitive"
		default:
			return spec, fail("KQLP0356", "search kind must be default, case_insensitive or case_sensitive", tokens[2].Span)
		}
		tokens = tokens[3:]
	}
	if len(tokens) >= 2 && lower(tokens[0]) == "in" && tokens[1].Text == "(" {
		names, rest, ok := parseTableList(tokens[1:])
		if !ok {
			return spec, fail("KQLP0356", "search in requires a parenthesized list of table names", tokens[1].Span)
		}
		spec.Tables, spec.HasTables, tokens = names, true, rest
	}
	if len(tokens) == 0 {
		return spec, fail("KQLP0356", "search requires a predicate", span)
	}
	if len(tokens) == 1 && tokens[0].Text == "*" {
		spec.Term = &StarExpression{Span: tokens[0].Span}
		return spec, nil
	}
	term, errs := parseExpressionTokens(tokens)
	spec.Term = term
	return spec, errs
}

// parseTableList parses "(" Name {"," Name} ")" starting at tokens[0],
// returning the names (with * patterns) and the tokens after ")".
func parseTableList(tokens []Token) ([]string, []Token, bool) {
	if len(tokens) < 2 || tokens[0].Text != "(" {
		return nil, tokens, false
	}
	close := matchingClose(tokens, 0)
	if close < 0 {
		return nil, tokens, false
	}
	var names []string
	for _, part := range splitTopLevel(tokens[1:close], ",") {
		var name strings.Builder
		for _, token := range part {
			name.WriteString(token.Text)
		}
		if name.Len() == 0 {
			return nil, tokens, false
		}
		names = append(names, name.String())
	}
	return names, tokens[close+1:], true
}

func parseFindSpec(tokens []Token, span Span) (FindSpec, []ParseError) {
	spec := FindSpec{WithSource: "source_"}
	failWith := func(message string, at Span) (FindSpec, []ParseError) {
		return spec, fail("KQLP0357", message, at)
	}
	if len(tokens) >= 3 && lower(tokens[0]) == "withsource" && tokens[1].Text == "=" {
		spec.WithSource, tokens = tokens[2].Text, tokens[3:]
	}
	if len(tokens) >= 1 && lower(tokens[0]) == "in" {
		names, rest, ok := parseTableList(tokens[1:])
		if !ok {
			return failWith("find in requires a parenthesized list of table names", tokens[0].Span)
		}
		spec.Tables, spec.HasTables, tokens = names, true, rest
		if len(tokens) == 0 || lower(tokens[0]) != "where" {
			return failWith("find in (...) requires where Predicate", span)
		}
	}
	if len(tokens) > 0 && lower(tokens[0]) == "where" {
		tokens = tokens[1:]
	}
	predicate, items, found := cutKeyword(tokens, "project-smart")
	if found && len(items) > 0 {
		return failWith("project-smart takes no columns", tokens[len(predicate)].Span)
	}
	if !found {
		predicate, items, spec.HasProject = cutKeyword(tokens, "project")
	}
	if spec.HasProject && len(items) == 0 {
		return failWith("find project requires columns", tokens[len(predicate)].Span)
	}
	for _, item := range splitList(items, ",") {
		switch {
		case len(item) == 3 && lower(item[0]) == "pack_all" && item[1].Text == "(" && item[2].Text == ")":
			spec.PackAll = true
		case len(item) == 1:
			spec.Project = append(spec.Project, FindColumn{Name: item[0].Text, Span: item[0].Span})
		case len(item) == 3 && item[1].Text == ":":
			spec.Project = append(spec.Project, FindColumn{Name: item[0].Text, Type: lower(item[2]), Span: tokensSpan(item)})
		default:
			return failWith("find project items are Column, Column:Type or pack_all()", tokensSpan(item))
		}
	}
	if len(predicate) == 0 {
		return failWith("find requires a predicate", span)
	}
	term, errs := parseExpressionTokens(predicate)
	spec.Term = term
	return spec, errs
}
