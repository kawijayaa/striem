package value

import (
	"bytes"
	"strconv"
	"unicode/utf8"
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

// SortedJSON reports whether raw, plain JSON as PlainJSON accepts, is
// exactly as AppendJSON writes its value: every object's keys strictly in
// byte order, valid UTF-8 and no characters AppendQuoted escapes.
func SortedJSON(raw []byte) bool {
	if !utf8.Valid(raw) || bytes.Contains(raw, []byte(" ")) || bytes.Contains(raw, []byte(" ")) {
		return false
	}
	end, ok := sortedValue(raw, 0)
	return ok && end == len(raw)
}

func sortedValue(d []byte, i int) (int, bool) {
	if i >= len(d) {
		return i, false
	}
	switch d[i] {
	case '{':
		i++
		if i < len(d) && d[i] == '}' {
			return i + 1, true
		}
		var prev []byte
		for first := true; ; first = false {
			if i >= len(d) || d[i] != '"' {
				return i, false
			}
			n := bytes.IndexByte(d[i+1:], '"')
			if n < 0 {
				return i, false
			}
			key := d[i+1 : i+1+n]
			if !first && bytes.Compare(prev, key) >= 0 {
				return i, false
			}
			prev = key
			i += n + 2
			if i >= len(d) || d[i] != ':' {
				return i, false
			}
			var ok bool
			if i, ok = sortedValue(d, i+1); !ok {
				return i, false
			}
			if i < len(d) && d[i] == ',' {
				i++
				continue
			}
			if i < len(d) && d[i] == '}' {
				return i + 1, true
			}
			return i, false
		}
	case '[':
		i++
		if i < len(d) && d[i] == ']' {
			return i + 1, true
		}
		for {
			var ok bool
			if i, ok = sortedValue(d, i); !ok {
				return i, false
			}
			if i < len(d) && d[i] == ',' {
				i++
				continue
			}
			if i < len(d) && d[i] == ']' {
				return i + 1, true
			}
			return i, false
		}
	case '"':
		n := bytes.IndexByte(d[i+1:], '"')
		if n < 0 {
			return i, false
		}
		return i + n + 2, true
	}
	j := i
	for j < len(d) && d[j] != ',' && d[j] != ']' && d[j] != '}' {
		j++
	}
	return j, j > i
}
