// Package progress keeps challenge answers in one JSON file.
package progress

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"
)

// Challenge is the deployment's questions and flag.
type Challenge struct {
	Flag     string
	Cooldown time.Duration
	// MaxCooldown caps the escalating cooldown.
	MaxCooldown time.Duration
	Questions   []Question
}

// Question is one challenge question.
type Question struct {
	ID              string
	Revision        int
	Title           string
	Prompt          string
	AcceptedAnswers []string
	CaseSensitive   bool
}

// freeAttempts is how many wrong answers a question takes at the base
// cooldown. Each later one doubles it, up to MaxCooldown, so a small
// answer space cannot be guessed exhaustively during an event.
const freeAttempts = 10

// minimumEscalation is where escalation starts when the configured
// cooldown is shorter, so a zero cooldown still bounds guessing.
const minimumEscalation = time.Second

// MaxAnswerLength bounds a submitted answer in bytes.
const MaxAnswerLength = 2048

// ErrQuestionNotFound reports an unknown question id.
var ErrQuestionNotFound = errors.New("question not found")

// ErrAnswerTooLong reports an answer over MaxAnswerLength.
var ErrAnswerTooLong = errors.New("answer is too long")

func (c Challenge) cooldownAfter(attempts int) time.Duration {
	if attempts <= freeAttempts {
		return c.Cooldown
	}
	limit := max(c.MaxCooldown, c.Cooldown, minimumEscalation)
	cooldown := max(c.Cooldown, minimumEscalation)
	for attempt := freeAttempts; attempt < attempts && cooldown < limit; attempt++ {
		cooldown *= 2
	}
	return min(cooldown, limit)
}

// Normalize folds an answer for comparison: NFKC, collapsed whitespace
// and, unless caseSensitive, lower case.
func Normalize(answer string, caseSensitive bool) string {
	answer = norm.NFKC.String(answer)
	if !caseSensitive {
		answer = strings.ToLower(answer)
	}
	return strings.Join(strings.Fields(answer), " ")
}

func (q Question) accepts(answer string) bool {
	got := sha256.Sum256([]byte(Normalize(answer, q.CaseSensitive)))
	correct := 0
	for _, accepted := range q.AcceptedAnswers {
		want := sha256.Sum256([]byte(Normalize(accepted, q.CaseSensitive)))
		correct |= subtle.ConstantTimeCompare(got[:], want[:])
	}
	return correct == 1
}

// fingerprint identifies what a question accepts, so a redeploy that
// changes answers without bumping the revision is noticed.
func (q Question) fingerprint() string {
	answers := make([]string, len(q.AcceptedAnswers))
	for k, a := range q.AcceptedAnswers {
		answers[k] = Normalize(a, q.CaseSensitive)
	}
	sort.Strings(answers)
	h := sha256.New()
	fmt.Fprintf(h, "case-sensitive=%t\n", q.CaseSensitive)
	for _, a := range answers {
		fmt.Fprintf(h, "%d:%s\n", len(a), a)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// QuestionState is a question as the player sees it.
type QuestionState struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Prompt   string     `json:"prompt"`
	Attempts int        `json:"attempts"`
	Solved   bool       `json:"solved"`
	SolvedAt *time.Time `json:"solvedAt"`
	Answer   string     `json:"answer,omitempty"`
}

// State is the challenge as the player sees it. Flag is set only once
// every question is solved.
type State struct {
	Questions []QuestionState `json:"questions"`
	Solved    int             `json:"solvedQuestions"`
	Total     int             `json:"totalQuestions"`
	Completed bool            `json:"completed"`
	Flag      string          `json:"flag,omitempty"`
}

// Result reports a submitted answer.
type Result struct {
	Correct       bool `json:"correct"`
	AlreadySolved bool `json:"alreadySolved"`
	// Refused is set when the answer was not checked because a cooldown
	// was running.
	Refused bool `json:"-"`
	// RetryAfter is how long the next answer must wait.
	RetryAfter   time.Duration `json:"-"`
	RetryAfterMs int64         `json:"retryAfterMs,omitempty"`
	State        State         `json:"state"`
}

type record struct {
	Revision    int        `json:"revision"`
	Fingerprint string     `json:"fingerprint"`
	Attempts    int        `json:"attempts"`
	LastAttempt *time.Time `json:"lastAttemptAt,omitempty"`
	SolvedAt    *time.Time `json:"solvedAt,omitempty"`
	Answer      string     `json:"answer,omitempty"`
}

// fileVersion is the version of the progress file's format.
const fileVersion = 1

type file struct {
	Version   int                `json:"version"`
	Questions map[string]*record `json:"questions"`
}

// Store holds progress in memory and writes it to disk on each change.
type Store struct {
	mu        sync.Mutex
	path      string
	challenge Challenge
	data      file
}

// Open loads progress from path and reconciles it with challenge.
// Progress resets when a question's revision changes; when only its
// answers change, a solve stays only if its answer is still accepted.
func Open(path string, challenge Challenge) (*Store, error) {
	s := &Store{path: path, challenge: challenge, data: file{Version: fileVersion, Questions: map[string]*record{}}}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err == nil && len(bytes.TrimSpace(raw)) == 0:
		// An empty file holds no progress; saving is atomic, so this is
		// only ever a file created by hand or by a broken volume.
	case err != nil:
		return nil, fmt.Errorf("read progress: %w", err)
	default:
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("decode progress %s: %w (fix or delete the file; deleting it resets all answers)", path, err)
		}
		if s.data.Version > fileVersion {
			return nil, fmt.Errorf("progress %s was written by a newer version of Striem; run that version, or delete the file to reset all answers", path)
		}
		if s.data.Questions == nil {
			s.data.Questions = map[string]*record{}
		}
	}
	for _, q := range challenge.Questions {
		fp := q.fingerprint()
		r := s.data.Questions[q.ID]
		switch {
		case r == nil || r.Revision != q.Revision:
			s.data.Questions[q.ID] = &record{Revision: q.Revision, Fingerprint: fp}
		case r.Fingerprint != fp:
			r.Fingerprint = fp
			if r.SolvedAt != nil && !q.accepts(r.Answer) {
				r.SolvedAt, r.Answer = nil, ""
			}
		}
	}
	// Progress of removed questions is kept, so restoring one restores it.
	if err := s.save(); err != nil {
		return nil, err
	}
	return s, nil
}

// State returns the current state.
func (s *Store) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state()
}

func (s *Store) state() State {
	state := State{Questions: make([]QuestionState, 0, len(s.challenge.Questions)), Total: len(s.challenge.Questions)}
	for _, q := range s.challenge.Questions {
		r := s.data.Questions[q.ID]
		current := QuestionState{ID: q.ID, Title: q.Title, Prompt: q.Prompt, Attempts: r.Attempts}
		if r.SolvedAt != nil {
			at := *r.SolvedAt
			current.Solved, current.SolvedAt, current.Answer = true, &at, r.Answer
			state.Solved++
		}
		state.Questions = append(state.Questions, current)
	}
	state.Completed = state.Total > 0 && state.Solved == state.Total
	if state.Completed {
		state.Flag = s.challenge.Flag
	}
	return state
}

// Submit checks an answer.
func (s *Store) Submit(id, answer string, now time.Time) (Result, error) {
	if len(answer) > MaxAnswerLength {
		return Result{}, ErrAnswerTooLong
	}
	k := slices.IndexFunc(s.challenge.Questions, func(q Question) bool { return q.ID == id })
	if k < 0 {
		return Result{}, ErrQuestionNotFound
	}
	q := &s.challenge.Questions[k]
	answer = strings.TrimSpace(answer)
	correct := q.accepts(answer)
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.data.Questions[q.ID]
	var result Result
	switch {
	case r.SolvedAt != nil:
		result = Result{Correct: correct, AlreadySolved: true}
	default:
		if cooldown := s.challenge.cooldownAfter(r.Attempts); r.LastAttempt != nil && cooldown > 0 {
			if remaining := cooldown - now.Sub(*r.LastAttempt); remaining > 0 {
				result = Result{Refused: true, RetryAfter: remaining}
				break
			}
		}
		previous := *r
		at := now.UTC()
		r.Attempts++
		r.LastAttempt = &at
		if correct {
			r.SolvedAt, r.Answer = &at, answer
		}
		if err := s.save(); err != nil {
			*r = previous
			return Result{}, err
		}
		result.Correct = correct
		if !correct {
			result.RetryAfter = s.challenge.cooldownAfter(r.Attempts)
		}
	}
	if result.RetryAfter > 0 {
		result.RetryAfterMs = int64((result.RetryAfter + time.Millisecond - 1) / time.Millisecond)
	}
	result.State = s.state()
	return result, nil
}

// save writes the file atomically: a temporary file, fsync, rename.
func (s *Store) save() error {
	data, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".progress-*.json")
	if err != nil {
		return fmt.Errorf("write progress: %w", err)
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, s.path)
	}
	if err != nil {
		os.Remove(name)
		return fmt.Errorf("write progress: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}
