package engine

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/bits"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ua-parser/uap-go/uaparser"

	"github.com/kawijayaa/striem/internal/value"
)

func xxhash64(data []byte) uint64 {
	const (
		p1 uint64 = 11400714785074694791
		p2 uint64 = 14029467366897019727
		p3 uint64 = 1609587929392839161
		p4 uint64 = 9650029242287828579
		p5 uint64 = 2870177450012600261
	)
	round := func(acc, input uint64) uint64 { return bits.RotateLeft64(acc+input*p2, 31) * p1 }
	merge := func(acc, v uint64) uint64 { return (acc^round(0, v))*p1 + p4 }
	n := len(data)
	var h uint64
	i := 0
	if n >= 32 {
		prime1, prime2 := p1, p2
		v1, v2, v3, v4 := prime1+prime2, prime2, uint64(0), -prime1
		for ; i+32 <= n; i += 32 {
			v1 = round(v1, binary.LittleEndian.Uint64(data[i:]))
			v2 = round(v2, binary.LittleEndian.Uint64(data[i+8:]))
			v3 = round(v3, binary.LittleEndian.Uint64(data[i+16:]))
			v4 = round(v4, binary.LittleEndian.Uint64(data[i+24:]))
		}
		h = bits.RotateLeft64(v1, 1) + bits.RotateLeft64(v2, 7) + bits.RotateLeft64(v3, 12) + bits.RotateLeft64(v4, 18)
		h = merge(merge(merge(merge(h, v1), v2), v3), v4)
	} else {
		h = p5
	}
	h += uint64(n)
	for ; i+8 <= n; i += 8 {
		h ^= round(0, binary.LittleEndian.Uint64(data[i:]))
		h = bits.RotateLeft64(h, 27)*p1 + p4
	}
	if i+4 <= n {
		h ^= uint64(binary.LittleEndian.Uint32(data[i:])) * p1
		h = bits.RotateLeft64(h, 23)*p2 + p3
		i += 4
	}
	for ; i < n; i++ {
		h ^= uint64(data[i]) * p5
		h = bits.RotateLeft64(h, 11) * p1
	}
	h ^= h >> 33
	h *= p2
	h ^= h >> 29
	h *= p3
	h ^= h >> 32
	return h
}

func hashBytes(v any) ([]byte, bool) {
	switch x := v.(type) {
	case string:
		return []byte(x), true
	case int64:
		return binary.LittleEndian.AppendUint64(nil, uint64(x)), true
	case float64:
		return binary.LittleEndian.AppendUint64(nil, math.Float64bits(x)), true
	case bool:
		if x {
			return []byte{1}, true
		}
		return []byte{0}, true
	case nil:
		return nil, false
	}
	return []byte(fullText(v)), true
}

// MaxDecompressed bounds what the decompression functions produce, so a
// small compressed string cannot expand without limit.
const MaxDecompressed = 1 << 20

func decompress(r io.Reader, err error) any {
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxDecompressed+1))
	if err != nil || len(data) > MaxDecompressed || !utf8.Valid(data) {
		return nil
	}
	return string(data)
}

var userAgents = sync.OnceValue(func() *uaparser.Parser {
	parser, err := uaparser.New(uaparser.WithCacheSize(4096))
	if err != nil {
		panic(err)
	}
	return parser
})

func init() {
	register("assert", 2, 2, ret(value.Bool), func(a []any) any {
		if a[0] != true {
			panic(stopError{fmt.Errorf("assertion failed: %s", str(a[1]))})
		}
		return true
	})
	// typeof(long) names a type for extract() and extract_json().
	register("typeof", 1, 1, ret(value.String), func(a []any) any { return a[0] })
	register("hash_md5", 1, 1, ret(value.String), func(a []any) any {
		b, ok := hashBytes(a[0])
		if !ok {
			return nil
		}
		sum := md5.Sum(b)
		return hex.EncodeToString(sum[:])
	})
	register("hash_sha1", 1, 1, ret(value.String), func(a []any) any {
		b, ok := hashBytes(a[0])
		if !ok {
			return nil
		}
		sum := sha1.Sum(b)
		return hex.EncodeToString(sum[:])
	})
	register("hash_sha256", 1, 1, ret(value.String), func(a []any) any {
		b, ok := hashBytes(a[0])
		if !ok {
			return nil
		}
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	})
	register("hash hash_xxhash64", 1, 2, ret(value.Long), func(a []any) any {
		b, ok := hashBytes(a[0])
		if !ok {
			return nil
		}
		h := int64(xxhash64(b))
		if len(a) > 1 && a[1] != nil {
			mod, ok := toLong(a[1])
			if !ok || mod <= 0 {
				return nil
			}
			return int64(uint64(h) % uint64(mod))
		}
		return h
	})
	register("hash_many", 1, 64, ret(value.Long), func(a []any) any {
		combined := make([]byte, 0, 8*len(a))
		for _, v := range a {
			var h uint64
			if b, ok := hashBytes(v); ok {
				h = xxhash64(b)
			}
			combined = binary.LittleEndian.AppendUint64(combined, h)
		}
		return int64(xxhash64(combined))
	})
	register("hash_combine", 2, 64, ret(value.Long), func(a []any) any {
		combined := make([]byte, 0, 8*len(a))
		for _, v := range a {
			h, _ := toLong(v)
			combined = binary.LittleEndian.AppendUint64(combined, uint64(h))
		}
		return int64(xxhash64(combined))
	})
	register("base64_encode_tostring base64_encodestring", 1, 1, ret(value.String), func(a []any) any {
		return base64.StdEncoding.EncodeToString([]byte(str(a[0])))
	})
	decode := func(s string) ([]byte, bool) {
		s = strings.TrimSpace(s)
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
			if b, err := enc.DecodeString(s); err == nil {
				return b, true
			}
		}
		return nil, false
	}
	register("base64_decode_tostring base64_decodestring", 1, 1, ret(value.String), func(a []any) any {
		b, ok := decode(str(a[0]))
		if !ok || !utf8.Valid(b) {
			return nil
		}
		return string(b)
	})
	register("base64_decode_toarray", 1, 1, ret(value.Dynamic), func(a []any) any {
		b, ok := decode(str(a[0]))
		if !ok {
			return nil
		}
		out := make([]any, len(b))
		for k, c := range b {
			out[k] = int64(c)
		}
		return out
	})
	register("base64_encode_fromarray", 1, 1, ret(value.String), func(a []any) any {
		list, ok := array(a[0])
		if !ok {
			return nil
		}
		b := make([]byte, len(list))
		for k, v := range list {
			n, ok := toLong(v)
			if !ok || n < 0 || n > 255 {
				return nil
			}
			b[k] = byte(n)
		}
		return base64.StdEncoding.EncodeToString(b)
	})
	register("base64_decode_toguid", 1, 1, ret(value.String), func(a []any) any {
		b, ok := decode(str(a[0]))
		if !ok || len(b) != 16 {
			return nil
		}
		// .NET GUID byte order.
		return hex.EncodeToString([]byte{b[3], b[2], b[1], b[0]}) + "-" + hex.EncodeToString([]byte{b[5], b[4]}) + "-" +
			hex.EncodeToString([]byte{b[7], b[6]}) + "-" + hex.EncodeToString(b[8:10]) + "-" + hex.EncodeToString(b[10:])
	})
	register("base64_encode_fromguid", 1, 1, ret(value.String), func(a []any) any {
		s := strings.ReplaceAll(str(a[0]), "-", "")
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != 16 {
			return nil
		}
		out := []byte{b[3], b[2], b[1], b[0], b[5], b[4], b[7], b[6]}
		return base64.StdEncoding.EncodeToString(append(out, b[8:]...))
	})
	register("gzip_compress_to_base64_string", 1, 1, ret(value.String), func(a []any) any {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Write([]byte(str(a[0])))
		w.Close()
		return base64.StdEncoding.EncodeToString(buf.Bytes())
	})
	register("gzip_decompress_from_base64_string", 1, 1, ret(value.String), func(a []any) any {
		b, ok := decode(str(a[0]))
		if !ok {
			return nil
		}
		r, err := gzip.NewReader(bytes.NewReader(b))
		return decompress(r, err)
	})
	register("zlib_compress_to_base64_string", 1, 1, ret(value.String), func(a []any) any {
		var buf bytes.Buffer
		w := zlib.NewWriter(&buf)
		w.Write([]byte(str(a[0])))
		w.Close()
		return base64.StdEncoding.EncodeToString(buf.Bytes())
	})
	register("zlib_decompress_from_base64_string", 1, 1, ret(value.String), func(a []any) any {
		b, ok := decode(str(a[0]))
		if !ok {
			return nil
		}
		r, err := zlib.NewReader(bytes.NewReader(b))
		return decompress(r, err)
	})
	register("url_encode", 1, 1, ret(value.String), func(a []any) any {
		return urlEncode(str(a[0]), "+")
	})
	register("url_encode_component", 1, 1, ret(value.String), func(a []any) any {
		return urlEncode(str(a[0]), "%20")
	})
	register("url_decode", 1, 1, ret(value.String), func(a []any) any {
		s, err := url.QueryUnescape(str(a[0]))
		if err != nil {
			return nil
		}
		return s
	})
	register("parse_url parseurl", 1, 1, ret(value.Dynamic), func(a []any) any {
		u, err := url.Parse(str(a[0]))
		if err != nil || u.Scheme == "" {
			return value.Bag{}
		}
		params := value.Bag{}
		for k, v := range u.Query() {
			params[k] = v[len(v)-1]
		}
		password, _ := u.User.Password()
		return value.Bag{
			"Scheme": u.Scheme, "Host": u.Hostname(), "Port": u.Port(), "Path": u.EscapedPath(),
			"Username": u.User.Username(), "Password": password, "Query Parameters": params, "Fragment": u.Fragment,
		}
	})
	register("parse_urlquery parseurlquery", 1, 1, ret(value.Dynamic), func(a []any) any {
		s := strings.TrimPrefix(str(a[0]), "?")
		values, err := url.ParseQuery(s)
		params := value.Bag{}
		if err == nil {
			for k, v := range values {
				params[k] = v[len(v)-1]
			}
		}
		return value.Bag{"Query Parameters": params}
	})
	register("parse_path", 1, 1, ret(value.Dynamic), func(a []any) any { return parsePath(str(a[0])) })
	register("parse_command_line", 2, 2, ret(value.Dynamic), func(a []any) any {
		args := windowsArguments(str(a[0]))
		out := make([]any, len(args))
		for k, s := range args {
			out[k] = s
		}
		return out
	})
	register("parse_csv", 1, 1, ret(value.Dynamic), func(a []any) any {
		r := csv.NewReader(strings.NewReader(str(a[0])))
		r.FieldsPerRecord = -1
		r.LazyQuotes = true
		record, err := r.Read()
		if err != nil {
			return []any{""}
		}
		out := make([]any, len(record))
		for k, s := range record {
			out[k] = s
		}
		return out
	})
	register("parse_version", 1, 1, ret(value.String), func(a []any) any {
		parts := strings.Split(strings.TrimSpace(str(a[0])), ".")
		if len(parts) == 0 || len(parts) > 4 {
			return nil
		}
		var b strings.Builder
		for k := 0; k < 4; k++ {
			n := "0"
			if k < len(parts) {
				n = parts[k]
				if _, err := strconv.ParseUint(n, 10, 64); err != nil || len(n) > 8 {
					return nil
				}
			}
			b.WriteString(strings.Repeat("0", 8-len(n)) + n)
		}
		return b.String()
	})
	register("parse_user_agent", 2, 2, ret(value.Dynamic), func(a []any) any {
		text := str(a[0])
		if len(text) > 8<<10 {
			return nil
		}
		var targets []string
		if list, ok := array(a[1]); ok {
			for _, v := range list {
				targets = append(targets, strings.ToLower(str(v)))
			}
		} else {
			targets = []string{strings.ToLower(str(a[1]))}
		}
		parser := userAgents()
		out := value.Bag{}
		for _, t := range targets {
			switch t {
			case "browser":
				ua := parser.ParseUserAgent(text)
				out["Browser"] = value.Bag{"Family": ua.Family, "MajorVersion": ua.Major, "MinorVersion": ua.Minor, "Patch": ua.Patch}
			case "os":
				os := parser.ParseOs(text)
				out["OperatingSystem"] = value.Bag{"Family": os.Family, "MajorVersion": os.Major, "MinorVersion": os.Minor, "Patch": os.Patch, "PatchMinor": os.PatchMinor}
			case "device":
				d := parser.ParseDevice(text)
				out["Device"] = value.Bag{"Family": d.Family, "Brand": d.Brand, "Model": d.Model}
			default:
				return nil
			}
		}
		return out
	})
	register("punycode_from_string", 1, 1, ret(value.String), func(a []any) any {
		s, ok := punyEncode(str(a[0]))
		if !ok {
			return nil
		}
		return s
	})
	register("punycode_to_string", 1, 1, ret(value.String), func(a []any) any {
		s, ok := punyDecode(str(a[0]))
		if !ok {
			return nil
		}
		return s
	})
	register("punycode_domain_from_string", 1, 1, ret(value.String), func(a []any) any {
		labels := strings.Split(str(a[0]), ".")
		for k, l := range labels {
			if isASCII(l) {
				continue
			}
			s, ok := punyEncode(l)
			if !ok {
				return nil
			}
			labels[k] = "xn--" + s
		}
		return strings.Join(labels, ".")
	})
	register("punycode_domain_to_string", 1, 1, ret(value.String), func(a []any) any {
		labels := strings.Split(str(a[0]), ".")
		for k, l := range labels {
			if rest, ok := strings.CutPrefix(strings.ToLower(l), "xn--"); ok {
				s, ok := punyDecode(rest)
				if !ok {
					return nil
				}
				labels[k] = s
			}
		}
		return strings.Join(labels, ".")
	})
}

func parsePath(p string) value.Bag {
	out := value.Bag{"Scheme": "", "RootPath": "", "DirectoryPath": "", "DirectoryName": "", "Filename": "", "Extension": "", "AlternateDataStreamName": ""}
	rest := p
	if scheme, after, ok := strings.Cut(rest, "://"); ok && !strings.ContainsAny(scheme, `\/`) {
		out["Scheme"], rest = scheme, after
	}
	separator := "/"
	if strings.Contains(rest, `\`) {
		separator = `\`
	}
	switch {
	case len(rest) >= 2 && rest[1] == ':':
		out["RootPath"] = rest[:2]
	case strings.HasPrefix(rest, `\\`):
		parts := strings.SplitN(rest[2:], `\`, 3)
		if len(parts) >= 2 {
			out["RootPath"] = `\\` + parts[0] + `\` + parts[1]
		}
	}
	index := strings.LastIndex(rest, separator)
	file := rest
	if index >= 0 {
		dir := rest[:index]
		out["DirectoryPath"] = dir
		if j := strings.LastIndex(dir, separator); j >= 0 {
			out["DirectoryName"] = dir[j+1:]
		} else {
			out["DirectoryName"] = dir
		}
		file = rest[index+1:]
	}
	if name, stream, ok := strings.Cut(file, ":"); ok {
		file, out["AlternateDataStreamName"] = name, stream
	}
	out["Filename"] = file
	if dot := strings.LastIndex(file, "."); dot >= 0 {
		out["Extension"] = file[dot+1:]
	}
	return out
}

// windowsArguments splits a command line as CommandLineToArgvW does.
func windowsArguments(s string) []string {
	var args []string
	var b strings.Builder
	inQuotes, started := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			slashes := 0
			for i < len(s) && s[i] == '\\' {
				slashes++
				i++
			}
			if i < len(s) && s[i] == '"' {
				b.WriteString(strings.Repeat(`\`, slashes/2))
				if slashes%2 == 1 {
					b.WriteByte('"')
				} else {
					inQuotes = !inQuotes
				}
			} else {
				b.WriteString(strings.Repeat(`\`, slashes))
				i--
			}
			started = true
		case c == '"':
			if inQuotes && i+1 < len(s) && s[i+1] == '"' {
				b.WriteByte('"')
				i++
			} else {
				inQuotes = !inQuotes
			}
			started = true
		case (c == ' ' || c == '\t') && !inQuotes:
			if started {
				args = append(args, b.String())
				b.Reset()
				started = false
			}
		default:
			b.WriteByte(c)
			started = true
		}
	}
	if started {
		args = append(args, b.String())
	}
	return args
}

// Punycode, RFC 3492.
const (
	punyBase        = 36
	punyTMin        = 1
	punyTMax        = 26
	punySkew        = 38
	punyDamp        = 700
	punyInitialBias = 72
	punyInitialN    = 128
)

func punyAdapt(delta, numPoints int, first bool) int {
	if first {
		delta /= punyDamp
	} else {
		delta /= 2
	}
	delta += delta / numPoints
	k := 0
	for delta > ((punyBase-punyTMin)*punyTMax)/2 {
		delta /= punyBase - punyTMin
		k += punyBase
	}
	return k + (punyBase-punyTMin+1)*delta/(delta+punySkew)
}

func punyDigit(d int) byte {
	if d < 26 {
		return byte('a' + d)
	}
	return byte('0' + d - 26)
}

func punyEncode(s string) (string, bool) {
	input := []rune(s)
	if len(input) > 4096 {
		return "", false
	}
	var out []byte
	for _, r := range input {
		if r < 0x80 {
			out = append(out, byte(r))
		}
	}
	basic := len(out)
	h := basic
	if basic > 0 && basic < len(input) {
		out = append(out, '-')
	}
	n, delta, bias := punyInitialN, 0, punyInitialBias
	for h < len(input) {
		m := math.MaxInt32
		for _, r := range input {
			if int(r) >= n && int(r) < m {
				m = int(r)
			}
		}
		if (m-n)*(h+1) > math.MaxInt32-delta {
			return "", false
		}
		delta += (m - n) * (h + 1)
		n = m
		for _, r := range input {
			if int(r) < n {
				delta++
			}
			if int(r) == n {
				q := delta
				for k := punyBase; ; k += punyBase {
					t := k - bias
					if t < punyTMin {
						t = punyTMin
					} else if t > punyTMax {
						t = punyTMax
					}
					if q < t {
						break
					}
					out = append(out, punyDigit(t+(q-t)%(punyBase-t)))
					q = (q - t) / (punyBase - t)
				}
				out = append(out, punyDigit(q))
				bias = punyAdapt(delta, h+1, h == basic)
				delta = 0
				h++
			}
		}
		delta++
		n++
	}
	return string(out), true
}

func punyDecode(s string) (string, bool) {
	if len(s) > 4096 {
		return "", false
	}
	var output []rune
	basicEnd := strings.LastIndexByte(s, '-')
	if basicEnd > 0 {
		for _, c := range s[:basicEnd] {
			if c >= 0x80 {
				return "", false
			}
			output = append(output, c)
		}
		s = s[basicEnd+1:]
	} else if basicEnd == 0 {
		s = s[1:]
	}
	n, i, bias := punyInitialN, 0, punyInitialBias
	for pos := 0; pos < len(s); {
		oldi, w := i, 1
		for k := punyBase; ; k += punyBase {
			if pos >= len(s) {
				return "", false
			}
			c := s[pos]
			pos++
			var digit int
			switch {
			case c >= '0' && c <= '9':
				digit = int(c-'0') + 26
			case c >= 'a' && c <= 'z':
				digit = int(c - 'a')
			case c >= 'A' && c <= 'Z':
				digit = int(c - 'A')
			default:
				return "", false
			}
			if digit > (math.MaxInt32-i)/w {
				return "", false
			}
			i += digit * w
			t := k - bias
			if t < punyTMin {
				t = punyTMin
			} else if t > punyTMax {
				t = punyTMax
			}
			if digit < t {
				break
			}
			if w > math.MaxInt32/(punyBase-t) {
				return "", false
			}
			w *= punyBase - t
		}
		bias = punyAdapt(i-oldi, len(output)+1, oldi == 0)
		n += i / (len(output) + 1)
		if n > utf8.MaxRune {
			return "", false
		}
		i %= len(output) + 1
		output = append(output[:i], append([]rune{rune(n)}, output[i:]...)...)
		i++
	}
	return string(output), true
}

// urlEncode encodes as .NET's HttpUtility.UrlEncode does: letters, digits
// and -_.!*() stay; other bytes become lowercase %xx; space becomes space.
func urlEncode(s, space string) string {
	const hex = "0123456789abcdef"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte("-_.!*()", c) >= 0:
			b.WriteByte(c)
		case c == ' ':
			b.WriteString(space)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}
