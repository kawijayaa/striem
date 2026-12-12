package engine

import (
	"encoding/hex"
	"math/bits"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/kawijayaa/striem/internal/value"
)

// parsePrefix reads an IP address or CIDR prefix. An explicit mask
// argument, if given, overrides the prefix length.
func parsePrefix(s string, ipv6 bool) (netip.Prefix, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Prefix{}, false
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			address, bits, found := strings.Cut(s, "/")
			n, err2 := strconv.Atoi(bits)
			a, err3 := netip.ParseAddr(address)
			if !found || err2 != nil || err3 != nil || n < 0 || n > a.BitLen() {
				return netip.Prefix{}, false
			}
			p = netip.PrefixFrom(a, n)
		}
		if ipv6 && p.Addr().Is4() {
			p = netip.PrefixFrom(netip.AddrFrom16(p.Addr().As16()), p.Bits()+96)
		}
		return p, true
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, false
	}
	if ipv6 && a.Is4() {
		a = netip.AddrFrom16(a.As16())
	}
	return netip.PrefixFrom(a, a.BitLen()), true
}

func ipv4(s string) (netip.Prefix, bool) {
	p, ok := parsePrefix(s, false)
	if !ok || !p.Addr().Is4() {
		return netip.Prefix{}, false
	}
	return p, true
}

func ipv6(s string) (netip.Prefix, bool) {
	p, ok := parsePrefix(s, true)
	if !ok {
		return netip.Prefix{}, false
	}
	// Kusto reads ::192.168.1.1[/24] as an IPv4 address and prefix.
	if b := p.Addr().As16(); strings.Contains(s, ".") && !p.Addr().Is4In6() {
		bits := 128
		if strings.Contains(s, "/") {
			bits = min(128, p.Bits()+96)
		}
		p = netip.PrefixFrom(netip.AddrFrom16(netip.AddrFrom4([4]byte(b[12:])).As16()), bits)
	}
	return p, true
}

func withMask(p netip.Prefix, a []any, k int, bits int) (netip.Prefix, bool) {
	if k < len(a) && a[k] != nil {
		n, ok := toLong(a[k])
		if !ok || n < 0 || n > int64(bits) {
			return netip.Prefix{}, false
		}
		if int(n) < p.Bits() {
			p = netip.PrefixFrom(p.Addr(), int(n))
		}
	}
	return p, true
}

// comparePrefixes compares the masked addresses of two prefixes, using the
// smaller prefix length.
func comparePrefixes(a, b netip.Prefix) int {
	bits := min(a.Bits(), b.Bits())
	ma, _ := a.Addr().Prefix(bits)
	mb, _ := b.Addr().Prefix(bits)
	return ma.Addr().Compare(mb.Addr())
}

// ipv4Token matches runs of dotted digits; ipv4sIn keeps those that are
// exactly an address and stand apart from letters and digits.
var ipv4Token = regexp.MustCompile(`\d+(?:\.\d+)*`)

func ipv4sIn(s string) []netip.Addr {
	var out []netip.Addr
	for _, m := range ipv4Token.FindAllStringIndex(s, -1) {
		if m[0] > 0 && isWordByte(s[m[0]-1]) || m[1] < len(s) && isWordByte(s[m[1]]) {
			continue
		}
		if a, err := netip.ParseAddr(s[m[0]:m[1]]); err == nil && a.Is4() {
			out = append(out, a)
		}
	}
	return out
}

func isWordByte(b byte) bool {
	return b == '.' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func ipv4Long(a netip.Addr) int64 {
	b := a.As4()
	return int64(b[0])<<24 | int64(b[1])<<16 | int64(b[2])<<8 | int64(b[3])
}

// flatten lists values, with the elements of arrays among them.
func flatten(values []any) []any {
	var out []any
	for _, v := range values {
		if list, ok := array(v); ok {
			out = append(out, list...)
		} else {
			out = append(out, v)
		}
	}
	return out
}

// longIPv4 is the IPv4 address of a 32-bit number.
func longIPv4(n int64) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
}

func init() {
	families := []struct {
		name  string
		parse func(string) (netip.Prefix, bool)
		bits  int
	}{{"ipv4", ipv4, 32}, {"ipv6", ipv6, 128}}
	for _, family := range families {
		parse, bits := func(v any) (netip.Prefix, bool) { return family.parse(str(v)) }, family.bits
		// compare compares two addresses within the smaller prefix, or the
		// optional mask argument.
		compare := func(result func(c int) any) func([]any) any {
			return func(a []any) any {
				x, ok1 := parse(a[0])
				y, ok2 := parse(a[1])
				if !ok1 || !ok2 {
					return nil
				}
				x, ok1 = withMask(x, a, 2, bits)
				y, ok2 = withMask(y, a, 2, bits)
				if !ok1 || !ok2 {
					return nil
				}
				return result(comparePrefixes(x, y))
			}
		}
		register(family.name+"_compare", 2, 3, ret(value.Long), compare(func(c int) any { return int64(c) }))
		register(family.name+"_is_match", 2, 3, ret(value.Bool), compare(func(c int) any { return c == 0 }))
		register(family.name+"_is_in_range", 2, 2, ret(value.Bool), typed2(parse, parse, func(ip, r netip.Prefix) any {
			return r.Masked().Contains(ip.Addr())
		}))
		register(family.name+"_is_in_any_range", 2, 64, ret(value.Bool), typedRest(parse, func(ip netip.Prefix, a []any) any {
			for _, v := range flatten(a[1:]) {
				if r, ok := parse(v); ok && r.Masked().Contains(ip.Addr()) {
					return true
				}
			}
			return false
		}))
	}
	ipv4Arg := func(v any) (netip.Prefix, bool) { return ipv4(str(v)) }
	ipv6Arg := func(v any) (netip.Prefix, bool) { return ipv6(str(v)) }
	onIPv4 := func(f func(p netip.Prefix) any) func([]any) any { return typed1(ipv4Arg, f) }
	register("ipv4_is_private", 1, 1, ret(value.Bool), onIPv4(func(p netip.Prefix) any { return p.Addr().IsPrivate() }))
	register("parse_ipv4", 1, 1, ret(value.Long), onIPv4(func(p netip.Prefix) any { return ipv4Long(p.Masked().Addr()) }))
	register("parse_ipv4_mask", 2, 2, ret(value.Long), typedRest(ipv4Arg, func(p netip.Prefix, a []any) any {
		p, ok := withMask(p, a, 1, 32)
		if !ok {
			return nil
		}
		return ipv4Long(p.Masked().Addr())
	}))
	format := func(withPrefix bool) func([]any) any {
		return func(a []any) any {
			var addr netip.Addr
			bits := 32
			if n, ok := a[0].(int64); ok {
				if n < 0 || n > 0xFFFFFFFF {
					return ""
				}
				addr = longIPv4(n)
			} else {
				p, ok := ipv4(str(a[0]))
				if !ok {
					return ""
				}
				addr, bits = p.Addr(), p.Bits()
			}
			if len(a) > 1 {
				n, ok := toLong(a[1])
				if !ok || n < 0 || n > 32 {
					return ""
				}
				bits = min(bits, int(n))
			}
			p := netip.PrefixFrom(addr, bits).Masked()
			if withPrefix {
				return p.String()
			}
			return p.Addr().String()
		}
	}
	register("format_ipv4", 1, 2, ret(value.String), format(false))
	register("format_ipv4_mask", 1, 2, ret(value.String), format(true))
	cidrs := func(from, to netip.Prefix) any {
		lo, hi := ipv4Long(from.Addr()), ipv4Long(to.Addr())
		if lo > hi {
			return nil
		}
		// The largest aligned blocks that cover the range.
		out := []any{}
		for lo <= hi {
			size := lo & -lo
			if lo == 0 {
				size = 1 << 32
			}
			for size > hi-lo+1 {
				size /= 2
			}
			out = append(out, netip.PrefixFrom(longIPv4(lo), 32-bits.Len64(uint64(size))+1).String())
			lo += size
		}
		return out
	}
	register("ipv4_range_to_cidr_list", 2, 2, ret(value.Dynamic), typed2(ipv4Arg, ipv4Arg, cidrs))
	register("ipv4_netmask_suffix", 1, 1, ret(value.Long), onIPv4(func(p netip.Prefix) any { return int64(p.Bits()) }))
	register("parse_ipv6", 1, 1, ret(value.String), typed1(ipv6Arg, func(p netip.Prefix) any {
		return expandIPv6(p.Masked().Addr())
	}))
	register("parse_ipv6_mask", 2, 2, ret(value.String), typed2(ipv6Arg, toLong, func(p netip.Prefix, bits int64) any {
		if bits < 0 || bits > 128 {
			return nil
		}
		p = netip.PrefixFrom(p.Addr(), min(int(bits), p.Bits()))
		return expandIPv6(p.Masked().Addr())
	}))
	hasIPv4 := func(prefix bool) func([]any) any {
		return func(a []any) any {
			found := ipv4sIn(str(a[0]))
			for _, t := range flatten(a[1:]) {
				target := str(t)
				for _, ip := range found {
					if prefix {
						if strings.HasPrefix(ip.String(), target) && (strings.HasSuffix(target, ".") || len(ip.String()) == len(target)) {
							return true
						}
					} else if ip.String() == target {
						return true
					}
				}
			}
			return false
		}
	}
	register("has_ipv4 has_any_ipv4", 2, 64, ret(value.Bool), hasIPv4(false))
	register("has_ipv4_prefix has_any_ipv4_prefix", 2, 64, ret(value.Bool), hasIPv4(true))
}

func expandIPv6(a netip.Addr) string {
	b := a.As16()
	parts := make([]string, 8)
	for k := range parts {
		parts[k] = hex.EncodeToString(b[2*k : 2*k+2])
	}
	return strings.Join(parts, ":")
}
