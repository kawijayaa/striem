package database

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

var ErrQuestionNotFound = errors.New("question not found")

type ChallengeDefinition struct {
	Flag     string
	Cooldown time.Duration
	// MaxCooldown caps the escalating cooldown; at or below Cooldown, the
	// cooldown never escalates.
	MaxCooldown time.Duration
	Questions   []QuestionDefinition
}

// escalationFreeAttempts is how many wrong answers a question takes at the
// base cooldown. Each later one doubles the cooldown, up to MaxCooldown, so
// a small answer space cannot be guessed exhaustively during an event.
const escalationFreeAttempts = 10

// minimumEscalationCooldown is where escalation starts when the configured
// cooldown is shorter, so a zero cooldown still bounds guessing.
const minimumEscalationCooldown = time.Second

// cooldownAfter is the wait after a question's attempts wrong answers.
func (c ChallengeDefinition) cooldownAfter(attempts int) time.Duration {
	if attempts <= escalationFreeAttempts {
		return c.Cooldown
	}
	limit := max(c.MaxCooldown, c.Cooldown, minimumEscalationCooldown)
	cooldown := max(c.Cooldown, minimumEscalationCooldown)
	for attempt := escalationFreeAttempts; attempt < attempts && cooldown < limit; attempt++ {
		cooldown *= 2
	}
	return min(cooldown, limit)
}

type QuestionDefinition struct {
	ID              string
	Revision        int
	Title           string
	Prompt          string
	AcceptedAnswers []string
	CaseSensitive   bool
}

type QuestionState struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Prompt   string     `json:"prompt"`
	Attempts int        `json:"attempts"`
	Solved   bool       `json:"solved"`
	SolvedAt *time.Time `json:"solvedAt"`
	Answer   string     `json:"answer,omitempty"`
}

type ChallengeState struct {
	Questions []QuestionState `json:"questions"`
	Solved    int             `json:"solvedQuestions"`
	Total     int             `json:"totalQuestions"`
	Completed bool            `json:"completed"`
	Flag      string          `json:"flag,omitempty"`
}

type AnswerResult struct {
	Correct       bool `json:"correct"`
	AlreadySolved bool `json:"alreadySolved"`
	// RetryAfter is how long the next answer must wait. Without
	// cooldownStarted, this answer was refused because a cooldown was
	// already running.
	RetryAfter      time.Duration `json:"-"`
	cooldownStarted bool
	// RetryAfterMilliseconds reports RetryAfter to the client.
	RetryAfterMilliseconds int64          `json:"retryAfterMs,omitempty"`
	State                  ChallengeState `json:"state"`
}

// Refused reports an answer that was not checked because the question's
// cooldown was still running.
func (r AnswerResult) Refused() bool {
	return r.RetryAfter > 0 && !r.cooldownStarted
}

// ConfigureChallenge stores the deployment's questions. Progress resets
// when a question's revision changes. When only its accepted answers or
// case sensitivity change, a solve stays only if its recorded answer is
// still accepted, so editing answers cannot leave stale solves unlocking
// the flag.
func (s *Store) ConfigureChallenge(ctx context.Context, challenge ChallengeDefinition) error {
	err := s.immediateTransaction(ctx, func(conn *sql.Conn) error {
		retained := make(map[string]struct{}, len(challenge.Questions))
		for _, question := range challenge.Questions {
			retained[question.ID] = struct{}{}
			fingerprint := question.answerFingerprint()
			var revision int
			var solvedAt, answer, storedFingerprint sql.NullString
			err := conn.QueryRowContext(ctx, `
SELECT revision, solved_at, answer, answers_fingerprint
FROM investigation_progress WHERE question_id = ?`, question.ID).Scan(&revision, &solvedAt, &answer, &storedFingerprint)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				if _, err := conn.ExecContext(ctx, `
INSERT INTO investigation_progress(question_id, revision, answers_fingerprint) VALUES (?, ?, ?)`, question.ID, question.Revision, fingerprint); err != nil {
					return fmt.Errorf("configure question %q: %w", question.ID, err)
				}
				continue
			case err != nil:
				return fmt.Errorf("get question %q progress: %w", question.ID, err)
			}
			if revision != question.Revision {
				if _, err := conn.ExecContext(ctx, `
UPDATE investigation_progress
SET revision = ?, attempts = 0, last_attempt_at = NULL, solved_at = NULL, answer = NULL, answers_fingerprint = ?
WHERE question_id = ?`, question.Revision, fingerprint, question.ID); err != nil {
					return fmt.Errorf("reset question %q: %w", question.ID, err)
				}
				continue
			}
			// Progress from before fingerprints were stored is kept as is.
			changed := storedFingerprint.Valid && storedFingerprint.String != "" && storedFingerprint.String != fingerprint
			stale := changed && solvedAt.Valid && (!answer.Valid || !question.accepts(answer.String))
			if stale {
				if _, err := conn.ExecContext(ctx, `
UPDATE investigation_progress SET solved_at = NULL, answer = NULL, answers_fingerprint = ?
WHERE question_id = ?`, fingerprint, question.ID); err != nil {
					return fmt.Errorf("reopen question %q: %w", question.ID, err)
				}
				continue
			}
			if _, err := conn.ExecContext(ctx, `
UPDATE investigation_progress SET answers_fingerprint = ? WHERE question_id = ?`, fingerprint, question.ID); err != nil {
				return fmt.Errorf("configure question %q: %w", question.ID, err)
			}
		}
		rows, err := conn.QueryContext(ctx, "SELECT question_id FROM investigation_progress")
		if err != nil {
			return fmt.Errorf("list configured questions: %w", err)
		}
		var removed []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return fmt.Errorf("scan configured question: %w", err)
			}
			if _, keep := retained[id]; !keep {
				removed = append(removed, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("list configured questions: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close configured questions: %w", err)
		}
		for _, id := range removed {
			if _, err := conn.ExecContext(ctx, "DELETE FROM investigation_progress WHERE question_id = ?", id); err != nil {
				return fmt.Errorf("remove question %q: %w", id, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	s.challengeMu.Lock()
	s.challenge = challenge
	s.challengeMu.Unlock()
	return nil
}

// immediateTransaction runs fn in a transaction that takes SQLite's write
// lock when it begins. A deferred transaction that reads before writing
// fails with SQLITE_BUSY when another writer commits in between, and
// busy_timeout cannot retry that; an immediate one waits for the lock.
func (s *Store) immediateTransaction(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("get database connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(conn); err != nil {
		rollback(conn)
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		rollback(conn)
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// rollback ends a failed transaction even when the request was cancelled;
// a connection that cannot roll back is discarded rather than reused.
func rollback(conn *sql.Conn) {
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}

func (s *Store) ChallengeState(ctx context.Context) (ChallengeState, error) {
	s.challengeMu.RLock()
	challenge := s.challenge
	s.challengeMu.RUnlock()

	state := ChallengeState{Questions: make([]QuestionState, 0, len(challenge.Questions)), Total: len(challenge.Questions)}
	for _, question := range challenge.Questions {
		current := QuestionState{ID: question.ID, Title: question.Title, Prompt: question.Prompt}
		var solvedAt, answer sql.NullString
		err := s.db.QueryRowContext(ctx, `
SELECT attempts, solved_at, answer
FROM investigation_progress
WHERE question_id = ? AND revision = ?`, question.ID, question.Revision).Scan(&current.Attempts, &solvedAt, &answer)
		if errors.Is(err, sql.ErrNoRows) {
			return ChallengeState{}, fmt.Errorf("question %q progress is unavailable", question.ID)
		}
		if err != nil {
			return ChallengeState{}, fmt.Errorf("get question %q progress: %w", question.ID, err)
		}
		if solvedAt.Valid {
			parsed, err := time.Parse(time.RFC3339Nano, solvedAt.String)
			if err != nil {
				return ChallengeState{}, fmt.Errorf("parse question %q solved time: %w", question.ID, err)
			}
			current.Solved = true
			current.SolvedAt = &parsed
			current.Answer = answer.String
			state.Solved++
		}
		state.Questions = append(state.Questions, current)
	}
	state.Completed = state.Total > 0 && state.Solved == state.Total
	if state.Completed {
		state.Flag = challenge.Flag
	}
	return state, nil
}

func (s *Store) SubmitAnswer(ctx context.Context, questionID, answer string, now time.Time) (AnswerResult, error) {
	s.challengeMu.RLock()
	challenge := s.challenge
	s.challengeMu.RUnlock()
	var question *QuestionDefinition
	for index := range challenge.Questions {
		if challenge.Questions[index].ID == questionID {
			question = &challenge.Questions[index]
			break
		}
	}
	if question == nil {
		return AnswerResult{}, ErrQuestionNotFound
	}

	answer = strings.TrimSpace(answer)
	correct := question.accepts(answer)
	var result AnswerResult
	err := s.immediateTransaction(ctx, func(conn *sql.Conn) error {
		var attempts int
		var lastAttempt, solvedAt, storedAnswer sql.NullString
		if err := conn.QueryRowContext(ctx, `
SELECT attempts, last_attempt_at, solved_at, answer
FROM investigation_progress
WHERE question_id = ? AND revision = ?`, question.ID, question.Revision).Scan(&attempts, &lastAttempt, &solvedAt, &storedAnswer); err != nil {
			return fmt.Errorf("get question progress: %w", err)
		}
		if solvedAt.Valid {
			// The question is solved either way; report whether this answer
			// matched rather than calling every answer correct.
			result = AnswerResult{Correct: correct, AlreadySolved: true}
			if !storedAnswer.Valid && correct {
				if _, err := conn.ExecContext(ctx, `
UPDATE investigation_progress SET answer = ?
WHERE question_id = ? AND revision = ?`, answer, question.ID, question.Revision); err != nil {
					return fmt.Errorf("store solved question answer: %w", err)
				}
			}
			return nil
		}
		if cooldown := challenge.cooldownAfter(attempts); lastAttempt.Valid && cooldown > 0 {
			last, err := time.Parse(time.RFC3339Nano, lastAttempt.String)
			if err != nil {
				return fmt.Errorf("parse last attempt time: %w", err)
			}
			if remaining := cooldown - now.Sub(last); remaining > 0 {
				result = AnswerResult{RetryAfter: remaining}
				return nil
			}
		}
		formattedNow := now.UTC().Format(time.RFC3339Nano)
		var solved, acceptedAnswer any
		if correct {
			solved = formattedNow
			acceptedAnswer = answer
		}
		if _, err := conn.ExecContext(ctx, `
UPDATE investigation_progress
SET attempts = attempts + 1,
    last_attempt_at = ?,
    solved_at = COALESCE(?, solved_at),
    answer = COALESCE(?, answer)
WHERE question_id = ? AND revision = ?`, formattedNow, solved, acceptedAnswer, question.ID, question.Revision); err != nil {
			return fmt.Errorf("update question progress: %w", err)
		}
		result = AnswerResult{Correct: correct}
		if !correct {
			// Tell the player how long the next answer must wait.
			result.RetryAfter = challenge.cooldownAfter(attempts + 1)
			result.cooldownStarted = true
		}
		return nil
	})
	if err != nil {
		return AnswerResult{}, err
	}
	if result.RetryAfter > 0 {
		result.RetryAfterMilliseconds = int64((result.RetryAfter + time.Millisecond - 1) / time.Millisecond)
	}
	if result.Refused() {
		return result, nil
	}
	state, err := s.ChallengeState(ctx)
	result.State = state
	return result, err
}

// accepts compares answer with every accepted answer in constant time over
// hashes of their normalized forms.
func (q QuestionDefinition) accepts(answer string) bool {
	normalizedHash := sha256.Sum256([]byte(NormalizeAnswer(answer, q.CaseSensitive)))
	correct := false
	for _, accepted := range q.AcceptedAnswers {
		candidateHash := sha256.Sum256([]byte(NormalizeAnswer(accepted, q.CaseSensitive)))
		if subtle.ConstantTimeCompare(candidateHash[:], normalizedHash[:]) == 1 {
			correct = true
		}
	}
	return correct
}

// answerFingerprint identifies what the question accepts, so a redeploy can
// tell when organizers changed its answers without bumping its revision.
func (q QuestionDefinition) answerFingerprint() string {
	answers := make([]string, len(q.AcceptedAnswers))
	for index, accepted := range q.AcceptedAnswers {
		answers[index] = NormalizeAnswer(accepted, q.CaseSensitive)
	}
	sort.Strings(answers)
	hash := sha256.New()
	fmt.Fprintf(hash, "case-sensitive=%t\n", q.CaseSensitive)
	for _, answer := range answers {
		fmt.Fprintf(hash, "%d:%s\n", len(answer), answer)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// NormalizeAnswer makes equivalent spellings compare equal: Unicode
// compatibility forms (full-width digits, decomposed accents), case when the
// question ignores it, and runs of whitespace.
func NormalizeAnswer(value string, caseSensitive bool) string {
	value = norm.NFKC.String(value)
	if !caseSensitive {
		value = strings.ToLower(value)
	}
	return strings.Join(strings.Fields(value), " ")
}
