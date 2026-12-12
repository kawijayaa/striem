// Package ingest reads JSON, NDJSON, CSV and EVTX files, optionally
// gzipped, into store segments.
package ingest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kawijayaa/striem/internal/store"
	"github.com/kawijayaa/striem/internal/value"
)

// Formats.
const (
	FormatJSON = "json"
	FormatCSV  = "csv"
	FormatEVTX = "evtx"
)

// MaxRecordSize bounds one record.
const MaxRecordSize = 4 << 20

// DefaultMaxInputBytes bounds a file's size after decompression.
const DefaultMaxInputBytes int64 = 4 << 30

// SourceColumn stores per-record sources when SourcePath is set. Internal
// column names start with a NUL; recordKey keeps a record's keys from
// doing so, so data cannot set or hide them.
const SourceColumn = "\x00Source"

// recordKey returns a record's key as stored. A key starting with a NUL,
// which only a \u0000 escape can write, gets U+FFFD in front.
func recordKey(key string) string {
	if strings.HasPrefix(key, "\x00") {
		return "\uFFFD" + key
	}
	return key
}

// Mapping says how to read one file.
type Mapping struct {
	Format          string
	Source          string
	SourcePath      string
	TimestampPath   string
	TimestampFormat string
	// SkipInvalidTimestamps drops records whose timestamp is missing or
	// malformed instead of failing.
	SkipInvalidTimestamps bool
	MaxInputBytes         int64
}

// Result reports an import.
type Result struct {
	Meta    store.Meta
	Skipped int
}

// Import reads input into a new segment in dir.
func Import(ctx context.Context, input io.Reader, mapping Mapping, dir string) (result Result, err error) {
	if mapping.MaxInputBytes <= 0 {
		mapping.MaxInputBytes = DefaultMaxInputBytes
	}
	buffered := bufio.NewReaderSize(input, 1<<16)
	var reader io.Reader = buffered
	if magic, _ := buffered.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(buffered)
		if err != nil {
			return result, fmt.Errorf("open gzip input: %w", err)
		}
		defer gz.Close()
		reader = gz
	}
	reader = &boundedReader{r: reader, remaining: mapping.MaxInputBytes, limit: mapping.MaxInputBytes}

	writer, err := store.NewWriter(dir)
	if err != nil {
		return result, err
	}
	defer func() {
		if err != nil {
			writer.Abort()
		}
	}()
	timestampPath := splitPath(mapping.TimestampPath)
	sourcePath := splitPath(mapping.SourcePath)
	var fields []store.Field
	var arena []byte
	consume := func(index int, raw []byte) error {
		// Every decoder stops here, between records, once ctx ends.
		if index%1024 == 1 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if len(raw) > MaxRecordSize {
			return fmt.Errorf("record %d exceeds the %d MiB limit", index, MaxRecordSize>>20)
		}
		fields, arena = fields[:0], arena[:0]
		var timeValue, sourceValue any
		timeFound, sourceFound := false, false
		isObject, err := value.ObjectFields(raw, func(key string, rawValue []byte) error {
			start := len(arena)
			var decoded any
			arena, decoded = encodeField(arena, rawValue)
			fields = append(fields, store.Field{Name: recordKey(key), Encoded: arena[start:len(arena):len(arena)]})
			// A repeated key keeps its first value, as the stored column does.
			if len(timestampPath) > 0 && key == timestampPath[0] && !timeFound {
				timeValue, timeFound = lookup(decoded, rawValue, timestampPath[1:])
			}
			if len(sourcePath) > 0 && key == sourcePath[0] && !sourceFound {
				sourceValue, sourceFound = lookup(decoded, rawValue, sourcePath[1:])
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("decode record %d: %w", index, err)
		}
		if !isObject {
			return fmt.Errorf("record %d is not a JSON object", index)
		}
		// Fields point into the arena, which may have moved while growing.
		offset := 0
		for i := range fields {
			n := len(fields[i].Encoded)
			fields[i].Encoded = arena[offset : offset+n : offset+n]
			offset += n
		}
		ticks, err := parseTimestamp(timeValue, timeFound, mapping)
		if err != nil {
			if mapping.SkipInvalidTimestamps {
				result.Skipped++
				return nil
			}
			return fmt.Errorf("record %d: %w", index, err)
		}
		if len(sourcePath) > 0 {
			source := ""
			if sourceFound {
				source = value.ToString(sourceValue)
			}
			if source == "" {
				source = mapping.Source
			}
			fields = append(fields, store.Field{Name: SourceColumn, Encoded: store.EncodeJSONValue(nil, source)})
		}
		return writer.Append(store.Row{Time: ticks, Fields: fields})
	}
	switch mapping.Format {
	case FormatCSV:
		err = decodeCSV(reader, consume)
	case FormatEVTX:
		err = decodeEVTX(reader, dir, consume)
	default:
		err = decodeJSON(reader, consume)
	}
	if err != nil {
		return result, err
	}
	result.Meta, err = writer.Close(result.Skipped)
	return result, err
}

// encodeField encodes one top-level value. Strings holding JSON objects or
// arrays, as CSV exports and audit logs often contain, are decoded, at any
// depth. It returns the decoded value for objects whose nested keys might
// be looked up, or nil.
func encodeField(b []byte, raw []byte) ([]byte, any) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return b, nil
	}
	// JSON is stored exactly as value.AppendJSON writes it, so searches
	// can match its bytes in place and tostring can return them as they are.
	if (raw[0] == '{' || raw[0] == '[') && !bytes.Contains(raw, []byte(`"{`)) && !bytes.Contains(raw, []byte(`"[`)) &&
		value.PlainJSON(raw) && value.SortedJSON(raw) {
		return store.EncodeRawJSON(b, raw), nil
	}
	v, err := value.ParseJSON(raw)
	if err != nil {
		return b, nil
	}
	if s, ok := v.(string); ok {
		nested, ok := embeddedJSON(s)
		if !ok {
			return store.EncodeJSONValue(b, s), s
		}
		v = nested
	}
	v = expandEmbedded(v, 0)
	return store.EncodeJSONValue(b, v), v
}

func embeddedJSON(s string) (any, bool) {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	v, err := value.ParseJSONString(trimmed)
	return v, err == nil
}

func expandEmbedded(v any, depth int) any {
	if depth > 32 {
		return v
	}
	switch x := v.(type) {
	case string:
		if nested, ok := embeddedJSON(x); ok {
			return expandEmbedded(nested, depth+1)
		}
	case value.Bag:
		for k, item := range x {
			x[k] = expandEmbedded(item, depth+1)
		}
	case []any:
		for i, item := range x {
			x[i] = expandEmbedded(item, depth+1)
		}
	}
	return v
}

// splitPath splits a dotted path. A key containing a dot writes it as
// `\.`, as in v1's GJSON paths: host\.name is the key "host.name".
func splitPath(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	var keys []string
	var key strings.Builder
	for i := 0; i < len(path); i++ {
		switch {
		case path[i] == '\\' && i+1 < len(path) && path[i+1] == '.':
			key.WriteByte('.')
			i++
		case path[i] == '.':
			keys = append(keys, key.String())
			key.Reset()
		default:
			key.WriteByte(path[i])
		}
	}
	return append(keys, key.String())
}

// lookup follows keys below a top-level value.
func lookup(decoded any, raw []byte, keys []string) (any, bool) {
	if decoded == nil {
		v, err := value.ParseJSON(bytes.TrimSpace(raw))
		if err != nil {
			return nil, false
		}
		decoded = expandEmbedded(v, 0)
	}
	current := decoded
	for _, key := range keys {
		switch x := current.(type) {
		case value.Bag:
			next, ok := x[key]
			if !ok {
				return nil, false
			}
			current = next
		case []any:
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || index >= len(x) {
				return nil, false
			}
			current = x[index]
		default:
			return nil, false
		}
	}
	return current, current != nil
}

func parseTimestamp(v any, found bool, mapping Mapping) (int64, error) {
	if mapping.TimestampPath == "" {
		return 0, nil
	}
	if !found {
		return 0, fmt.Errorf("no timestamp at %q", mapping.TimestampPath)
	}
	format := strings.TrimSpace(mapping.TimestampFormat)
	text := value.ToString(v)
	var t time.Time
	var err error
	switch strings.ToLower(format) {
	case "", "auto":
		n, isNumber := 0.0, false
		switch x := v.(type) {
		case int64:
			if ticks, ok := unixIntTicks(x); ok {
				return ticks, nil
			}
		case float64:
			n, isNumber = x, true
		case string:
			// CSV cells and quoted JSON numbers hold Unix time as text,
			// but eight or four digits that read as a date, as 20231105
			// or 2023, are the date.
			trimmed := strings.TrimSpace(x)
			if len(trimmed) == 8 || len(trimmed) == 4 {
				if d, ok := value.ParseDatetime(trimmed); ok {
					return int64(d), nil
				}
			}
			if f, err := strconv.ParseFloat(trimmed, 64); err == nil && unixText.MatchString(trimmed) {
				n, isNumber = f, true
			}
		}
		if isNumber {
			if ticks, ok := unixTicks(n); ok {
				return ticks, nil
			}
		} else if d, ok := value.ParseDatetime(text); ok {
			return int64(d), nil
		}
		return 0, fmt.Errorf("timestamp %q is not a recognized datetime or Unix time", text)
	case "rfc3339":
		t, err = time.Parse(time.RFC3339Nano, text)
	case "unix", "unix_ms":
		unit, name := float64(value.TicksPerSecond), "Unix seconds"
		if strings.EqualFold(format, "unix_ms") {
			unit, name = value.TicksPerMillisecond, "Unix milliseconds"
		}
		n, parseErr := strconv.ParseFloat(text, 64)
		ticks := n * unit
		if parseErr != nil || !inDatetimeRange(ticks) {
			return 0, fmt.Errorf("timestamp %q is not %s within years 1 to 9999", text, name)
		}
		return int64(math.Round(ticks)), nil
	default:
		t, err = time.Parse(format, text)
	}
	if err != nil {
		return 0, fmt.Errorf("timestamp %q does not match %q", text, format)
	}
	if t.Year() < 1 || t.Year() > 9999 {
		return 0, fmt.Errorf("timestamp %q is outside years 1 to 9999", text)
	}
	return int64(value.FromTime(t)), nil
}

// inDatetimeRange reports whether ticks since the Unix epoch fall within
// KQL's datetime range. NaN and infinities do not.
func inDatetimeRange(ticks float64) bool {
	return ticks >= float64(value.MinDatetime) && ticks <= float64(value.MaxDatetime)
}

// unixTicks reads auto Unix time as seconds, milliseconds, microseconds or
// nanoseconds, told apart by magnitude: seconds reach year 5138 before
// milliseconds begin (1973), and so on. Values outside KQL's datetime
// range are refused rather than wrapped.
func unixTicks(n float64) (int64, bool) {
	a := math.Abs(n)
	var ticks float64
	switch {
	case math.IsNaN(n) || math.IsInf(n, 0):
		return 0, false
	case a < 1e11:
		ticks = n * value.TicksPerSecond
	case a < 1e14:
		ticks = n * value.TicksPerMillisecond
	case a < 1e17:
		ticks = n * value.TicksPerMicrosecond
	default:
		ticks = n / 100
	}
	if !inDatetimeRange(ticks) {
		return 0, false
	}
	return int64(math.Round(ticks)), true
}

// unixIntTicks is unixTicks for integers, exact for nanoseconds.
func unixIntTicks(n int64) (int64, bool) {
	if n == math.MinInt64 {
		return 0, false
	}
	a := max(n, -n)
	var ticks int64
	switch {
	case a < 1e11:
		ticks = n * value.TicksPerSecond
	case a < 1e14:
		ticks = n * value.TicksPerMillisecond
	case a < 1e17:
		ticks = n * value.TicksPerMicrosecond
	default:
		ticks = n / 100
	}
	// Each scale keeps the product within int64; the range check rejects
	// years before 1 or after 9999.
	if ticks < int64(value.MinDatetime) || ticks > int64(value.MaxDatetime) {
		return 0, false
	}
	return ticks, true
}

// unixText is a number written as text, such as a CSV epoch column.
var unixText = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

type boundedReader struct {
	r         io.Reader
	remaining int64
	limit     int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		var probe [1]byte
		if n, _ := b.r.Read(probe[:]); n > 0 {
			return 0, fmt.Errorf("input exceeds the %d byte limit", b.limit)
		}
		return 0, io.EOF
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	return n, err
}

func decodeJSON(input io.Reader, consume func(int, []byte) error) error {
	reader := bufio.NewReaderSize(input, 1<<16)
	first, err := firstNonSpace(reader)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	if first == '[' {
		decoder := json.NewDecoder(reader)
		if _, err := decoder.Token(); err != nil {
			return fmt.Errorf("read JSON array: %w", err)
		}
		count := 0
		for decoder.More() {
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return fmt.Errorf("decode record %d: %w", count+1, err)
			}
			count++
			if err := consume(count, raw); err != nil {
				return err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return fmt.Errorf("close JSON array: %w", err)
		}
		// Anything after the array would be dropped silently otherwise.
		if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
			return fmt.Errorf("unexpected data after the JSON array (use one array, or one JSON value per line)")
		}
		return nil
	}
	// NDJSON, or concatenated objects. A record may span lines, so lines
	// are joined until they form one complete value.
	count := 0
	var pending []byte
	for {
		line, err := readLine(reader, MaxRecordSize+2)
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read record %d: %w", count+1, err)
		}
		pending = append(pending, line...)
		for {
			trimmed := bytes.TrimLeft(pending, " \t\r\n")
			if len(trimmed) == 0 {
				pending = pending[:0]
				break
			}
			n := value.SkipJSON(trimmed)
			if n < 0 {
				if len(trimmed) > MaxRecordSize {
					return fmt.Errorf("record %d exceeds the %d MiB limit or is malformed", count+1, MaxRecordSize>>20)
				}
				if errors.Is(err, io.EOF) {
					return fmt.Errorf("decode record %d: malformed JSON", count+1)
				}
				pending = trimmed
				break
			}
			count++
			if consumeErr := consume(count, trimmed[:n]); consumeErr != nil {
				return consumeErr
			}
			pending = append(pending[:0], trimmed[n:]...)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func readLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, fmt.Errorf("a line exceeds the %d MiB record limit", MaxRecordSize>>20)
		}
		line = append(line, fragment...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func firstNonSpace(reader *bufio.Reader) (byte, error) {
	for {
		c, err := reader.ReadByte()
		if err != nil {
			return 0, err
		}
		if c == 0xEF {
			// A UTF-8 byte order mark.
			if next, _ := reader.Peek(2); bytes.Equal(next, []byte{0xBB, 0xBF}) {
				reader.Discard(2)
				continue
			}
		}
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return c, reader.UnreadByte()
		}
	}
}

func decodeCSV(input io.Reader, consume func(int, []byte) error) error {
	buffered := bufio.NewReader(input)
	if prefix, _ := buffered.Peek(3); bytes.Equal(prefix, []byte{0xEF, 0xBB, 0xBF}) {
		buffered.Discard(3)
	}
	reader := csv.NewReader(buffered)
	reader.ReuseRecord = true
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read CSV header: %w", err)
	}
	header = append([]string(nil), header...)
	seen := map[string]bool{}
	for i, name := range header {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("CSV header column %d is empty", i+1)
		}
		if seen[name] {
			return fmt.Errorf("CSV header %q appears more than once", name)
		}
		seen[name] = true
	}
	count := 0
	var raw []byte
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode CSV record %d: %w", count+1, err)
		}
		raw = append(raw[:0], '{')
		for i, field := range record {
			if i > 0 {
				raw = append(raw, ',')
			}
			raw = value.AppendQuoted(raw, header[i])
			raw = append(raw, ':')
			raw = value.AppendQuoted(raw, field)
		}
		raw = append(raw, '}')
		count++
		if err := consume(count, raw); err != nil {
			return err
		}
	}
}

// FormatFor infers a format from a file name when none is configured.
func FormatFor(path, configured string) (string, error) {
	format := strings.ToLower(strings.TrimSpace(configured))
	switch format {
	case "", "auto":
		base := strings.ToLower(path)
		base = strings.TrimSuffix(base, ".gz")
		switch {
		case strings.HasSuffix(base, ".csv"):
			return FormatCSV, nil
		case strings.HasSuffix(base, ".evtx"):
			return FormatEVTX, nil
		}
		return FormatJSON, nil
	case FormatJSON, "ndjson", "jsonl":
		return FormatJSON, nil
	case FormatCSV, FormatEVTX:
		return format, nil
	}
	return "", fmt.Errorf("unsupported format %q; expected auto, json, csv or evtx", configured)
}

// MaxInputBytesFromEnv reads STRIEM_MAX_INPUT_BYTES.
func MaxInputBytesFromEnv() (int64, error) {
	text := strings.TrimSpace(os.Getenv("STRIEM_MAX_INPUT_BYTES"))
	if text == "" {
		return DefaultMaxInputBytes, nil
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("STRIEM_MAX_INPUT_BYTES must be a positive number of bytes, got %q", text)
	}
	return n, nil
}
