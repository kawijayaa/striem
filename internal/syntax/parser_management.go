package syntax

import "strings"

// ManagementCommand preserves a command header independently of its result
// pipeline. Only the documented table metadata forms are validated here;
// other commands remain opaque and require a command runtime.
type ManagementCommand struct {
	Kind  string
	Table string
	Span  Span
}

func (command *ManagementCommand) NodeSpan() Span { return command.Span }

func parseManagement(source Source, tokens []Token) (Source, []ParseError) {
	source.Kind = "management"
	command := &ManagementCommand{Span: source.Span}
	source.Command = command
	failWith := func(message string) (Source, []ParseError) {
		return source, fail("KQLP0250", message, source.Span)
	}
	if len(tokens) < 2 || tokens[1].Kind != IdentifierToken {
		return failWith("management command requires a command name after '.'")
	}
	command.Kind = lower(tokens[1])
	if command.Kind != "show" {
		return source, nil
	}
	if len(tokens) < 3 {
		return failWith("show requires a command target")
	}
	last := lower(tokens[len(tokens)-1])
	switch lower(tokens[2]) {
	case "tables":
		command.Kind = "show.tables"
		if len(tokens) == 3 {
			return source, nil
		}
		if last == "details" {
			command.Kind = "show.tables.details"
			return source, nil
		}
		if tokens[3].Text != "(" || last != ")" {
			return failWith("show tables accepts an optional parenthesized table list")
		}
		for _, part := range splitTopLevel(tokens[4:len(tokens)-1], ",") {
			if _, ok := managementName(part); !ok {
				return failWith("show tables requires table names separated by commas")
			}
		}
		return source, nil
	case "table":
		command.Kind = "show.table"
	default:
		return source, nil
	}
	if len(tokens) < 4 {
		return failWith("show table requires a table name")
	}
	formatAt := 4
	if tokens[3].Text == "[" {
		close := matchingClose(tokens, 3)
		if close < 0 {
			return failWith("show table requires a closed quoted table name")
		}
		formatAt = close + 1
	}
	if formatAt >= len(tokens) {
		return source, nil
	}
	format := lower(tokens[formatAt])
	if format != "schema" && format != "cslschema" && format != "kqlschema" {
		return source, nil
	}
	name, ok := managementName(tokens[3:formatAt])
	if !ok {
		return failWith("show table schema requires one table name")
	}
	command.Table = name
	command.Kind = "show.table.schema"
	tail := tokens[formatAt:]
	if len(tail) == 1 && format != "schema" {
		return source, nil
	}
	if len(tail) == 3 && format == "schema" && lower(tail[1]) == "as" && lower(tail[2]) == "json" {
		return source, nil
	}
	return failWith("expected cslschema, kqlschema or schema as json")
}

// managementName reads a table name: an identifier, a string, or a
// bracketed string name.
func managementName(tokens []Token) (string, bool) {
	if len(tokens) == 1 && tokens[0].Kind == StringToken {
		s, err := DecodeString(tokens[0].Text)
		return s, err == nil && s != ""
	}
	name, ok := declarationName(tokens)
	if ok && tokens[0].Text == "[" {
		s, err := DecodeString(name)
		return s, err == nil && strings.TrimSpace(s) != ""
	}
	return name, ok
}
