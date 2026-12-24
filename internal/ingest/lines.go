package ingest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/kawijayaa/striem/internal/value"
)

// MessageColumn holds each line of a text file.
const MessageColumn = "Message"

// lineReader reads lines of at most MaxRecordSize bytes.
type lineReader struct {
	r    *bufio.Reader
	long []byte // a line longer than the reader's buffer
	line int    // the number of the line last read
}

// next returns the next line without its ending, valid until the next call.
// tooLong reports a line over the limit, whose text is dropped.
func (l *lineReader) next() (line []byte, tooLong bool, err error) {
	l.long = l.long[:0]
	for read := false; ; read = true {
		part, err := l.r.ReadSlice('\n')
		more := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !more && !errors.Is(err, io.EOF) {
			return nil, false, fmt.Errorf("read line %d: %w", l.line+1, err)
		}
		if err != nil && !more && len(part) == 0 && !read {
			return nil, false, io.EOF
		}
		if !tooLong && len(l.long)+len(part) > MaxRecordSize {
			tooLong = true
		}
		if tooLong {
			l.long = l.long[:0]
		} else if more || len(l.long) > 0 {
			l.long = append(l.long, part...)
			part = l.long
		}
		if more {
			continue
		}
		l.line++
		if tooLong {
			return nil, true, nil
		}
		return bytes.TrimSuffix(bytes.TrimSuffix(part, []byte("\n")), []byte("\r")), false, nil
	}
}

// decodeLines passes each line that is not blank to decode, which returns
// its record as JSON, or nil for a line that is not a record.
func decodeLines(input io.Reader, in *importer, decode func(line []byte) ([]byte, error)) error {
	lines := &lineReader{r: bufio.NewReaderSize(input, 1<<16)}
	for {
		line, tooLong, err := lines.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(line)) == 0 && !tooLong {
			continue
		}
		var raw []byte
		if tooLong {
			err = errInvalid{fmt.Errorf("the line exceeds the %d MiB limit", MaxRecordSize>>20)}
		} else {
			raw, err = decode(line)
		}
		var invalid errInvalid
		switch {
		case errors.As(err, &invalid):
			in.records++
			err = in.invalid(lines.line, 1, invalid.error)
		case err != nil:
			err = fmt.Errorf("line %d: %w", lines.line, err)
		case raw != nil:
			err = in.record(raw, lines.line)
		}
		if err != nil {
			return err
		}
	}
}

// CompilePattern checks the pattern that splits text lines into columns.
func CompilePattern(pattern string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("pattern: %w", err)
	}
	named := false
	for _, name := range re.SubexpNames() {
		if name == MessageColumn {
			return nil, fmt.Errorf("pattern: a group cannot be named %s, the column holding the whole line", name)
		}
		named = named || name != ""
	}
	if !named {
		return nil, errors.New("pattern has no named group, such as (?P<user>\\w+), to fill a column")
	}
	return re, nil
}

// decodeText reads one record per line: the line as Message and, with a
// pattern, its named groups. A group that took no part leaves its column
// empty.
func decodeText(input io.Reader, in *importer, pattern string) error {
	var re *regexp.Regexp
	var names []string
	if pattern != "" {
		var err error
		if re, err = CompilePattern(pattern); err != nil {
			return err
		}
		names = re.SubexpNames()
	}
	var raw []byte
	return decodeLines(input, in, func(line []byte) ([]byte, error) {
		raw = appendMember(append(raw[:0], '{'), MessageColumn)
		raw = value.AppendQuoted(raw, string(line))
		if re != nil {
			match := re.FindSubmatchIndex(line)
			if match == nil {
				return nil, errInvalid{errors.New("the line does not match the pattern")}
			}
			for i, name := range names {
				if name != "" && match[2*i] >= 0 {
					raw = value.AppendQuoted(appendMember(raw, name), string(line[match[2*i]:match[2*i+1]]))
				}
			}
		}
		return append(raw, '}'), nil
	})
}

// appendMember starts a member of the object being written in raw.
func appendMember(raw []byte, key string) []byte {
	if len(raw) > 1 {
		raw = append(raw, ',')
	}
	return append(value.AppendQuoted(raw, key), ':')
}

// fieldNames checks the column names a header line declares.
func fieldNames(names []string) ([]string, error) {
	seen := map[string]bool{}
	for i, name := range names {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("column %d of the header has no name", i+1)
		}
		if seen[name] {
			return nil, fmt.Errorf("the header names column %q more than once", name)
		}
		seen[name] = true
	}
	if len(names) == 0 {
		return nil, errors.New("the header names no columns")
	}
	return names, nil
}

var errNoHeader = errors.New("a record comes before the header naming the columns")

func errFieldCount(got, want int) error {
	return errInvalid{fmt.Errorf("%d values for %d columns", got, want)}
}

// decodeZeek reads Zeek's tab-separated logs. Lines starting with # name
// the columns, their types and the marks for unset and empty values, and
// may come again where logs were joined.
func decodeZeek(input io.Reader, in *importer) error {
	separator, setSeparator, unset, empty := "\t", ",", "-", "(empty)"
	var fields, types []string
	var raw []byte
	return decodeLines(input, in, func(line []byte) ([]byte, error) {
		text := string(line)
		if directive, ok := strings.CutPrefix(text, "#"); ok {
			// #separator is always followed by a space.
			if v, ok := strings.CutPrefix(directive, "separator "); ok {
				if separator = zeekUnescape(v); separator == "" {
					return nil, errors.New("#separator is empty")
				}
				return nil, nil
			}
			name, rest, _ := strings.Cut(directive, separator)
			var err error
			switch name {
			case "set_separator":
				setSeparator = zeekUnescape(rest)
			case "unset_field":
				unset = rest
			case "empty_field":
				empty = rest
			case "fields":
				types = nil
				fields, err = fieldNames(strings.Split(rest, separator))
			case "types":
				types = strings.Split(rest, separator)
			}
			return nil, err
		}
		if fields == nil {
			return nil, errNoHeader
		}
		values := strings.Split(text, separator)
		if len(values) != len(fields) {
			return nil, errFieldCount(len(values), len(fields))
		}
		raw = append(raw[:0], '{')
		for i, v := range values {
			if v == unset {
				continue
			}
			kind := ""
			if i < len(types) {
				kind = types[i]
			}
			raw = appendMember(raw, fields[i])
			if !strings.HasPrefix(kind, "set[") && !strings.HasPrefix(kind, "vector[") {
				if v == empty {
					v = ""
				}
				raw = appendZeek(raw, v, kind)
				continue
			}
			kind = strings.TrimSuffix(kind[strings.IndexByte(kind, '[')+1:], "]")
			raw = append(raw, '[')
			if v != empty && v != "" {
				for j, item := range strings.Split(v, setSeparator) {
					if j > 0 {
						raw = append(raw, ',')
					}
					if item == unset {
						raw = append(raw, "null"...)
					} else {
						raw = appendZeek(raw, item, kind)
					}
				}
			}
			raw = append(raw, ']')
		}
		return append(raw, '}'), nil
	})
}

// jsonNumber is a number JSON can hold as it is written.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// appendZeek writes one value by its Zeek type, or as a string if it does
// not read as that type.
func appendZeek(raw []byte, v, kind string) []byte {
	switch kind {
	case "bool":
		switch v {
		case "T":
			return append(raw, "true"...)
		case "F":
			return append(raw, "false"...)
		}
	case "count", "int", "port", "double", "time", "interval":
		if jsonNumber.MatchString(v) {
			return append(raw, v...)
		}
	}
	return value.AppendQuoted(raw, zeekUnescape(v))
}

// zeekUnescape decodes \xNN, which Zeek writes for bytes that would
// otherwise read as separators or are not printable.
func zeekUnescape(s string) string {
	if !strings.Contains(s, `\x`) {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			hi, lo := hexDigit(s[i+2]), hexDigit(s[i+3])
			if hi >= 0 && lo >= 0 {
				out = append(out, byte(hi<<4|lo))
				i += 3
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// W3CTimestamp is the field added to W3C records that have a date and a
// time, so one path names their timestamp.
const W3CTimestamp = "timestamp"

// decodeW3C reads W3C extended logs, as IIS and CloudFront write them. The
// #Fields line names the columns, and comes again when they change.
// Values stay strings, as in CSV; "-" is an absent value.
func decodeW3C(input io.Reader, in *importer) error {
	var fields []string
	date, clock := -1, -1
	var values []string
	var raw []byte
	return decodeLines(input, in, func(line []byte) ([]byte, error) {
		text := string(line)
		if directive, ok := strings.CutPrefix(text, "#"); ok {
			name, rest, _ := strings.Cut(directive, ":")
			if !strings.EqualFold(name, "fields") {
				return nil, nil
			}
			var err error
			if fields, err = fieldNames(strings.Fields(rest)); err != nil {
				return nil, err
			}
			date, clock = slices.Index(fields, "date"), slices.Index(fields, "time")
			if slices.Contains(fields, W3CTimestamp) {
				date = -1 // the file's own field stands
			}
			return nil, nil
		}
		if fields == nil {
			return nil, errNoHeader
		}
		var err error
		if values, err = splitW3C(values[:0], text); err != nil {
			return nil, err
		}
		if len(values) != len(fields) {
			return nil, errFieldCount(len(values), len(fields))
		}
		raw = append(raw[:0], '{')
		for i, v := range values {
			if v != "-" {
				raw = value.AppendQuoted(appendMember(raw, fields[i]), v)
			}
		}
		if date >= 0 && clock >= 0 && values[date] != "-" && values[clock] != "-" {
			raw = value.AppendQuoted(appendMember(raw, W3CTimestamp), values[date]+" "+values[clock])
		}
		return append(raw, '}'), nil
	})
}

// splitW3C splits a line at tabs, or else at spaces outside quotes.
func splitW3C(out []string, line string) ([]string, error) {
	if strings.Contains(line, "\t") {
		return append(out, strings.Split(line, "\t")...), nil
	}
	for {
		line = strings.TrimLeft(line, " ")
		if line == "" {
			return out, nil
		}
		if line[0] != '"' {
			v, rest, _ := strings.Cut(line, " ")
			out, line = append(out, v), rest
			continue
		}
		// A quote inside a quoted value is doubled.
		end := 1
		for end < len(line) && (line[end] != '"' || end+1 < len(line) && line[end+1] == '"') {
			if line[end] == '"' {
				end++
			}
			end++
		}
		if end >= len(line) {
			return nil, errInvalid{errors.New("a quoted value is not closed")}
		}
		out = append(out, strings.ReplaceAll(line[1:end], `""`, `"`))
		line = line[end+1:]
	}
}
