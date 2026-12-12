package engine

import (
	"strings"

	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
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

// storedRows maps the rows of v, through selections, ranges and
// concatenations, to rows of a stored vector of type T. It returns nil if
// some rows are stored elsewhere, unless partial is set: then those rows
// map to ok == false, as do the null rows a selection adds.
func storedRows[T any](v table.Vector, partial bool) func(i int) (base T, row int, ok bool) {
	switch x := v.(type) {
	case T:
		return func(i int) (T, int, bool) { return x, i, true }
	case *table.Selection:
		if inner := storedRows[T](x.Base, partial); inner != nil {
			return func(i int) (T, int, bool) {
				if j := x.Indexes[i]; j >= 0 {
					return inner(int(j))
				}
				var none T
				return none, 0, false
			}
		}
	case table.Range:
		if inner := storedRows[T](x.Base, partial); inner != nil {
			return func(i int) (T, int, bool) { return inner(x.Start + i) }
		}
	case *table.Concat:
		parts := make([]func(int) (T, int, bool), len(x.Parts))
		for k, p := range x.Parts {
			if parts[k] = storedRows[T](p, partial); parts[k] == nil {
				if !partial && p.Len() > 0 {
					return nil
				}
				parts[k] = func(int) (T, int, bool) {
					var none T
					return none, 0, false
				}
			}
		}
		return func(i int) (T, int, bool) {
			part, offset := x.Locate(i)
			return parts[part](offset)
		}
	}
	return nil
}

// textMatcher reads v's rows from a TextMatcher, or returns nil.
func textMatcher(v table.Vector) func(int, func(string) bool) bool {
	rows := storedRows[TextMatcher](v, false)
	if rows == nil {
		return nil
	}
	return func(i int, match func(string) bool) bool {
		base, j, ok := rows(i)
		return ok && base.MatchText(j, match)
	}
}

// containsFilter reads v's rows from a ContainsFilter, or returns nil.
func containsFilter(v table.Vector) func(i int, n *needle) bool {
	rows := storedRows[ContainsFilter](v, false)
	if rows == nil {
		return nil
	}
	return func(i int, n *needle) bool {
		base, j, ok := rows(i)
		return ok && base.MayContainFold(j, n.lower, n.terms)
	}
}

// prefilter wraps a string predicate on c, which must imply that c's text
// contains term case-insensitively, so rows that cannot contain it are
// rejected without decoding. negated predicates return true for them.
func prefilter(c *cexpr, op, term string, negated bool, match func(string) bool, out *cexpr) *cexpr {
	if c.vector == nil || (c.typ != value.String && c.typ != value.Dynamic) {
		return out
	}
	lower := strings.ToLower(term)
	// Some non-ASCII letters lower to ASCII ones the stored text lacks.
	if !isASCII(term) || !value.SafeNeedle(lower) {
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
	// That is the same as matching the whole JSON text only for
	// operators that look inside it, not at its ends.
	inside := insideOperator(op)
	if text := textMatcher(c.vector); text != nil && c.typ == value.Dynamic && inside {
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
		chars = "0123456789-+.enaifty"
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

// jsonTexter reads v's rows from a JSONTexter, or returns nil. Rows of
// other vectors report false and take the decoding path.
func jsonTexter(v table.Vector) func(i int, b []byte) ([]byte, bool) {
	rows := storedRows[JSONTexter](v, true)
	if rows == nil {
		return nil
	}
	return func(i int, b []byte) ([]byte, bool) {
		base, j, ok := rows(i)
		if !ok {
			return b, false
		}
		return base.JSONText(j, b)
	}
}
