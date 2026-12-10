package value

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PlainJSON reports whether raw, which must be valid JSON, is written as
// AppendJSON would write its value, apart from key order: no escapes, no
// whitespace outside strings and no numbers spelled another way.
func PlainJSON(raw []byte) bool {
	if bytes.IndexByte(raw, '\\') >= 0 {
		return false
	}
	inString := false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '"':
			inString = !inString
		case inString:
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			return false
		case c == '-' || c >= '0' && c <= '9':
			start := i
			for i < len(raw) && strings.IndexByte("+-.eE0123456789", raw[i]) >= 0 {
				i++
			}
			if unusualNumber(raw[start:i]) {
				return false
			}
			i--
		}
	}
	return true
}

// unusualNumber reports a JSON number that AppendJSON would write
// differently once decoded: another spelling of a real, -0, or an integer
// too long to be sure it fits.
func unusualNumber(token []byte) bool {
	if len(token) > 15 || string(token) == "-0" {
		return true
	}
	// Fractions and exponents must read back as FormatReal writes them.
	if !bytes.ContainsAny(token, ".eE") {
		return false
	}
	f, err := strconv.ParseFloat(string(token), 64)
	return err != nil || FormatReal(f) != string(token)
}

// SortedJSON reports whether raw, plain JSON as PlainJSON accepts, is
// exactly as AppendJSON writes its value: every object's keys strictly in
// byte order, valid UTF-8 and no characters AppendQuoted escapes.
func SortedJSON(raw []byte) bool {
	if !utf8.Valid(raw) || bytes.Contains(raw, []byte("\u2028")) || bytes.Contains(raw, []byte("\u2029")) {
		return false
	}
	p := jsonParser{data: raw}
	return p.sorted() && p.pos == len(raw)
}

// sorted skips one value, reporting false if an object's keys are not in
// strictly increasing byte order. Unlike skip, it does not limit depth.
func (p *jsonParser) sorted() bool {
	var err error
	switch {
	case p.at('{'):
		// previous stays nil until the first key; keys, even empty ones,
		// are slices of the data and so never nil.
		var previous []byte
		err = p.list('}', func() error {
			start := p.pos
			if !p.at('"') || !p.skipString() {
				return errSyntax
			}
			key := p.data[start+1 : p.pos-1]
			if previous != nil && bytes.Compare(previous, key) >= 0 || !p.colon() || !p.sorted() {
				return errSyntax
			}
			previous = key
			return nil
		})
	case p.at('['):
		err = p.list(']', func() error {
			if !p.sorted() {
				return errSyntax
			}
			return nil
		})
	default:
		return p.skip(0)
	}
	return err == nil
}
