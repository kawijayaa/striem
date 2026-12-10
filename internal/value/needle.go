package value

// SafeNeedle reports whether MayContainFold can rule out rows for needle:
// printable ASCII without the characters that JSON escapes or uses for
// structure. A match of such a needle in a value's text always falls
// inside one string, number or literal token, so it appears in the
// stored bytes too, unless the JSON escapes it or spells the number
// differently, which MayContainFold treats as a possible match.
func SafeNeedle(needle string) bool {
	if needle == "" {
		return false
	}
	for i := 0; i < len(needle); i++ {
		c := needle[i]
		if c < 0x20 || c >= 0x7f {
			return false
		}
		switch c {
		case '"', '\\', '/', '{', '}', '[', ']', ':', ',':
			return false
		}
	}
	return true
}
