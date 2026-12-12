package value

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Terms are the maximal runs of letters and digits in a value's text, the
// units the has operators match. Letters and digits are Unicode ones, with
// combining marks; bytes that are not valid UTF-8 count as letters. The
// term index stores term hashes, with ASCII letters folded to lowercase.

// IsTermRune reports whether r belongs inside a term.
func IsTermRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
	}
	return r == utf8.RuneError || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// decodeAt decodes the rune at text[i] without allocating.
func decodeAt[T string | []byte](text T, i int) (rune, int) {
	if c := text[i]; c < utf8.RuneSelf {
		return rune(c), 1
	}
	var buf [utf8.UTFMax]byte
	n := copy(buf[:], text[i:min(i+utf8.UTFMax, len(text))])
	return utf8.DecodeRune(buf[:n])
}

// TermAt reports whether the rune starting at text[i] belongs in a term.
func TermAt[T string | []byte](text T, i int) bool {
	r, _ := decodeAt(text, i)
	return IsTermRune(r)
}

// TermBefore reports whether the rune ending just before text[i] belongs
// in a term.
func TermBefore(text string, i int) bool {
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return IsTermRune(r)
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

// eachTerm calls visit with the bounds of each term in text.
func eachTerm[T string | []byte](text T, visit func(start, end int)) {
	start := -1
	for i := 0; i < len(text); {
		r, size := decodeAt(text, i)
		if IsTermRune(r) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			visit(start, i)
			start = -1
		}
		i += size
	}
	if start >= 0 {
		visit(start, len(text))
	}
}

// AppendTextTerms appends the hashes of the terms in text.
func AppendTextTerms(dst []uint64, text []byte) []uint64 {
	eachTerm(text, func(start, end int) { dst = append(dst, TermHash(text[start:end])) })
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
			if IsTermRune(rune(r)) && !(r >= 0xD800 && r <= 0xDFFF) {
				token = utf8.AppendRune(token, rune(r))
			} else {
				flush()
			}
		case c == '"':
			flush()
			inString = !inString
		case c >= utf8.RuneSelf:
			r, size := decodeAt(data, i)
			if IsTermRune(r) {
				token = append(token, data[i:i+size]...)
			} else {
				flush()
			}
			i += size - 1
		case IsTermRune(rune(c)):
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
	eachTerm(needle, func(start, end int) {
		whole := (start > 0 || startBound) && (end < len(needle) || endBound)
		if term := needle[start:end]; whole && !strings.ContainsFunc(term, func(r rune) bool { return r >= utf8.RuneSelf }) {
			out = append(out, TermHash([]byte(term)))
		}
	})
	return out
}
