package store

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/next/internal/value"
)

// MayContainFold reports whether row i's value, as text, could contain
// lowerNeedle, a lowercase SafeNeedle, compared ASCII case-insensitively.
// It never returns false for a row that contains it.
func (c *StoredColumn) MayContainFold(i int, lowerNeedle string) bool {
	return EncodedMayContainFold(c.Raw(i), lowerNeedle)
}

// EncodedMayContainFold is MayContainFold for one encoded value.
func EncodedMayContainFold(raw []byte, lowerNeedle string) bool {
	if len(raw) == 0 {
		return false
	}
	payload := raw[1:]
	switch raw[0] {
	case tagString:
		return IndexFold(payload, lowerNeedle) >= 0
	case tagJSON:
		// Ingestion stores JSON as value.AppendJSON writes it, apart from
		// key order, so the needle appears in it if in the value's text.
		return IndexFold(payload, lowerNeedle) >= 0
	case tagLong:
		if !onlyChars(lowerNeedle, "0123456789-") {
			return false
		}
		n, _ := binary.Varint(payload)
		var buf [24]byte
		return IndexFold(strconv.AppendInt(buf[:0], n, 10), lowerNeedle) >= 0
	case tagReal:
		if !onlyChars(lowerNeedle, "0123456789-+.enaify") {
			return false
		}
		v, err := Decode(raw, value.Real)
		if err != nil {
			return true
		}
		f, _ := v.(float64)
		return IndexFold([]byte(value.FormatReal(f)), lowerNeedle) >= 0 || IndexFold(value.AppendJSON(nil, f), lowerNeedle) >= 0
	case tagTrue:
		return IndexFold([]byte("true"), lowerNeedle) >= 0
	case tagFalse:
		return IndexFold([]byte("false"), lowerNeedle) >= 0
	}
	return true
}

// IndexFold finds lowerNeedle, which must be lowercase ASCII, in data,
// comparing ASCII letters case-insensitively.
func IndexFold(data []byte, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return 0
	}
	first := lowerNeedle[0]
	upper := first
	if first >= 'a' && first <= 'z' {
		upper = first - 32
	}
	last := len(data) - n + 1
	// next finds the next start candidate at or after i, keeping the
	// positions of both cases so each byte is scanned once per case.
	lowerAt, upperAt := -2, -2
	if upper == first {
		upperAt = -1
	}
	for i := 0; i < last; {
		if lowerAt != -1 && lowerAt < i {
			if j := bytes.IndexByte(data[i:last], first); j >= 0 {
				lowerAt = i + j
			} else {
				lowerAt = -1
			}
		}
		if upperAt != -1 && upperAt < i {
			if j := bytes.IndexByte(data[i:last], upper); j >= 0 {
				upperAt = i + j
			} else {
				upperAt = -1
			}
		}
		switch {
		case lowerAt < 0 && upperAt < 0:
			return -1
		case lowerAt < 0:
			i = upperAt
		case upperAt < 0:
			i = lowerAt
		default:
			i = min(lowerAt, upperAt)
		}
		k := 1
		for ; k < n; k++ {
			c := data[i+k]
			if c >= 'A' && c <= 'Z' {
				c += 32
			}
			if c != lowerNeedle[k] {
				break
			}
		}
		if k == n {
			return i
		}
		i++
	}
	return -1
}

// MatchText reports whether match accepts the text of row i's value or,
// for objects and arrays, the JSON text it is written as. JSON is matched
// in place unless it holds escapes.
func (c *StoredColumn) MatchText(i int, match func(string) bool) bool {
	return EncodedMatchText(c.Raw(i), match)
}

// EncodedMatchText is MatchText for one encoded value.
func EncodedMatchText(raw []byte, match func(string) bool) bool {
	if len(raw) == 0 {
		return false
	}
	payload := raw[1:]
	switch raw[0] {
	case tagString:
		return match(unsafeString(payload))
	case tagJSON:
		// Escapes could make in-place text match where the decoded
		// value does not.
		if bytes.IndexByte(payload, '\\') < 0 {
			return match(unsafeString(payload))
		}
	}
	v, err := Decode(raw, value.Dynamic)
	if err != nil {
		return false
	}
	return match(value.ToString(v))
}

func onlyChars(s, chars string) bool {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(chars, s[i]) < 0 {
			return false
		}
	}
	return true
}
