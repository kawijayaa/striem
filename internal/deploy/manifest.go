// Package deploy reads the deployment manifest and builds its datasets.
package deploy

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/catalog"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/progress"
	"gopkg.in/yaml.v3"
)

// Manifest is the deployment configuration file.
type Manifest struct {
	ChallengeName      string `json:"challengeName" yaml:"challengeName"`
	Flag               string `json:"flag" yaml:"flag"`
	SubmissionCooldown string `json:"submissionCooldown" yaml:"submissionCooldown"`
	// MaxSubmissionCooldown caps the cooldown, which doubles with each wrong
	// answer after the tenth.
	MaxSubmissionCooldown string `json:"maxSubmissionCooldown" yaml:"maxSubmissionCooldown"`
	// FullTextIndex is accepted for compatibility; v2 always searches text.
	FullTextIndex bool       `json:"fullTextIndex" yaml:"fullTextIndex"`
	Questions     []Question `json:"questions" yaml:"questions"`
	Datasets      []Dataset  `json:"datasets" yaml:"datasets"`
}

// Question is one challenge question.
type Question struct {
	ID              string   `json:"id" yaml:"id"`
	Revision        int      `json:"revision" yaml:"revision"`
	Title           string   `json:"title" yaml:"title"`
	Prompt          string   `json:"prompt" yaml:"prompt"`
	AcceptedAnswers []string `json:"acceptedAnswers" yaml:"acceptedAnswers"`
	CaseSensitive   bool     `json:"caseSensitive" yaml:"caseSensitive"`
}

// Dataset is one evidence file, or several of a kind.
type Dataset struct {
	Name  string `json:"name" yaml:"name"`
	Table string `json:"table" yaml:"table"`
	// Path names a file, or several with *, ? and [...].
	Path            string `json:"path" yaml:"path"`
	Format          string `json:"format" yaml:"format"`
	Source          string `json:"source" yaml:"source"`
	SourcePath      string `json:"sourcePath" yaml:"sourcePath"`
	TimestampPath   string `json:"timestampPath" yaml:"timestampPath"`
	TimestampFormat string `json:"timestampFormat" yaml:"timestampFormat"`
	// Timezone is the IANA name of the zone of timestamps that name none,
	// and TimestampYear the year of a file's first record; both are for
	// timestampFormat layouts that lack them.
	Timezone      string `json:"timezone" yaml:"timezone"`
	TimestampYear int    `json:"timestampYear" yaml:"timestampYear"`
	// Pattern is a regular expression whose named groups become the columns
	// of a text file's lines.
	Pattern string `json:"pattern" yaml:"pattern"`
	// Delimiter separates the columns of a CSV file: one character, or tab.
	Delimiter string `json:"delimiter" yaml:"delimiter"`
	// RecordsPath names the array holding the records of a JSON file.
	RecordsPath string `json:"recordsPath" yaml:"recordsPath"`
	// InvalidTimestamps is "fail" (the default) or "skip".
	InvalidTimestamps string `json:"invalidTimestamps" yaml:"invalidTimestamps"`
	// InvalidRecords says what to do with malformed or damaged records:
	// "fail" (the default) or "skip", which leaves them out and counts them.
	InvalidRecords string `json:"invalidRecords" yaml:"invalidRecords"`
	// IndexedPaths is accepted for compatibility; v2 indexes on its own.
	IndexedPaths []string `json:"indexedPaths" yaml:"indexedPaths"`
}

// mapping checks the dataset's settings and returns how to read its files.
func (d Dataset) mapping() (ingest.Mapping, error) {
	m := ingest.Mapping{
		Source:                d.Source,
		SourcePath:            d.SourcePath,
		TimestampPath:         d.TimestampPath,
		TimestampFormat:       d.TimestampFormat,
		TimestampYear:         d.TimestampYear,
		Pattern:               d.Pattern,
		RecordsPath:           d.RecordsPath,
		SkipInvalidTimestamps: d.InvalidTimestamps == "skip",
		SkipInvalidRecords:    d.InvalidRecords == "skip",
	}
	if d.Timezone != "" || d.TimestampYear != 0 {
		switch strings.ToLower(strings.TrimSpace(d.TimestampFormat)) {
		case "", "auto", "rfc3339", "unix", "unix_ms":
			return m, fmt.Errorf("timezone and timestampYear need a timestampFormat layout, such as Jan _2 15:04:05")
		}
	}
	if d.TimestampYear < 0 || d.TimestampYear > 9998 {
		return m, fmt.Errorf("timestampYear must be between 1 and 9998")
	}
	if d.Timezone != "" {
		location, err := time.LoadLocation(d.Timezone)
		if err != nil || d.Timezone == "Local" {
			return m, fmt.Errorf("timezone %q is not an IANA name, such as Europe/Berlin", d.Timezone)
		}
		m.Location = location
	}
	if d.Pattern != "" {
		if _, err := ingest.CompilePattern(d.Pattern); err != nil {
			return m, err
		}
	}
	switch delimiter := []rune(d.Delimiter); {
	case d.Delimiter == "":
	case d.Delimiter == "tab":
		m.Delimiter = '\t'
	case len(delimiter) != 1 || strings.ContainsRune("\"\r\n\x00\ufeff\ufffd", delimiter[0]):
		return m, fmt.Errorf("delimiter must be one character other than a quote, or tab")
	default:
		m.Delimiter = delimiter[0]
	}
	return m, nil
}

// formatOf returns the format of one of the dataset's files. A setting that
// belongs to one format decides where the file's name does not.
func (d Dataset) formatOf(path string) (string, error) {
	format, err := ingest.FormatFor(path, d.Format)
	if err != nil {
		return "", err
	}
	for _, setting := range []struct{ name, value, format string }{
		{"pattern", d.Pattern, ingest.FormatText},
		{"delimiter", d.Delimiter, ingest.FormatCSV},
		{"recordsPath", d.RecordsPath, ingest.FormatJSON},
	} {
		if setting.value == "" {
			continue
		}
		if format == ingest.FormatAuto {
			format = setting.format
		}
		if format != setting.format {
			return "", fmt.Errorf("%s is for format %s, not %s", setting.name, setting.format, format)
		}
	}
	return format, nil
}

// MaxManifestBytes bounds the manifest file.
const MaxManifestBytes = 4 << 20

// ReadManifest reads and decodes the manifest, rejecting unknown keys.
func ReadManifest(path string) (Manifest, error) {
	file, err := os.Open(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("open deployment manifest: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Manifest{}, fmt.Errorf("stat deployment manifest: %w", err)
	}
	if info.Size() > MaxManifestBytes {
		return Manifest{}, fmt.Errorf("deployment manifest exceeds %d MiB", MaxManifestBytes>>20)
	}
	var manifest Manifest
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode deployment manifest: %w", err)
	}
	manifest.ChallengeName = strings.TrimSpace(manifest.ChallengeName)
	if utf8.RuneCountInString(manifest.ChallengeName) > 120 {
		return Manifest{}, fmt.Errorf("challengeName cannot exceed 120 characters")
	}
	return manifest, nil
}

var questionIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Challenge validates the questions and returns their definition.
func (m Manifest) Challenge() (progress.Challenge, error) {
	cooldown := 3 * time.Second
	if strings.TrimSpace(m.SubmissionCooldown) != "" {
		parsed, err := time.ParseDuration(m.SubmissionCooldown)
		if err != nil {
			return progress.Challenge{}, fmt.Errorf("submissionCooldown: %w", err)
		}
		if parsed < 0 || parsed > time.Minute {
			return progress.Challenge{}, fmt.Errorf("submissionCooldown must be between 0s and 1m")
		}
		cooldown = parsed
	}
	maxCooldown := max(2*time.Minute, cooldown)
	if strings.TrimSpace(m.MaxSubmissionCooldown) != "" {
		parsed, err := time.ParseDuration(m.MaxSubmissionCooldown)
		if err != nil {
			return progress.Challenge{}, fmt.Errorf("maxSubmissionCooldown: %w", err)
		}
		if parsed < cooldown || parsed > time.Hour {
			return progress.Challenge{}, fmt.Errorf("maxSubmissionCooldown must be between submissionCooldown and 1h")
		}
		maxCooldown = parsed
	}
	flag := strings.TrimSpace(m.Flag)
	if len(m.Questions) > 0 && flag == "" {
		return progress.Challenge{}, fmt.Errorf("flag is required when questions are configured")
	}
	if len(m.Questions) == 0 && flag != "" {
		return progress.Challenge{}, fmt.Errorf("flag is set but no questions are configured, so it could never be revealed")
	}
	if utf8.RuneCountInString(flag) > 512 {
		return progress.Challenge{}, fmt.Errorf("flag cannot exceed 512 characters")
	}
	if len(m.Questions) > 100 {
		return progress.Challenge{}, fmt.Errorf("questions cannot contain more than 100 entries")
	}
	challenge := progress.Challenge{Flag: flag, Cooldown: cooldown, MaxCooldown: maxCooldown}
	seen := map[string]bool{}
	for index, q := range m.Questions {
		q.ID = strings.TrimSpace(q.ID)
		if !questionIDPattern.MatchString(q.ID) {
			return progress.Challenge{}, fmt.Errorf("question %d id must match %s", index+1, questionIDPattern)
		}
		if seen[q.ID] {
			return progress.Challenge{}, fmt.Errorf("question id %q is configured more than once", q.ID)
		}
		seen[q.ID] = true
		if q.Revision == 0 {
			q.Revision = 1
		}
		if q.Revision < 1 {
			return progress.Challenge{}, fmt.Errorf("question %q revision must be positive", q.ID)
		}
		q.Title = strings.TrimSpace(q.Title)
		if q.Title == "" || utf8.RuneCountInString(q.Title) > 120 {
			return progress.Challenge{}, fmt.Errorf("question %q title must contain 1 to 120 characters", q.ID)
		}
		q.Prompt = strings.TrimSpace(q.Prompt)
		if q.Prompt == "" || utf8.RuneCountInString(q.Prompt) > 8192 {
			return progress.Challenge{}, fmt.Errorf("question %q prompt must contain 1 to 8192 characters", q.ID)
		}
		if len(q.AcceptedAnswers) == 0 || len(q.AcceptedAnswers) > 20 {
			return progress.Challenge{}, fmt.Errorf("question %q must contain 1 to 20 acceptedAnswers", q.ID)
		}
		answers := make([]string, 0, len(q.AcceptedAnswers))
		keys := map[string]bool{}
		for _, answer := range q.AcceptedAnswers {
			answer = strings.TrimSpace(answer)
			if answer == "" || utf8.RuneCountInString(answer) > 512 {
				return progress.Challenge{}, fmt.Errorf("question %q acceptedAnswers must contain 1 to 512 characters", q.ID)
			}
			key := progress.Normalize(answer, q.CaseSensitive)
			if keys[key] {
				return progress.Challenge{}, fmt.Errorf("question %q contains duplicate acceptedAnswers", q.ID)
			}
			keys[key] = true
			answers = append(answers, answer)
		}
		challenge.Questions = append(challenge.Questions, progress.Question{
			ID: q.ID, Revision: q.Revision, Title: q.Title, Prompt: q.Prompt,
			AcceptedAnswers: answers, CaseSensitive: q.CaseSensitive,
		})
	}
	return challenge, nil
}

// ValidTableName reports whether name can name a dataset table: a KQL
// identifier other than Events, which names every dataset together.
func ValidTableName(name string) bool {
	return len(name) <= 128 && !strings.EqualFold(name, catalog.AllEvents) && catalog.IsIdentifier(name)
}
