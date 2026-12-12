package syntax

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

var hyphenatedKeywords = map[string]struct{}{
	"assert-schema": {}, "external-data": {}, "graph-mark-components": {}, "graph-match": {},
	"graph-shortest-paths": {}, "graph-to-table": {}, "graph-where-edges": {},
	"graph-where-nodes": {}, "inline-external-table": {}, "macro-expand": {},
	"make-graph": {}, "make-series": {}, "materialized-view-combine": {}, "mv-apply": {}, "mv-expand": {},
	"parse-kv": {}, "parse-where": {}, "project-away": {}, "project-by-names": {},
	"project-keep": {}, "project-rename": {}, "project-reorder": {}, "project-smart": {},
	"granny-asc": {}, "granny-desc": {},
	"sample-distinct": {}, "top-hitters": {}, "top-nested": {},
}

var wordOperators = map[string]struct{}{
	"!between": {}, "!contains": {}, "!contains_cs": {}, "!containscs": {},
	"!endswith": {}, "!endswith_cs": {}, "!has": {}, "!has_cs": {},
	"!hasprefix": {}, "!hasprefix_cs": {}, "!hassuffix": {},
	"!hassuffix_cs": {}, "!in": {}, "!in~": {}, "!startswith": {},
	"!startswith_cs": {},
}

// Graph edge tokens such as -> and -- are left out: no graph operator
// runs here, and they split x<-1 and 2--1 wrongly.
var symbolicTokens = []string{
	"!in~", "!~", "=~", "==", "!=", "<>", "<=", ">=", "..",
}

// Lex tokenizes source using KQL's contextual-keyword model.
func Lex(source string) ([]Token, []LexError) {
	l := lexer{source: source, line: 1, column: 1}
	for l.skipTrivia(); l.offset < len(source); l.skipTrivia() {
		l.scanToken()
	}
	l.start = Span{Offset: l.offset, Line: l.line, Column: l.column}
	l.emit(EOFToken)
	return l.tokens, l.errors
}

type lexer struct {
	source       string
	offset       int
	line, column int
	start        Span // where the token being scanned starts
	tokens       []Token
	errors       []LexError
}

func (l *lexer) scanToken() {
	l.start = Span{Offset: l.offset, Line: l.line, Column: l.column}
	rest := l.source[l.offset:]
	if rest[0] == '#' && (l.offset == 0 || l.source[l.offset-1] == '\n') {
		l.advanceWhile(func(r rune) bool { return r != '\n' })
		l.emit(DirectiveToken)
		return
	}
	if l.scanString() {
		return
	}

	r, _ := utf8.DecodeRuneInString(rest)
	if isIdentifierStart(r) {
		l.scanIdentifier()
		return
	}
	// Only ASCII digits start numbers; other Unicode digits are invalid here
	// (scanNumber consumes ASCII digits, so it would never advance).
	if isDigit(r) || (r == '.' && len(rest) > 1 && isDigit(rune(rest[1]))) {
		l.scanNumber()
		return
	}
	for _, text := range symbolicTokens {
		if strings.HasPrefix(rest, text) {
			l.advanceBytes(len(text))
			l.emit(OperatorToken)
			return
		}
	}
	if r == '!' {
		end := l.runEnd(l.offset+1, func(r rune) bool { return isIdentifierContinue(r) || r == '~' })
		if _, ok := wordOperators[strings.ToLower(l.source[l.offset:end])]; ok {
			l.advanceBytes(end - l.offset)
			l.emit(OperatorToken)
			return
		}
	}

	l.advanceRune()
	switch {
	case strings.ContainsRune("()[]{},.;|:@", r):
		l.emit(PunctuationToken)
	case strings.ContainsRune("+-*/%=<>!", r):
		l.emit(OperatorToken)
	default:
		// A run of invalid characters is one error.
		l.advanceWhile(func(r rune) bool {
			return !unicode.IsSpace(r) && !isIdentifierStart(r) && !isDigit(r) && !strings.ContainsRune("()[]{},.;|:@+-*/%=<>!\"'`", r)
		})
		l.emit(InvalidToken)
		l.fail("invalid character")
	}
}

func (l *lexer) scanIdentifier() {
	l.advanceRune()
	l.advanceWhile(isIdentifierContinue)
	if strings.HasPrefix(l.source[l.offset:], "~") && strings.EqualFold(l.source[l.start.Offset:l.offset], "in") {
		l.advanceRune()
	}
	// Hyphens are part of a token only for grammar-defined compound keywords.
	if strings.HasPrefix(l.source[l.offset:], "-") {
		end := l.runEnd(l.offset, func(r rune) bool { return isIdentifierContinue(r) || r == '-' })
		if _, ok := hyphenatedKeywords[strings.ToLower(l.source[l.start.Offset:end])]; ok {
			l.advanceBytes(end - l.offset)
		}
	}
	l.emit(IdentifierToken)
}

func (l *lexer) scanNumber() {
	if rest := l.source[l.offset:]; len(rest) >= 2 && rest[0] == '0' && (rest[1] == 'x' || rest[1] == 'X') {
		l.advanceBytes(2)
		l.advanceWhile(isHex)
		l.emit(NumberToken)
		return
	}
	for seenDot := false; l.offset < len(l.source); l.advanceBytes(1) {
		c := l.source[l.offset]
		if c == '.' && !seenDot && !strings.HasPrefix(l.source[l.offset:], "..") {
			seenDot = true
		} else if !isDigit(rune(c)) {
			break
		}
	}
	if rest := l.source[l.offset:]; rest != "" && (rest[0] == 'e' || rest[0] == 'E') {
		l.advanceBytes(1)
		if rest = l.source[l.offset:]; rest != "" && (rest[0] == '+' || rest[0] == '-') {
			l.advanceBytes(1)
		}
		l.advanceWhile(isDigit)
	}
	// Timespan suffixes (d, h, m, s, ms, microsecond, tick, and aliases).
	l.advanceWhile(unicode.IsLetter)
	l.emit(NumberToken)
}

func (l *lexer) scanString() bool {
	prefix := l.offset
	if l.source[prefix] == 'h' || l.source[prefix] == 'H' {
		prefix++
	}
	verbatim := prefix < len(l.source) && l.source[prefix] == '@'
	if verbatim {
		prefix++
	}
	if prefix >= len(l.source) {
		return false
	}

	if rest := l.source[prefix:]; strings.HasPrefix(rest, "```") || strings.HasPrefix(rest, "~~~") {
		l.advanceBytes(prefix - l.offset + 3)
		if end := strings.Index(l.source[l.offset:], rest[:3]); end >= 0 {
			l.advanceBytes(end + 3)
		} else {
			l.advanceBytes(len(l.source) - l.offset)
			l.fail("unterminated multiline string")
		}
		l.emit(StringToken)
		return true
	}

	quote := l.source[prefix]
	if quote != '\'' && quote != '"' {
		return false
	}
	l.advanceBytes(prefix - l.offset + 1)
	terminated := false
	for !terminated && l.offset < len(l.source) && l.source[l.offset] != '\n' && l.source[l.offset] != '\r' {
		c := l.source[l.offset]
		l.advanceRune()
		switch {
		case c == quote && verbatim && strings.HasPrefix(l.source[l.offset:], string(quote)):
			l.advanceBytes(1) // a doubled quote inside a verbatim string
		case c == quote:
			terminated = true
		case c == '\\' && !verbatim && l.offset < len(l.source):
			l.advanceRune()
		}
	}
	l.emit(StringToken)
	if !terminated {
		l.fail("unterminated string")
	} else if _, err := DecodeString(l.source[l.start.Offset:l.offset]); err != nil {
		l.fail(err.Error())
	}
	return true
}

func (l *lexer) skipTrivia() {
	for l.offset < len(l.source) {
		r, _ := utf8.DecodeRuneInString(l.source[l.offset:])
		switch {
		case unicode.IsSpace(r) || (l.offset == 0 && r == '\ufeff'):
			l.advanceRune()
		case strings.HasPrefix(l.source[l.offset:], "//"):
			l.advanceWhile(func(r rune) bool { return r != '\n' })
		default:
			return
		}
	}
}

func (l *lexer) emit(kind TokenKind) {
	l.tokens = append(l.tokens, Token{Kind: kind, Text: l.source[l.start.Offset:l.offset], Span: l.span()})
}

func (l *lexer) fail(message string) {
	l.errors = append(l.errors, LexError{Message: message, Span: l.span()})
}

// span covers the current token so far.
func (l *lexer) span() Span {
	span := l.start
	span.Length = l.offset - span.Offset
	return span
}

func (l *lexer) advanceRune() {
	r, size := utf8.DecodeRuneInString(l.source[l.offset:])
	l.offset += size
	if r == '\n' {
		l.line++
		l.column = 1
	} else {
		l.column++
	}
}

func (l *lexer) advanceBytes(n int) {
	end := l.offset + n
	for l.offset < end {
		l.advanceRune()
	}
}

// runEnd returns the offset where the run of runes matching match that
// starts at from ends.
func (l *lexer) runEnd(from int, match func(rune) bool) int {
	for from < len(l.source) {
		r, size := utf8.DecodeRuneInString(l.source[from:])
		if !match(r) {
			break
		}
		from += size
	}
	return from
}

func (l *lexer) advanceWhile(match func(rune) bool) {
	l.advanceBytes(l.runEnd(l.offset, match) - l.offset)
}

func isIdentifierStart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r)
}

func isIdentifierContinue(r rune) bool {
	return isIdentifierStart(r) || unicode.IsDigit(r)
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func isHex(r rune) bool {
	return isDigit(r) || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}
