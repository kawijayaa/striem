package value

import (
	"bytes"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// MaxDepth bounds JSON nesting, so hostile input cannot exhaust the stack.
const MaxDepth = 256

var errSyntax = errors.New("invalid JSON")

// ParseJSON decodes one JSON document. Integers that fit in int64 become
// int64; other numbers become float64; objects become Bag.
func ParseJSON(data []byte) (any, error) {
	p := jsonParser{data: data}
	p.space()
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.pos != len(p.data) {
		return nil, errSyntax
	}
	return v, nil
}

// ParseJSONString decodes text as JSON.
func ParseJSONString(text string) (any, error) { return ParseJSON([]byte(text)) }

type jsonParser struct {
	data []byte
	pos  int
}

func (p *jsonParser) space() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

// at reports whether the next byte is c.
func (p *jsonParser) at(c byte) bool { return p.pos < len(p.data) && p.data[p.pos] == c }

// list reads the members of the object or array that opens at p.pos and
// closes with closing, calling item to read each one. It stops at the
// first error item returns.
func (p *jsonParser) list(closing byte, item func() error) error {
	p.pos++
	p.space()
	if p.at(closing) {
		p.pos++
		return nil
	}
	for {
		p.space()
		if err := item(); err != nil {
			return err
		}
		p.space()
		switch {
		case p.at(','):
			p.pos++
		case p.at(closing):
			p.pos++
			return nil
		default:
			return errSyntax
		}
	}
}

// key reads an object member's key and the colon after it.
func (p *jsonParser) key() (string, error) {
	if !p.at('"') {
		return "", errSyntax
	}
	key, err := p.str()
	if err == nil && !p.colon() {
		err = errSyntax
	}
	return key, err
}

// colon reads the colon after a key and the space around it.
func (p *jsonParser) colon() bool {
	p.space()
	if !p.at(':') {
		return false
	}
	p.pos++
	p.space()
	return true
}

func (p *jsonParser) value(depth int) (any, error) {
	if depth > MaxDepth {
		return nil, errors.New("JSON nesting is too deep")
	}
	if p.pos >= len(p.data) {
		return nil, errSyntax
	}
	switch c := p.data[p.pos]; {
	case c == '{':
		bag := Bag{}
		err := p.list('}', func() error {
			key, err := p.key()
			if err == nil {
				bag[key], err = p.value(depth + 1)
			}
			return err
		})
		return bag, err
	case c == '[':
		items := []any{}
		err := p.list(']', func() error {
			v, err := p.value(depth + 1)
			items = append(items, v)
			return err
		})
		return items, err
	case c == '"':
		return p.str()
	case c == 't':
		return p.literal("true", true)
	case c == 'f':
		return p.literal("false", false)
	case c == 'n':
		return p.literal("null", nil)
	case c == '-' || (c >= '0' && c <= '9'):
		return p.number()
	}
	return nil, errSyntax
}

func (p *jsonParser) literal(text string, v any) (any, error) {
	if len(p.data)-p.pos < len(text) || string(p.data[p.pos:p.pos+len(text)]) != text {
		return nil, errSyntax
	}
	p.pos += len(text)
	return v, nil
}

func (p *jsonParser) number() (any, error) {
	start := p.pos
	if p.data[p.pos] == '-' {
		p.pos++
	}
	digits := p.pos
	for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == digits || (p.data[digits] == '0' && p.pos-digits > 1) {
		return nil, errSyntax
	}
	integral := true
	if p.pos < len(p.data) && p.data[p.pos] == '.' {
		integral = false
		p.pos++
		fraction := p.pos
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
		if p.pos == fraction {
			return nil, errSyntax
		}
	}
	if p.pos < len(p.data) && (p.data[p.pos] == 'e' || p.data[p.pos] == 'E') {
		integral = false
		p.pos++
		if p.pos < len(p.data) && (p.data[p.pos] == '+' || p.data[p.pos] == '-') {
			p.pos++
		}
		exponent := p.pos
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
		if p.pos == exponent {
			return nil, errSyntax
		}
	}
	text := string(p.data[start:p.pos])
	if integral {
		if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			return n, nil
		}
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return nil, errSyntax
	}
	return f, nil
}

func (p *jsonParser) str() (string, error) {
	p.pos++ // opening quote
	// Once an escape appears, buf holds the decoded text before start.
	var buf []byte
	start := p.pos
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		if c < 0x20 {
			return "", errSyntax
		}
		if c == '"' {
			s := string(p.data[start:p.pos])
			if buf != nil {
				s = string(append(buf, p.data[start:p.pos]...))
			}
			p.pos++
			return toValidUTF8(s), nil
		}
		p.pos++
		if c != '\\' {
			continue
		}
		buf = append(buf, p.data[start:p.pos-1]...)
		if p.pos >= len(p.data) {
			return "", errSyntax
		}
		e := p.data[p.pos]
		p.pos++
		// The one-character escapes, and the characters they stand for.
		if k := strings.IndexByte(`"\/bfnrt`, e); k >= 0 {
			buf = append(buf, "\"\\/\b\f\n\r\t"[k])
		} else if e != 'u' {
			return "", errSyntax
		} else {
			r, ok := p.hex4()
			if !ok {
				return "", errSyntax
			}
			if utf16.IsSurrogate(r) {
				if p.pos+6 <= len(p.data) && p.data[p.pos] == '\\' && p.data[p.pos+1] == 'u' {
					p.pos += 2
					r2, ok := p.hex4()
					if !ok {
						return "", errSyntax
					}
					r = utf16.DecodeRune(r, r2)
				} else {
					r = utf8.RuneError
				}
			}
			buf = utf8.AppendRune(buf, r)
		}
		start = p.pos
	}
	return "", errSyntax
}

func (p *jsonParser) hex4() (rune, bool) {
	if p.pos+4 > len(p.data) {
		return 0, false
	}
	r, err := strconv.ParseUint(string(p.data[p.pos:p.pos+4]), 16, 32)
	p.pos += 4
	return rune(r), err == nil
}

// toValidUTF8 replaces each byte of s that is not valid UTF-8 with U+FFFD.
func toValidUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	b := make([]byte, 0, len(s))
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		b = utf8.AppendRune(b, r)
		s = s[n:]
	}
	return string(b)
}

// AppendJSON writes v as JSON. Bag keys are sorted; datetimes and timespans
// are written as strings; non-finite reals as "NaN", "Infinity" or
// "-Infinity".
func AppendJSON(b []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...)
	case bool:
		return strconv.AppendBool(b, x)
	case int64:
		return strconv.AppendInt(b, x, 10)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return AppendQuoted(b, FormatReal(x))
		}
		return append(b, FormatReal(x)...)
	case string:
		return AppendQuoted(b, x)
	case DatetimeValue:
		return AppendQuoted(b, FormatDatetime(x))
	case TimespanValue:
		return AppendQuoted(b, FormatTimespan(x))
	case Bag:
		keys := x.Keys()
		b = append(b, '{')
		for i, k := range keys {
			if i > 0 {
				b = append(b, ',')
			}
			b = AppendQuoted(b, k)
			b = append(b, ':')
			b = AppendJSON(b, x[k])
		}
		return append(b, '}')
	case []any:
		b = append(b, '[')
		for i, item := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = AppendJSON(b, item)
		}
		return append(b, ']')
	}
	return append(b, "null"...)
}

// Keys returns the bag's keys in sorted order.
func (b Bag) Keys() []string { return slices.Sorted(maps.Keys(b)) }

// JSON renders v as JSON text.
func JSON(v any) string { return string(AppendJSON(nil, v)) }

const hexDigits = "0123456789abcdef"

// AppendQuoted writes s as a JSON string.
func AppendQuoted(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '"', '\\':
				b = append(b, '\\', c)
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b = append(b, s[start:i]...)
			b = append(b, `�`...)
			i += size
			start = i
			continue
		}
		if r == ' ' || r == ' ' {
			b = append(b, s[start:i]...)
			b = append(b, '\\', 'u', '2', '0', '2', hexDigits[r&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}

// SkipJSON returns the length of the JSON value at the start of data, after
// any leading space, or -1 if it is malformed.
func SkipJSON(data []byte) int {
	p := jsonParser{data: data}
	p.space()
	if !p.skip(0) {
		return -1
	}
	return p.pos
}

func (p *jsonParser) skip(depth int) bool {
	if depth > MaxDepth || p.pos >= len(p.data) {
		return false
	}
	switch c := p.data[p.pos]; c {
	case '{', '[':
		closing := byte('}')
		if c == '[' {
			closing = ']'
		}
		return p.list(closing, func() error {
			if c == '{' && !(p.at('"') && p.skipString() && p.colon()) {
				return errSyntax
			}
			return p.skipped(depth + 1)
		}) == nil
	case '"':
		return p.skipString()
	default:
		start := p.pos
		for p.pos < len(p.data) {
			switch p.data[p.pos] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return p.pos > start
			}
			p.pos++
		}
		return p.pos > start
	}
}

// skipped is skip for list items.
func (p *jsonParser) skipped(depth int) error {
	if !p.skip(depth) {
		return errSyntax
	}
	return nil
}

func (p *jsonParser) skipString() bool {
	p.pos++
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case '\\':
			p.pos += 2
		case '"':
			p.pos++
			return true
		default:
			p.pos++
		}
	}
	return false
}

// ObjectFields calls visit with each key and raw value of the JSON object in
// data, without decoding the values. It reports false if data is not an
// object.
func ObjectFields(data []byte, visit func(key string, raw []byte) error) (bool, error) {
	p := jsonParser{data: data}
	p.space()
	if !p.at('{') {
		return false, nil
	}
	return true, p.list('}', func() error {
		key, err := p.key()
		if err != nil {
			return err
		}
		start := p.pos
		if err := p.skipped(1); err != nil {
			return err
		}
		return visit(key, p.data[start:p.pos])
	})
}

// errFound ends a list once a lookup finds its member.
var errFound = errors.New("found")

// LookupJSON finds the value at keys below the JSON document in data,
// without decoding anything else. String keys select object members;
// integer keys select array elements, counting from the end when negative.
func LookupJSON(data []byte, keys []any) ([]byte, bool) {
	for _, key := range keys {
		p := jsonParser{data: data}
		p.space()
		ok := false
		switch k := key.(type) {
		case string:
			data, ok = p.member(k)
		case int64:
			data, ok = p.element(k)
		}
		if !ok {
			return nil, false
		}
	}
	return data, true
}

func (p *jsonParser) member(key string) ([]byte, bool) {
	if !p.at('{') {
		return nil, false
	}
	var found []byte
	err := p.list('}', func() error {
		start := p.pos
		if !p.at('"') || !p.skipString() {
			return errSyntax
		}
		raw := p.data[start+1 : p.pos-1]
		match := string(raw) == key
		if bytes.IndexByte(raw, '\\') >= 0 {
			decoded, err := (&jsonParser{data: p.data[start:p.pos]}).str()
			match = err == nil && decoded == key
		}
		if !p.colon() {
			return errSyntax
		}
		valueStart := p.pos
		if err := p.skipped(1); err != nil || !match {
			return err
		}
		found = p.data[valueStart:p.pos]
		return errFound
	})
	return found, err == errFound
}

func (p *jsonParser) element(index int64) ([]byte, bool) {
	if !p.at('[') {
		return nil, false
	}
	if index < 0 {
		// Negative indexes need the length first.
		q := *p
		err := q.list(']', func() error {
			index++
			return q.skipped(1)
		})
		if err != nil || index < 0 {
			return nil, false
		}
	}
	var found []byte
	err := p.list(']', func() error {
		start := p.pos
		if err := p.skipped(1); err != nil {
			return err
		}
		if index--; index >= 0 {
			return nil
		}
		found = p.data[start:p.pos]
		return errFound
	})
	return found, err == errFound
}
