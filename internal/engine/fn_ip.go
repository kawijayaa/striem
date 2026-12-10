package engine

import (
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

var ipv4Pattern = regexp.MustCompile(`(?:^|[^0-9.])((?:\d{1,3}\.){3}\d{1,3})(?:$|[^0-9.])`)

func ipv4sIn(s string) []netip.Addr {
	var out []netip.Addr
	for _, m := range ipv4Pattern.FindAllStringSubmatchIndex(s, -1) {
		if a, err := netip.ParseAddr(s[m[2]:m[3]]); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func ipv4Long(a netip.Addr) int64 {
	b := a.As4()
	return int64(b[0])<<24 | int64(b[1])<<16 | int64(b[2])<<8 | int64(b[3])
}

func init() {
	register("ipv4_is_private", 1, 1, ret(value.Bool), func(a []any) any {
		p, ok := ipv4(str(a[0]))
		if !ok {
			return nil
		}
		return p.Addr().IsPrivate()
	})
	register("ipv4_is_in_range", 2, 2, ret(value.Bool), func(a []any) any {
		ip, ok1 := ipv4(str(a[0]))
		r, ok2 := ipv4(str(a[1]))
		if !ok1 || !ok2 {
			return nil
		}
		return r.Masked().Contains(ip.Addr())
	})
	register("ipv4_is_in_any_range", 2, 64, ret(value.Bool), func(a []any) any {
		ip, ok := ipv4(str(a[0]))
		if !ok {
			return nil
		}
		var ranges []any
		for _, v := range a[1:] {
			if list, ok := array(v); ok {
				ranges = append(ranges, list...)
			} else {
				ranges = append(ranges, v)
			}
		}
		for _, v := range ranges {
			if r, ok := ipv4(str(v)); ok && r.Masked().Contains(ip.Addr()) {
				return true
			}
		}
		return false
	})
	register("ipv4_compare", 2, 3, ret(value.Long), func(a []any) any {
		x, ok1 := ipv4(str(a[0]))
		y, ok2 := ipv4(str(a[1]))
		if !ok1 || !ok2 {
			return nil
		}
		x, ok1 = withMask(x, a, 2, 32)
		y, ok2 = withMask(y, a, 2, 32)
		if !ok1 || !ok2 {
			return nil
		}
		return int64(comparePrefixes(x, y))
	})
	register("ipv4_is_match", 2, 3, ret(value.Bool), func(a []any) any {
		x, ok1 := ipv4(str(a[0]))
		y, ok2 := ipv4(str(a[1]))
		if !ok1 || !ok2 {
			return nil
		}
		x, ok1 = withMask(x, a, 2, 32)
		y, ok2 = withMask(y, a, 2, 32)
		if !ok1 || !ok2 {
			return nil
		}
		return comparePrefixes(x, y) == 0
	})
	register("parse_ipv4", 1, 1, ret(value.Long), func(a []any) any {
		p, ok := ipv4(str(a[0]))
		if !ok {
			return nil
		}
		m := p.Masked()
		return ipv4Long(m.Addr())
	})
	register("parse_ipv4_mask", 2, 2, ret(value.Long), func(a []any) any {
		p, ok := ipv4(str(a[0]))
		if !ok {
			return nil
		}
		p, ok = withMask(p, a, 1, 32)
		if !ok {
			return nil
		}
		return ipv4Long(p.Masked().Addr())
	})
	format := func(withPrefix bool) func([]any) any {
		return func(a []any) any {
			var addr netip.Addr
			bits := 32
			if n, ok := a[0].(int64); ok {
				if n < 0 || n > 0xFFFFFFFF {
					return ""
				}
				addr = netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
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
	register("ipv4_range_to_cidr_list", 2, 2, ret(value.Dynamic), func(a []any) any {
		from, ok1 := ipv4(str(a[0]))
		to, ok2 := ipv4(str(a[1]))
		lo, hi := ipv4Long(from.Addr()), ipv4Long(to.Addr())
		if !ok1 || !ok2 || lo > hi {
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
			out = append(out, netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(lo >> 24), byte(lo >> 16), byte(lo >> 8), byte(lo)}), 32-bits.Len64(uint64(size))+1).String())
			lo += size
		}
		return out
	})
	register("ipv4_netmask_suffix", 1, 1, ret(value.Long), func(a []any) any {
		p, ok := ipv4(str(a[0]))
		if !ok {
			return nil
		}
		return int64(p.Bits())
	})
	register("ipv6_compare", 2, 3, ret(value.Long), func(a []any) any {
		x, ok1 := ipv6(str(a[0]))
		y, ok2 := ipv6(str(a[1]))
		if !ok1 || !ok2 {
			return nil
		}
		x, ok1 = withMask(x, a, 2, 128)
		y, ok2 = withMask(y, a, 2, 128)
		if !ok1 || !ok2 {
			return nil
		}
		return int64(comparePrefixes(x, y))
	})
	register("ipv6_is_match", 2, 3, ret(value.Bool), func(a []any) any {
		x, ok1 := ipv6(str(a[0]))
		y, ok2 := ipv6(str(a[1]))
		if !ok1 || !ok2 {
			return nil
		}
		x, ok1 = withMask(x, a, 2, 128)
		y, ok2 = withMask(y, a, 2, 128)
		if !ok1 || !ok2 {
			return nil
		}
		return comparePrefixes(x, y) == 0
	})
	register("ipv6_is_in_range", 2, 2, ret(value.Bool), func(a []any) any {
		ip, ok1 := ipv6(str(a[0]))
		r, ok2 := ipv6(str(a[1]))
		if !ok1 || !ok2 {
			return nil
		}
		return r.Masked().Contains(ip.Addr())
	})
	register("ipv6_is_in_any_range", 2, 64, ret(value.Bool), func(a []any) any {
		ip, ok := ipv6(str(a[0]))
		if !ok {
			return nil
		}
		var ranges []any
		for _, v := range a[1:] {
			if list, ok := array(v); ok {
				ranges = append(ranges, list...)
			} else {
				ranges = append(ranges, v)
			}
		}
		for _, v := range ranges {
			if r, ok := ipv6(str(v)); ok && r.Masked().Contains(ip.Addr()) {
				return true
			}
		}
		return false
	})
	register("parse_ipv6", 1, 1, ret(value.String), func(a []any) any {
		p, ok := ipv6(str(a[0]))
		if !ok {
			return nil
		}
		return expandIPv6(p.Masked().Addr())
	})
	register("parse_ipv6_mask", 2, 2, ret(value.String), func(a []any) any {
		p, ok := ipv6(str(a[0]))
		if !ok {
			return nil
		}
		bits, ok := toLong(a[1])
		if !ok || bits < 0 || bits > 128 {
			return nil
		}
		p = netip.PrefixFrom(p.Addr(), min(int(bits), p.Bits()))
		return expandIPv6(p.Masked().Addr())
	})
	hasIPv4 := func(prefix bool) func([]any) any {
		return func(a []any) any {
			found := ipv4sIn(str(a[0]))
			for _, v := range a[1:] {
				var targets []any
				if list, ok := array(v); ok {
					targets = list
				} else {
					targets = []any{v}
				}
				for _, t := range targets {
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
		parts[k] = strconv.FormatUint(uint64(b[2*k])<<8|uint64(b[2*k+1]), 16)
		for len(parts[k]) < 4 {
			parts[k] = "0" + parts[k]
		}
	}
	return strings.Join(parts, ":")
}
