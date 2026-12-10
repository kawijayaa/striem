package engine

import (
	"strings"

	"github.com/kawijayaa/striem/next/internal/table"
	"github.com/kawijayaa/striem/next/internal/value"
)

// ContainsFilter is a stored column that can rule out rows whose text
// cannot contain a needle, without decoding them. lowerNeedle is a
// lowercase value.SafeNeedle; false means the row surely lacks it.
type ContainsFilter interface {
	// MayContainFold may also rule out rows lacking any of terms, the
	// hashes of terms that a matching text holds whole.
	MayContainFold(i int, lowerNeedle string, terms []uint64) bool
}

// needle is what a containment filter looks for.
type needle struct {
	lower string
	terms []uint64
}

// TextMatcher is a stored column that applies a matcher to each token of
// a row's text in place. For a value.SafeNeedle, which never spans
// tokens, the result equals matching the row's whole text.
type TextMatcher interface {
	MatchText(i int, match func(string) bool) bool
}

// textMatcher finds a TextMatcher below selections, ranges and
// concatenations, or returns nil.
func textMatcher(v table.Vector) func(int, func(string) bool) bool {
	switch x := v.(type) {
	case TextMatcher:
		return x.MatchText
	case *table.Selection:
		inner := textMatcher(x.Base)
		if inner == nil {
			return nil
		}
		return func(i int, m func(string) bool) bool {
			j := x.Indexes[i]
			return j >= 0 && inner(int(j), m)
		}
	case table.Range:
		inner := textMatcher(x.Base)
		if inner == nil {
			return nil
		}
		return func(i int, m func(string) bool) bool { return inner(x.Start+i, m) }
	case *table.Concat:
		parts := make([]func(int, func(string) bool) bool, len(x.Parts))
		for k, p := range x.Parts {
			if parts[k] = textMatcher(p); parts[k] == nil {
				if p.Len() == 0 {
					parts[k] = func(int, func(string) bool) bool { return false }
					continue
				}
				return nil
			}
		}
		return func(i int, m func(string) bool) bool {
			part, offset := x.Locate(i)
			return parts[part](offset, m)
		}
	}
	return nil
}

// containsFilter finds a ContainsFilter below selections, ranges and
// concatenations, or returns nil.
func containsFilter(v table.Vector) func(i int, n *needle) bool {
	switch x := v.(type) {
	case ContainsFilter:
		return func(i int, n *needle) bool { return x.MayContainFold(i, n.lower, n.terms) }
	case *table.Selection:
		inner := containsFilter(x.Base)
		if inner == nil {
			return nil
		}
		return func(i int, n *needle) bool {
			j := x.Indexes[i]
			return j >= 0 && inner(int(j), n)
		}
	case table.Range:
		inner := containsFilter(x.Base)
		if inner == nil {
			return nil
		}
		return func(i int, n *needle) bool { return inner(x.Start+i, n) }
	case *table.Concat:
		parts := make([]func(int, *needle) bool, len(x.Parts))
		for k, p := range x.Parts {
			if parts[k] = containsFilter(p); parts[k] == nil {
				if p.Len() == 0 {
					parts[k] = func(int, *needle) bool { return false }
					continue
				}
				return nil
			}
		}
		return func(i int, n *needle) bool {
			part, offset := x.Locate(i)
			return parts[part](offset, n)
		}
	}
	return nil
}

// prefilter wraps a string predicate on c, which must imply that c's text
// contains term case-insensitively, so rows that cannot contain it are
// rejected without decoding. negated predicates return true for them.
func prefilter(c *cexpr, op, term string, negated bool, match func(string) bool, out *cexpr) *cexpr {
	if c.vector == nil || (c.typ != value.String && c.typ != value.Dynamic) {
		return out
	}
	lower := strings.ToLower(term)
	if !value.SafeNeedle(lower) {
		return out
	}
	base := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(op), "!"), "not")
	base = strings.TrimSuffix(base, "_cs")
	// The has operators match at term boundaries, so the needle's terms
	// appear whole.
	start := base == "has" || base == "hasprefix"
	end := base == "has" || base == "hassuffix"
	want := &needle{lower: lower, terms: value.NeedleTerms(lower, start, end)}
	filter := containsFilter(c.vector)
	if filter == nil {
		return out
	}
	full := out.eval
	// Dynamic bags are matched token by token in place rather than
	// decoded and written out as JSON.
	if text := textMatcher(c.vector); text != nil && c.typ == value.Dynamic {
		full = func(i int) any { return text(i, match) != negated }
	}
	out.eval = func(i int) any {
		if !filter(i, want) {
			return negated
		}
		return full(i)
	}
	return out
}

// literalCore returns the longest run of a search term without wildcards.
func literalCore(term string) string {
	best := ""
	for _, part := range strings.Split(term, "*") {
		if len(part) > len(best) {
			best = part
		}
	}
	return best
}

// typeCanHold reports whether the text of a value of type t could contain
// lowerNeedle, judging by the characters each type is written with.
func typeCanHold(t value.Type, lowerNeedle string) bool {
	var chars string
	switch t {
	case value.Datetime:
		chars = "0123456789-:.tz"
	case value.Timespan:
		chars = "0123456789-:."
	case value.Long, value.Int:
		chars = "0123456789-"
	case value.Real, value.Decimal:
		chars = "0123456789-+.enaify"
	case value.Bool:
		chars = "truefals"
	default:
		return true
	}
	for i := 0; i < len(lowerNeedle); i++ {
		if !strings.ContainsRune(chars, rune(lowerNeedle[i])) {
			return false
		}
	}
	return true
}

// SegmentVector is a stored vector that knows which segment its rows
// come from.
type SegmentVector interface{ SegmentKey() any }

// Covering is a stored vector, RawData, whose text holds the text of
// every stored column of the same rows.
type Covering interface{ Covers() bool }

// sameRows reports whether a and b read the same stored rows: the same
// segment, through the same selections, ranges and concatenations.
func sameRows(a, b table.Vector) bool {
	switch x := a.(type) {
	case *table.Selection:
		y, ok := b.(*table.Selection)
		return ok && len(x.Indexes) == len(y.Indexes) && (len(x.Indexes) == 0 || &x.Indexes[0] == &y.Indexes[0]) && sameRows(x.Base, y.Base)
	case table.Range:
		y, ok := b.(table.Range)
		return ok && x.Start == y.Start && x.N == y.N && sameRows(x.Base, y.Base)
	case *table.Concat:
		y, ok := b.(*table.Concat)
		if !ok || len(x.Parts) != len(y.Parts) {
			return false
		}
		for k := range x.Parts {
			if !sameRows(x.Parts[k], y.Parts[k]) {
				return false
			}
		}
		return true
	case SegmentVector:
		y, ok := b.(SegmentVector)
		return ok && x.SegmentKey() == y.SegmentKey()
	case table.Const:
		// Datasets without a column hold constant nulls.
		y, ok := b.(SegmentVector)
		return ok && x.Value == nil && y != nil
	}
	return false
}

// covered reports whether v's rows are stored columns whose text the
// covering vector cover holds.
func covered(v, cover table.Vector) bool {
	base := cover
	for {
		switch x := base.(type) {
		case *table.Selection:
			base = x.Base
			continue
		case table.Range:
			base = x.Base
			continue
		case *table.Concat:
			if len(x.Parts) > 0 {
				base = x.Parts[0]
				continue
			}
		}
		break
	}
	if c, ok := base.(Covering); !ok || !c.Covers() {
		return false
	}
	return sameRows(v, cover)
}

// JSONTexter is a stored column that can write a row's dynamic value as
// tostring would, straight from its stored text.
type JSONTexter interface {
	JSONText(i int, b []byte) ([]byte, bool)
}

type jsonTextFn func(i int, b []byte) ([]byte, bool)

// jsonTexter finds a JSONTexter below selections, ranges and
// concatenations, or returns nil.
func jsonTexter(v table.Vector) jsonTextFn {
	switch x := v.(type) {
	case JSONTexter:
		return x.JSONText
	case *table.Selection:
		inner := jsonTexter(x.Base)
		if inner == nil {
			return nil
		}
		return func(i int, b []byte) ([]byte, bool) {
			j := x.Indexes[i]
			if j < 0 {
				return b, false
			}
			return inner(int(j), b)
		}
	case table.Range:
		inner := jsonTexter(x.Base)
		if inner == nil {
			return nil
		}
		return func(i int, b []byte) ([]byte, bool) { return inner(x.Start+i, b) }
	case *table.Concat:
		parts := make([]jsonTextFn, len(x.Parts))
		for k, p := range x.Parts {
			if parts[k] = jsonTexter(p); parts[k] == nil {
				// Rows of other parts take the decoding path.
				parts[k] = func(_ int, b []byte) ([]byte, bool) { return b, false }
			}
		}
		return func(i int, b []byte) ([]byte, bool) {
			part, offset := x.Locate(i)
			return parts[part](offset, b)
		}
	}
	return nil
}
