package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/value"
)

const (
	// guessRecords is how many records a guess looks at.
	guessRecords = 200
	// guessBytes is how much of a file is searched for the records of a
	// JSON object. A whole record can be as long.
	guessBytes = ingest.MaxRecordSize + 1<<10
)

// guess suggests how to read the file at path. What it cannot tell it
// leaves unset; the note says what the user should check.
func guess(ctx context.Context, path string) (d deploy.Dataset, note string) {
	d = deploy.Dataset{Name: filepath.Base(path), Table: tableName(path), Path: path}
	format, err := ingest.FormatFor(path, "")
	if err != nil {
		return d, ""
	}
	file := ingest.File{Name: path, Format: format, Open: func() (io.ReadCloser, error) { return os.Open(path) }}
	sampled, err := deploySample(ctx, d, 1)
	d.Format = sampled.Format
	if err != nil && d.Format == ingest.FormatAuto {
		return d, "" // unreadable, or neither text nor EVTX
	}
	switch d.Format {
	case ingest.FormatJSON:
		if head, err := ingest.Head(file, guessBytes); err == nil {
			d.RecordsPath = recordsPath(head)
		}
	case ingest.FormatCSV:
		if head, err := ingest.Head(file, 64<<10); err == nil {
			d.Delimiter = delimiterOf(head)
		}
	case ingest.FormatText:
		if head, err := ingest.Head(file, 64<<10); err == nil {
			if delimiter, ok := tabular(head); ok {
				d.Format, d.Delimiter = ingest.FormatCSV, delimiter
			}
		}
	}
	sampled, _ = deploySample(ctx, d, guessRecords)
	if d.Format == ingest.FormatText {
		d.Pattern = linePattern(sampled.Records)
		if d.Pattern == "" {
			return d, "No known line format matched, so each line is one Message without a time."
		}
		sampled, _ = deploySample(ctx, d, guessRecords)
	}
	note = guessTimestamp(&d, sampled.Records)
	return d, note
}

func deploySample(ctx context.Context, d deploy.Dataset, limit int) (ingest.Sampled, error) {
	sampled, _, err := deploy.Sample(ctx, d, limit, 0)
	return sampled, err
}

var (
	knownExtension = regexp.MustCompile(`(?i)\.(json|ndjson|jsonl|csv|tsv|evtx|log|txt)$`)
	notIdentifier  = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

// tableName makes a table name of a file's: signins.ndjson.gz is Signins.
func tableName(path string) string {
	name := filepath.Base(path)
	if trimmed := name[:len(name)-len(filepath.Ext(name))]; strings.EqualFold(filepath.Ext(name), ".gz") {
		name = trimmed
	}
	name = knownExtension.ReplaceAllString(name, "")
	name = strings.Trim(notIdentifier.ReplaceAllString(name, "_"), "_")
	if name == "" {
		return "Logs"
	}
	if name[0] >= '0' && name[0] <= '9' {
		name = "Log_" + name
	}
	name = strings.ToUpper(name[:1]) + name[1:]
	name = name[:min(len(name), 100)]
	if !deploy.ValidTableName(name) {
		name += "_log"
	}
	return name
}

// recordsPath finds the array of records in a JSON file that is one object
// around it, as CloudTrail's {"Records": [...]}. A file of several objects
// holds a record in each, whatever arrays they have.
func recordsPath(head []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(head))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return ""
	}
	path := ""
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return path
		}
		start := decoder.InputOffset()
		rest := bytes.TrimLeft(head[start:], ": \t\r\n")
		isRecords := path == "" && len(rest) > 1 && rest[0] == '[' && bytes.HasPrefix(bytes.TrimLeft(rest[1:], " \t\r\n"), []byte("{"))
		if name, ok := key.(string); ok && isRecords {
			path = strings.ReplaceAll(name, ".", `\.`)
		}
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			// The object is longer than a record can be.
			return path
		}
	}
	if _, err := decoder.Token(); err != nil {
		return path
	}
	if decoder.More() {
		return ""
	}
	return path
}

// delimiterOf returns the delimiter setting for a CSV header, or nothing
// for a comma.
func delimiterOf(head []byte) string {
	line, _, _ := bytes.Cut(head, []byte("\n"))
	best, most := "", bytes.Count(line, []byte(","))
	for _, d := range []struct{ character, setting string }{{";", ";"}, {"\t", "tab"}, {"|", "|"}} {
		if n := bytes.Count(line, []byte(d.character)); n > most {
			best, most = d.setting, n
		}
	}
	return best
}

var headerCell = regexp.MustCompile(`^[A-Za-z_@#][\w @#./()%:-]{0,63}$`)

// tabular reports whether text without a telling name is CSV: a header of
// at least three names, then as many values on every line.
func tabular(head []byte) (delimiter string, ok bool) {
	// The last line may be cut off.
	if i := bytes.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	}
	delimiter = delimiterOf(head)
	reader := csv.NewReader(bytes.NewReader(head))
	switch delimiter {
	case "":
	case "tab":
		reader.Comma = '\t'
	default:
		reader.Comma = rune(delimiter[0])
	}
	header, err := reader.Read()
	if err != nil || len(header) < 3 || slices.ContainsFunc(header, func(cell string) bool { return !headerCell.MatchString(cell) }) {
		return "", false
	}
	for lines := 0; ; lines++ {
		if _, err := reader.Read(); err != nil {
			return delimiter, err == io.EOF && lines > 0
		}
	}
}

// linePatterns split the lines of common text logs, most telling first.
var linePatterns = []string{
	// Apache's and nginx's combined and common formats.
	`^(?P<client>\S+) \S+ (?P<user>\S+) \[(?P<time>[^\]]+)\] "(?P<request>(?:[^"\\]|\\.)*)" (?P<status>\d+) (?P<bytes>\S+)(?: "(?P<referrer>(?:[^"\\]|\\.)*)" "(?P<agent>(?:[^"\\]|\\.)*)")?`,
	// Syslog, with the traditional timestamp and with an ISO one.
	`^(?:<(?P<priority>\d+)>)?(?P<time>[A-Z][a-z]{2} [ \d]\d [\d:]{8}) (?P<host>\S+) (?P<process>[^\[:]+)(?:\[(?P<pid>\d+)\])?: (?P<text>.*)$`,
	`^(?P<time>\d{4}-\d\d-\d\dT\S+) (?P<host>\S+) (?P<process>[^\[: ]+)(?:\[(?P<pid>\d+)\])?: (?P<text>.*)$`,
	// Any line that starts with a date and time.
	`^\[?(?P<time>\d{4}[-/]\d\d[-/]\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?)\]?\s+(?P<text>.*)$`,
}

// linePattern returns the first known pattern that every sampled line
// matches: an import refuses the others, or leaves them out.
func linePattern(records []ingest.SampledRecord) string {
	if len(records) == 0 {
		return ""
	}
	for _, pattern := range linePatterns {
		re := regexp.MustCompile(pattern)
		if !slices.ContainsFunc(records, func(r ingest.SampledRecord) bool {
			line, _ := r.Values[ingest.MessageColumn].(string)
			return !re.MatchString(line)
		}) {
			return pattern
		}
	}
	return ""
}

// timeNames are names timestamps go by, best first, without punctuation.
var timeNames = []string{
	"timestamp", "timegenerated", "eventtime", "systemtime", "time", "ts", "datetime", "utctime",
	"creationtime", "creationdate", "createddatetime", "activitydatetime", "timecreated", "date",
}

var (
	timeWord    = regexp.MustCompile(`(?i)time|date|stamp|^ts$|^_?t$`)
	otherTime   = regexp.MustCompile(`(?i)expir|end|modif|birth|update|last|receiv|ingest|zone|offset|duration|elapsed|taken`)
	dateAndTime = regexp.MustCompile(`^\W*\w+[-/. ]\w+[-/., ]+\d+[T: ].*\d\d?:\d\d`)
	slashDate   = regexp.MustCompile(`^(\d{1,2})/(\d{1,2})/\d{4}`)
)

// timeLayouts are timestamps that auto does not read, or reads differently.
var timeLayouts = []string{
	"02/Jan/2006:15:04:05 -0700", "Jan _2 15:04:05", "02/Jan/2006:15:04:05",
	"2/01/2006 3:04:05 PM", "2/01/2006 15:04:05", "2/01/2006 15:04", "2/01/2006",
	"01/02/06 15:04:05", "02.01.2006 15:04:05", "02-Jan-2006 15:04:05", "Jan _2, 2006 3:04:05 PM",
	"Mon Jan _2 15:04:05 2006", "20060102150405",
}

// guessTimestamp picks the field that names every record's time best, and
// returns what is uncertain about it.
func guessTimestamp(d *deploy.Dataset, records []ingest.SampledRecord) string {
	if len(records) == 0 {
		return ""
	}
	best, bestScore := *d, -1
	for _, field := range fieldPaths(records) {
		score := timeScore(field.keys)
		if score < 0 && writtenAsTime(records, field.keys) {
			score = 100*len(timeNames) + len(field.keys)
		}
		if score < 0 || bestScore >= 0 && score >= bestScore {
			continue
		}
		candidate := *d
		candidate.TimestampPath = field.path
		if layoutFor(&candidate, records, field.keys) {
			best, bestScore = candidate, score
		}
	}
	*d = best
	if bestScore < 0 {
		return "No time field found. Pick one below, or import without times."
	}
	if d.TimestampYear != 0 {
		return "The times have no year. It was taken from when the file last changed."
	}
	if d.TimestampFormat == "" && dayAndMonthUnclear(d, records) {
		return "The dates were read as month/day/year. For day/month, use a time format such as 2/01/2006 3:04:05 PM."
	}
	return ""
}

// timeScore ranks a field by its name, lower being better, or returns -1
// for one that does not sound like a time.
func timeScore(keys []string) int {
	last := keys[len(keys)-1]
	name := strings.ToLower(notIdentifier.ReplaceAllString(last, ""))
	rank := slices.Index(timeNames, name)
	switch {
	case rank >= 0:
	case timeWord.MatchString(last) && !otherTime.MatchString(last):
		rank = len(timeNames)
	case timeWord.MatchString(last):
		rank = 2 * len(timeNames)
	default:
		return -1
	}
	return rank*10 + len(keys)
}

// writtenAsTime reports whether a field holds text with a date and a time in
// every record, whatever its name.
func writtenAsTime(records []ingest.SampledRecord, keys []string) bool {
	return !slices.ContainsFunc(records, func(r ingest.SampledRecord) bool {
		text, _ := fieldValue(r.Values, keys).(string)
		return len(text) > 40 || !dateAndTime.MatchString(text)
	})
}

// layoutFor finds the format in which every record has a plausible time.
func layoutFor(d *deploy.Dataset, records []ingest.SampledRecord, keys []string) bool {
	reads := func() bool {
		sample := ingest.Mapping{TimestampPath: d.TimestampPath, TimestampFormat: d.TimestampFormat, TimestampYear: d.TimestampYear}
		times, failed := ingest.Times(records, sample)
		for i, at := range times {
			if failed[i] != nil {
				return false
			}
			if year := at.Time().Year(); year < 1980 || year > 2100 {
				return false
			}
		}
		return true
	}
	if reads() {
		return true
	}
	for _, layout := range timeLayouts {
		d.TimestampFormat = layout
		if !strings.Contains(layout, "06") {
			d.TimestampYear = firstYear(d.Path, records, keys, layout)
		}
		if reads() {
			return true
		}
		d.TimestampFormat, d.TimestampYear = "", 0
	}
	return false
}

// firstYear is the year of the first record of a log without years: that in
// which the file last changed, or the one before if the log starts later in
// the year than it ended.
func firstYear(path string, records []ingest.SampledRecord, keys []string, layout string) int {
	changed := time.Now()
	if info, err := os.Stat(path); err == nil {
		changed = info.ModTime()
	}
	text, _ := records[0].Values[keys[0]].(string)
	first, err := time.Parse(layout, text)
	if err == nil && first.AddDate(changed.Year(), 0, 0).After(changed.AddDate(0, 0, 1)) {
		return changed.Year() - 1
	}
	return changed.Year()
}

// dayAndMonthUnclear reports whether the times are written as 3/4/2024 and
// would read either way round.
func dayAndMonthUnclear(d *deploy.Dataset, records []ingest.SampledRecord) bool {
	for _, field := range fieldPaths(records) {
		if field.path != d.TimestampPath {
			continue
		}
		slashes := false
		for _, r := range records {
			text, _ := fieldValue(r.Values, field.keys).(string)
			if m := slashDate.FindStringSubmatch(strings.TrimSpace(text)); m != nil {
				slashes = true
				if len(m[2]) == 2 && m[2] > "12" {
					return false
				}
			}
		}
		return slashes
	}
	return false
}

type fieldPath struct {
	path string
	keys []string
}

// fieldPaths lists the paths of the records' plain values, in the order
// they first appear.
func fieldPaths(records []ingest.SampledRecord) []fieldPath {
	var out []fieldPath
	seen := map[string]bool{}
	var walk func(prefix fieldPath, key string, v any)
	walk = func(prefix fieldPath, key string, v any) {
		field := fieldPath{path: strings.ReplaceAll(key, ".", `\.`), keys: append(slices.Clone(prefix.keys), key)}
		if prefix.path != "" {
			field.path = prefix.path + "." + field.path
		}
		switch v := v.(type) {
		case value.Bag:
			if len(field.keys) >= 6 {
				return
			}
			names := make([]string, 0, len(v))
			for name := range v {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				walk(field, name, v[name])
			}
		case []any, nil:
		default:
			if !seen[field.path] && len(out) < 500 {
				seen[field.path] = true
				out = append(out, field)
			}
		}
	}
	for _, record := range records {
		for _, name := range record.Names {
			walk(fieldPath{}, name, record.Values[name])
		}
	}
	return out
}

func fieldValue(v any, keys []string) any {
	for _, key := range keys {
		bag, ok := v.(value.Bag)
		if !ok {
			return nil
		}
		v = bag[key]
	}
	return v
}
