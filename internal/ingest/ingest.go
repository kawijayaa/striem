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
	"golang.org/x/text/encoding/unicode"
)

// Formats.
const (
	FormatJSON = "json"
	FormatCSV  = "csv"
	FormatTSV  = "tsv"
	FormatEVTX = "evtx"
	FormatText = "text"
	FormatZeek = "zeek"
	FormatW3C  = "w3c"
	// FormatAuto looks at the start of the file.
	FormatAuto = "auto"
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
	// Location is the time zone of timestamps that name none; nil is UTC.
	Location *time.Location
	// TimestampYear is the year of a file's first record, for formats
	// without one. Later records follow it across New Year.
	TimestampYear int
	// Pattern splits the lines of text files into columns.
	Pattern string
	// Delimiter separates CSV columns; 0 is a comma.
	Delimiter rune
	// RecordsPath names the array holding the records in JSON files.
	RecordsPath string
	// SkipInvalidTimestamps drops records whose timestamp is missing or
	// malformed instead of failing.
	SkipInvalidTimestamps bool
	// SkipInvalidRecords leaves out and counts records that are malformed
	// or damaged instead of failing.
	SkipInvalidRecords bool
	MaxInputBytes      int64
	// LeftOut, if set, is told of the records left out: how many there are,
	// where, and why.
	LeftOut func(where string, n int, reason error)
}

// InvalidRecord is the error for a record that cannot be imported and that
// the mapping does not say to leave out.
type InvalidRecord struct {
	// Where names the record, and its line if it has one.
	Where  string
	Reason error
	// Time says that only its timestamp is unreadable.
	Time bool
}

func (e *InvalidRecord) Error() string {
	if e.Time {
		return e.Where + ": " + e.Reason.Error()
	}
	return e.Where + ": " + e.Reason.Error() + "; repair the file, or set invalidRecords: skip on the dataset to leave such records out"
}

func (e *InvalidRecord) Unwrap() error { return e.Reason }

// Result reports an import.
type Result struct {
	Meta store.Meta
	// Skipped counts records left out for their timestamps, and Invalid
	// those left out, or damaged parts found, under SkipInvalidRecords.
	Skipped int
	Invalid int
}

// errInvalid marks a record that cannot be read as it is, as opposed to a
// failure to read or write files.
type errInvalid struct{ error }

func (e errInvalid) Unwrap() error { return e.error }

var errNotObject = errors.New("not a JSON object")

// importer passes decoded records on and applies the policy for invalid
// ones.
type importer struct {
	// consume stores a record, given its number and JSON.
	consume func(index int, raw []byte) error
	skip    bool
	leftOut func(where string, n int, reason error)
	// records counts the records seen, and lost those left out.
	records int
	lost    int
}

// record passes on the next record, which starts on line, or 0 if lines
// mean nothing.
func (in *importer) record(raw []byte, line int) error {
	in.records++
	err := in.consume(in.records, raw)
	var invalid errInvalid
	if errors.As(err, &invalid) {
		return in.invalid(line, 1, invalid.error)
	}
	return err
}

// invalid reports that n records, the current one first, cannot be read.
func (in *importer) invalid(line, n int, reason error) error {
	where := fmt.Sprintf("record %d", in.records)
	if line > 0 {
		where += fmt.Sprintf(" (line %d)", line)
	}
	return in.damaged(where, n, reason)
}

// damaged is invalid for damage found elsewhere than in one record.
func (in *importer) damaged(where string, n int, reason error) error {
	if in.skip {
		in.lost += n
		if in.leftOut != nil {
			in.leftOut(where, n, reason)
		}
		return nil
	}
	return &InvalidRecord{Where: where, Reason: reason}
}

// File is one input file of a dataset.
type File struct {
	Name string
	// Format replaces the mapping's.
	Format string
	Open   func() (io.ReadCloser, error)
}

// Import reads input into a new segment in dir.
func Import(ctx context.Context, input io.Reader, mapping Mapping, dir string) (Result, error) {
	open := func() (io.ReadCloser, error) { return io.NopCloser(input), nil }
	return ImportFiles(ctx, []File{{Format: mapping.Format, Open: open}}, mapping, dir)
}

// ImportFiles reads files, in order, into one new segment in dir.
func ImportFiles(ctx context.Context, files []File, mapping Mapping, dir string) (result Result, err error) {
	if mapping.MaxInputBytes <= 0 {
		mapping.MaxInputBytes = DefaultMaxInputBytes
	}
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
	var years yearTracker
	consume := func(index int, raw []byte) error {
		// Every decoder stops here, between records, once ctx ends.
		if index%1024 == 1 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if len(raw) > MaxRecordSize {
			return errInvalid{fmt.Errorf("exceeds the %d MiB limit", MaxRecordSize>>20)}
		}
		fields, arena = fields[:0], arena[:0]
		var timeValue, sourceValue any
		timeFound, sourceFound := false, false
		isObject, err := value.ObjectFields(raw, func(key string, rawValue []byte) error {
			start := len(arena)
			var decoded any
			var err error
			if arena, decoded, err = encodeField(arena, rawValue); err != nil {
				return fmt.Errorf("field %q: %w", key, err)
			}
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
			return errInvalid{explainJSON(raw, err)}
		}
		if !isObject {
			return errInvalid{errNotObject}
		}
		// Fields point into the arena, which may have moved while growing.
		offset := 0
		for i := range fields {
			n := len(fields[i].Encoded)
			fields[i].Encoded = arena[offset : offset+n : offset+n]
			offset += n
		}
		ticks, err := parseTimestamp(timeValue, timeFound, mapping, &years)
		if err != nil {
			if mapping.SkipInvalidTimestamps {
				result.Skipped++
				if mapping.LeftOut != nil {
					mapping.LeftOut(fmt.Sprintf("record %d", index), 1, err)
				}
				return nil
			}
			return &InvalidRecord{Where: fmt.Sprintf("record %d", index), Reason: err, Time: true}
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
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		years = yearTracker{}
		in := &importer{consume: consume, skip: mapping.SkipInvalidRecords, leftOut: mapping.LeftOut}
		if err := decodeFile(file, mapping, dir, in); err != nil {
			if len(files) > 1 {
				err = fmt.Errorf("%s: %w", file.Name, err)
			}
			return result, err
		}
		result.Invalid += in.lost
	}
	writer.Invalid = result.Invalid
	result.Meta, err = writer.Close(result.Skipped)
	return result, err
}

// openFile unpacks file and tells its format, reading its first bytes when
// the file says auto.
func openFile(file File, mapping Mapping) (reader io.Reader, format string, closer func(), err error) {
	input, err := file.Open()
	if err != nil {
		return nil, "", nil, err
	}
	defer func() {
		if err != nil {
			input.Close()
		}
	}()
	buffered := bufio.NewReaderSize(input, 1<<16)
	reader = buffered
	if magic, _ := buffered.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(buffered)
		if err != nil {
			return nil, "", nil, fmt.Errorf("open gzip input: %w", err)
		}
		reader = gz
	}
	reader = &boundedReader{r: reader, remaining: mapping.MaxInputBytes, limit: mapping.MaxInputBytes}
	format = file.Format
	if format != FormatEVTX {
		reader = decodeUnicode(reader)
	}
	if format == FormatAuto {
		head := bufio.NewReaderSize(reader, 1<<16)
		start, _ := head.Peek(1024)
		if format, err = sniff(start); err != nil {
			return nil, "", nil, err
		}
		reader = head
	}
	return reader, format, func() { input.Close() }, nil
}

// decodeFile unpacks file and passes its records to in.
func decodeFile(file File, mapping Mapping, dir string, in *importer) error {
	reader, format, closer, err := openFile(file, mapping)
	if err != nil {
		return err
	}
	defer closer()
	switch format {
	case FormatCSV:
		return decodeCSV(reader, in, mapping.Delimiter)
	case FormatTSV:
		return decodeCSV(reader, in, '\t')
	case FormatEVTX:
		return decodeEVTX(reader, dir, in)
	case FormatText:
		return decodeText(reader, in, mapping.Pattern)
	case FormatZeek:
		return decodeZeek(reader, in)
	case FormatW3C:
		return decodeW3C(reader, in)
	}
	if mapping.RecordsPath != "" {
		return decodeRecords(reader, in, mapping.RecordsPath)
	}
	return decodeJSON(reader, in)
}

// decodeUnicode drops a byte order mark, and turns UTF-16 announced by one,
// as Windows PowerShell writes it, into UTF-8.
func decodeUnicode(input io.Reader) io.Reader {
	reader := bufio.NewReaderSize(input, 1<<16)
	mark, _ := reader.Peek(3)
	switch {
	case bytes.HasPrefix(mark, []byte{0xEF, 0xBB, 0xBF}):
		reader.Discard(3)
	case bytes.HasPrefix(mark, []byte{0xFF, 0xFE}), bytes.HasPrefix(mark, []byte{0xFE, 0xFF}):
		return unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Reader(reader)
	}
	return reader
}

// encodeField encodes one top-level value. Strings holding JSON objects or
// arrays, as CSV exports and audit logs often contain, are decoded, at any
// depth. It returns the decoded value for objects whose nested keys might
// be looked up, or nil.
func encodeField(b []byte, raw []byte) ([]byte, any, error) {
	raw = bytes.TrimSpace(raw)
	// JSON is stored exactly as value.AppendJSON writes it, so searches
	// can match its bytes in place and tostring can return them as they are.
	if (raw[0] == '{' || raw[0] == '[') && !bytes.Contains(raw, []byte(`"{`)) && !bytes.Contains(raw, []byte(`"[`)) &&
		value.PlainJSON(raw) && value.SortedJSON(raw) && json.Valid(raw) {
		return store.EncodeRawJSON(b, raw), nil, nil
	}
	v, err := value.ParseJSON(raw)
	if err != nil {
		return b, nil, err
	}
	if s, ok := v.(string); ok {
		nested, ok := embeddedJSON(s)
		if !ok {
			return store.EncodeJSONValue(b, s), s, nil
		}
		v = nested
	}
	v = expandEmbedded(v, 0)
	return store.EncodeJSONValue(b, v), v, nil
}

// explainJSON adds to err, met reading raw, what encoding/json says is
// wrong, which names the character.
func explainJSON(raw []byte, err error) error {
	var into json.RawMessage
	if detail := json.Unmarshal(raw, &into); detail != nil {
		return fmt.Errorf("%w: %v", err, detail)
	}
	return err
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

func parseTimestamp(v any, found bool, mapping Mapping, years *yearTracker) (int64, error) {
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
		location := mapping.Location
		if location == nil {
			location = time.UTC
		}
		t, err = time.ParseInLocation(format, text, location)
	}
	if err != nil {
		return 0, fmt.Errorf("timestamp %q does not match %q", text, format)
	}
	// Go reads a format without a year as year 0.
	if t.Year() == 0 {
		if mapping.TimestampYear == 0 {
			return 0, fmt.Errorf("timestamp %q has no year; set timestampYear on the dataset", text)
		}
		var ok bool
		if t, ok = years.place(t, mapping.TimestampYear); !ok {
			return 0, fmt.Errorf("timestamp %q is not a date in %d", text, t.Year())
		}
	}
	if t.Year() < 1 || t.Year() > 9999 {
		return 0, fmt.Errorf("timestamp %q is outside years 1 to 9999", text)
	}
	return int64(value.FromTime(t)), nil
}

// yearTracker gives years to the timestamps of one file that lack them.
type yearTracker struct{ last time.Time }

// place puts t in the year of the record before, or first for the first
// record. A jump back of more than half a year is a New Year passed, and one
// ahead of nearly a year a late record from before it. It reports whether
// that year has the date.
func (y *yearTracker) place(t time.Time, first int) (time.Time, bool) {
	in := func(year int) time.Time {
		return time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	}
	const day = 24 * time.Hour
	year := first
	if !y.last.IsZero() {
		year = y.last.Year()
		if ahead := in(year).Sub(y.last); ahead < -183*day {
			year++
		} else if ahead > 335*day {
			year--
		}
	}
	placed := in(year)
	if placed.Day() != t.Day() {
		return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC), false // February 29
	}
	y.last = placed
	return placed, true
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

func decodeCSV(input io.Reader, in *importer, delimiter rune) error {
	reader := csv.NewReader(input)
	if delimiter != 0 {
		reader.Comma = delimiter
	}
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
	var raw []byte
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		var malformed *csv.ParseError
		if errors.As(err, &malformed) {
			// A stray quote takes in the lines up to the next one; each
			// of them held a record.
			in.records++
			if err := in.invalid(malformed.StartLine, max(1, malformed.Line-malformed.StartLine+1), err); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("read CSV record %d: %w", in.records+1, err)
		}
		line, _ := reader.FieldPos(0)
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
		if err := in.record(raw, line); err != nil {
			return err
		}
	}
}

// FormatFor infers a format from a file name when none is configured: auto
// when the name does not tell.
func FormatFor(path, configured string) (string, error) {
	format := strings.ToLower(strings.TrimSpace(configured))
	switch format {
	case "", "auto":
		base := strings.ToLower(path)
		base = strings.TrimSuffix(base, ".gz")
		switch {
		case strings.HasSuffix(base, ".csv"):
			return FormatCSV, nil
		case strings.HasSuffix(base, ".tsv"):
			return FormatTSV, nil
		case strings.HasSuffix(base, ".evtx"):
			return FormatEVTX, nil
		case strings.HasSuffix(base, ".json"), strings.HasSuffix(base, ".ndjson"), strings.HasSuffix(base, ".jsonl"):
			return FormatJSON, nil
		}
		return FormatAuto, nil
	case FormatJSON, "ndjson", "jsonl":
		return FormatJSON, nil
	case FormatCSV, FormatTSV, FormatEVTX, FormatText, FormatZeek, FormatW3C:
		return format, nil
	}
	return "", fmt.Errorf("unsupported format %q; expected auto, json, csv, tsv, evtx, text, zeek or w3c", configured)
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
