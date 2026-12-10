package value

import (
	"bytes"
	"strconv"
)

// unusualNumbers reports JSON numbers that AppendJSON would write
// differently once decoded: other spellings of reals, -0, and integers
// too long to be sure they fit.
func unusualNumbers(data []byte) bool {
	inString := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			if c == '\\' {
				i++
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if c != '-' && (c < '0' || c > '9') {
			continue
		}
		start := i
		for i < len(data) && (data[i] == '-' || data[i] == '+' || data[i] == '.' || data[i] == 'e' || data[i] == 'E' || (data[i] >= '0' && data[i] <= '9')) {
			i++
		}
		token := data[start:i]
		i--
		if len(token) > 15 || string(token) == "-0" {
			return true
		}
		// Fractions and exponents must read back as FormatReal writes them.
		if bytes.ContainsAny(token, ".eE") {
			f, err := strconv.ParseFloat(string(token), 64)
			if err != nil || FormatReal(f) != string(token) {
				return true
			}
		}
	}
	return false
}

func hasSpaceOutsideStrings(data []byte) bool {
	inString := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case !inString && (c == ' ' || c == '\t' || c == '\n' || c == '\r'):
			return true
		}
	}
	return false
}

// PlainJSON reports whether raw, which must be valid JSON, is written as
// AppendJSON would write its value, apart from key order: no escapes, no
// whitespace outside strings and no numbers spelled another way.
func PlainJSON(raw []byte) bool {
	return bytes.IndexByte(raw, '\\') < 0 && !hasSpaceOutsideStrings(raw) && !unusualNumbers(raw)
}
