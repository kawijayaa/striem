package value

import (
	"errors"
	"math"
	"sort"
	"strconv"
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

func (p *jsonParser) value(depth int) (any, error) {
	if depth > MaxDepth {
		return nil, errors.New("JSON nesting is too deep")
	}
	if p.pos >= len(p.data) {
		return nil, errSyntax
	}
	switch c := p.data[p.pos]; {
	case c == '{':
		p.pos++
		bag := Bag{}
		p.space()
		if p.pos < len(p.data) && p.data[p.pos] == '}' {
			p.pos++
			return bag, nil
		}
		for {
			p.space()
			if p.pos >= len(p.data) || p.data[p.pos] != '"' {
				return nil, errSyntax
			}
			key, err := p.str()
			if err != nil {
				return nil, err
			}
			p.space()
			if p.pos >= len(p.data) || p.data[p.pos] != ':' {
				return nil, errSyntax
			}
			p.pos++
			p.space()
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			bag[key] = v
			p.space()
			if p.pos >= len(p.data) {
				return nil, errSyntax
			}
			if p.data[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.data[p.pos] == '}' {
				p.pos++
				return bag, nil
			}
			return nil, errSyntax
		}
	case c == '[':
		p.pos++
		items := []any{}
		p.space()
		if p.pos < len(p.data) && p.data[p.pos] == ']' {
			p.pos++
			return items, nil
		}
		for {
			p.space()
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
			p.space()
			if p.pos >= len(p.data) {
				return nil, errSyntax
			}
			if p.data[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.data[p.pos] == ']' {
				p.pos++
				return items, nil
			}
			return nil, errSyntax
		}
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
	start := p.pos
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		if c == '"' {
			s := string(p.data[start:p.pos])
			p.pos++
			if !utf8.ValidString(s) {
				return toValidUTF8(s), nil
			}
			return s, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", errSyntax
		}
		p.pos++
	}
	buf := append([]byte(nil), p.data[start:p.pos]...)
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		switch {
		case c == '"':
			p.pos++
			s := string(buf)
			if !utf8.ValidString(s) {
				s = toValidUTF8(s)
			}
			return s, nil
		case c == '\\':
			p.pos++
			if p.pos >= len(p.data) {
				return "", errSyntax
			}
			e := p.data[p.pos]
			p.pos++
			switch e {
			case '"', '\\', '/':
				buf = append(buf, e)
			case 'b':
				buf = append(buf, '\b')
			case 'f':
				buf = append(buf, '\f')
			case 'n':
				buf = append(buf, '\n')
			case 'r':
				buf = append(buf, '\r')
			case 't':
				buf = append(buf, '\t')
			case 'u':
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
			default:
				return "", errSyntax
			}
		case c < 0x20:
			return "", errSyntax
		default:
			buf = append(buf, c)
			p.pos++
		}
	}
	return "", errSyntax
}

func (p *jsonParser) hex4() (rune, bool) {
	if p.pos+4 > len(p.data) {
		return 0, false
	}
	var r rune
	for _, c := range p.data[p.pos : p.pos+4] {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			r |= rune(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	p.pos += 4
	return r, true
}

func toValidUTF8(s string) string {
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
func (b Bag) Keys() []string {
	keys := make([]string, 0, len(b))
	for k := range b {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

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
		p.pos++
		closing := byte('}')
		if c == '[' {
			closing = ']'
		}
		p.space()
		if p.pos < len(p.data) && p.data[p.pos] == closing {
			p.pos++
			return true
		}
		for {
			p.space()
			if c == '{' {
				if p.pos >= len(p.data) || p.data[p.pos] != '"' || !p.skipString() {
					return false
				}
				p.space()
				if p.pos >= len(p.data) || p.data[p.pos] != ':' {
					return false
				}
				p.pos++
				p.space()
			}
			if !p.skip(depth + 1) {
				return false
			}
			p.space()
			if p.pos >= len(p.data) {
				return false
			}
			if p.data[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.data[p.pos] == closing {
				p.pos++
				return true
			}
			return false
		}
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
	if p.pos >= len(p.data) || p.data[p.pos] != '{' {
		return false, nil
	}
	p.pos++
	p.space()
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		return true, nil
	}
	for {
		p.space()
		if p.pos >= len(p.data) || p.data[p.pos] != '"' {
			return true, errSyntax
		}
		key, err := p.str()
		if err != nil {
			return true, err
		}
		p.space()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return true, errSyntax
		}
		p.pos++
		p.space()
		start := p.pos
		if !p.skip(1) {
			return true, errSyntax
		}
		if err := visit(key, p.data[start:p.pos]); err != nil {
			return true, err
		}
		p.space()
		if p.pos >= len(p.data) {
			return true, errSyntax
		}
		if p.data[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.data[p.pos] == '}' {
			return true, nil
		}
		return true, errSyntax
	}
}

// LookupJSON finds the value at keys below the JSON document in data,
// without decoding anything else. String keys select object members;
// integer keys select array elements, counting from the end when negative.
func LookupJSON(data []byte, keys []any) ([]byte, bool) {
	for _, key := range keys {
		p := jsonParser{data: data}
		p.space()
		if p.pos >= len(p.data) {
			return nil, false
		}
		switch k := key.(type) {
		case string:
			if p.data[p.pos] != '{' {
				return nil, false
			}
			found, ok := p.member(k)
			if !ok {
				return nil, false
			}
			data = found
		case int64:
			if p.data[p.pos] != '[' {
				return nil, false
			}
			found, ok := p.element(k)
			if !ok {
				return nil, false
			}
			data = found
		default:
			return nil, false
		}
	}
	return data, true
}

func (p *jsonParser) member(key string) ([]byte, bool) {
	p.pos++
	for {
		p.space()
		if p.pos >= len(p.data) || p.data[p.pos] == '}' {
			return nil, false
		}
		if p.data[p.pos] != '"' {
			return nil, false
		}
		start := p.pos + 1
		if !p.skipString() {
			return nil, false
		}
		raw := p.data[start : p.pos-1]
		match := false
		if bytesContainBackslash(raw) {
			decoded, err := (&jsonParser{data: p.data[start-1 : p.pos]}).str()
			match = err == nil && decoded == key
		} else {
			match = string(raw) == key
		}
		p.space()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return nil, false
		}
		p.pos++
		p.space()
		valueStart := p.pos
		if !p.skip(1) {
			return nil, false
		}
		if match {
			return p.data[valueStart:p.pos], true
		}
		p.space()
		if p.pos < len(p.data) && p.data[p.pos] == ',' {
			p.pos++
		}
	}
}

func (p *jsonParser) element(index int64) ([]byte, bool) {
	if index < 0 {
		// Negative indexes need the length first.
		count := int64(0)
		q := jsonParser{data: p.data, pos: p.pos + 1}
		for {
			q.space()
			if q.pos >= len(q.data) || q.data[q.pos] == ']' {
				break
			}
			if !q.skip(1) {
				return nil, false
			}
			count++
			q.space()
			if q.pos < len(q.data) && q.data[q.pos] == ',' {
				q.pos++
			}
		}
		index += count
		if index < 0 {
			return nil, false
		}
	}
	p.pos++
	for i := int64(0); ; i++ {
		p.space()
		if p.pos >= len(p.data) || p.data[p.pos] == ']' {
			return nil, false
		}
		start := p.pos
		if !p.skip(1) {
			return nil, false
		}
		if i == index {
			return p.data[start:p.pos], true
		}
		p.space()
		if p.pos < len(p.data) && p.data[p.pos] == ',' {
			p.pos++
		}
	}
}

func bytesContainBackslash(b []byte) bool {
	for _, c := range b {
		if c == '\\' {
			return true
		}
	}
	return false
}
