package value

import (
	"strconv"
	"unicode/utf8"
)

// Terms are the maximal runs of ASCII letters and digits and non-ASCII
// bytes in a value's text, the units the has operators match. The term
// index stores their hashes, with ASCII letters folded to lowercase.

func termByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

const (
	fnvOffset = 14695981039346656037
	fnvPrime  = 1099511628211
)

// TermHash hashes a term, folding ASCII letters to lowercase.
func TermHash(term []byte) uint64 {
	h := uint64(fnvOffset)
	for _, c := range term {
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		h = (h ^ uint64(c)) * fnvPrime
	}
	return h
}

// AppendTextTerms appends the hashes of the terms in text.
func AppendTextTerms(dst []uint64, text []byte) []uint64 {
	start := -1
	for i := 0; i <= len(text); i++ {
		if i < len(text) && termByte(text[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			dst = append(dst, TermHash(text[start:i]))
			start = -1
		}
	}
	return dst
}

// AppendJSONTerms appends the hashes of the terms in JSON text as its
// strings read once decoded.
func AppendJSONTerms(dst []uint64, data []byte, scratch []byte) ([]uint64, []byte) {
	token := scratch[:0]
	flush := func() {
		if len(token) > 0 {
			dst = append(dst, TermHash(token))
			token = token[:0]
		}
	}
	inString := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch {
		case inString && c == '\\' && i+1 < len(data):
			i++
			if data[i] != 'u' || i+4 >= len(data) {
				// Every other escape decodes to punctuation or a control
				// character, which ends a term.
				flush()
				continue
			}
			r, err := strconv.ParseUint(string(data[i+1:i+5]), 16, 32)
			i += 4
			if err != nil {
				flush()
				continue
			}
			if r >= 0x80 || r < 0x80 && termByte(byte(r)) {
				token = utf8.AppendRune(token, rune(r))
			} else {
				flush()
			}
		case c == '"':
			flush()
			inString = !inString
		case termByte(c):
			token = append(token, c)
		default:
			flush()
		}
	}
	flush()
	return dst, token
}

// NeedleTerms returns the hashes of the terms that text containing needle
// must hold whole. A term at the start of needle counts only when the
// match starts on a term boundary (startBound), and likewise at the end.
// Terms with non-ASCII bytes are left out, since matching folds their
// case differently.
func NeedleTerms(needle string, startBound, endBound bool) []uint64 {
	var out []uint64
	start := -1
	for i := 0; i <= len(needle); i++ {
		if i < len(needle) && termByte(needle[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			whole := (start > 0 || startBound) && (i < len(needle) || endBound)
			term := needle[start:i]
			if whole && isASCIIText(term) {
				out = append(out, TermHash([]byte(term)))
			}
			start = -1
		}
	}
	return out
}

func isASCIIText(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
