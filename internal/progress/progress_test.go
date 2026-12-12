package progress

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func challenge() Challenge {
	return Challenge{
		Flag: "flag{x}", Cooldown: 3 * time.Second, MaxCooldown: 2 * time.Minute,
		Questions: []Question{
			{ID: "q1", Revision: 1, Title: "One", Prompt: "p", AcceptedAnswers: []string{"UserLoggedIn"}},
			{ID: "q2", Revision: 1, Title: "Two", Prompt: "p", AcceptedAnswers: []string{"Secret"}, CaseSensitive: true},
		},
	}
}

func TestSubmitAndFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	s, err := Open(path, challenge())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r, err := s.Submit("q1", "  userloggedin ", now)
	if err != nil || !r.Correct || r.State.Solved != 1 || r.State.Flag != "" {
		t.Fatalf("q1: %+v %v", r, err)
	}
	r, _ = s.Submit("q2", "secret", now)
	if r.Correct || r.RetryAfterMs != 3000 {
		t.Fatalf("case-sensitive answer: %+v", r)
	}
	r, _ = s.Submit("q2", "Secret", now.Add(time.Second))
	if !r.Refused || r.RetryAfter != 2*time.Second {
		t.Fatalf("cooldown: %+v", r)
	}
	r, _ = s.Submit("q2", "Ｓｅｃｒｅｔ", now.Add(3*time.Second))
	if !r.Correct || !r.State.Completed || r.State.Flag != "flag{x}" {
		t.Fatalf("NFKC answer and flag: %+v", r)
	}
	r, _ = s.Submit("q1", "wrong", now.Add(4*time.Second))
	if !r.AlreadySolved || r.Correct {
		t.Fatalf("already solved: %+v", r)
	}
	if _, err := s.Submit("nope", "x", now); err != ErrQuestionNotFound {
		t.Fatalf("unknown question: %v", err)
	}
	// Progress survives a restart.
	s2, err := Open(path, challenge())
	if err != nil || !s2.State().Completed {
		t.Fatalf("reopen: %v %+v", err, s2.State())
	}
}

func TestEscalatingCooldown(t *testing.T) {
	c := challenge()
	for attempts, want := range map[int]time.Duration{1: 3 * time.Second, 10: 3 * time.Second, 11: 6 * time.Second, 12: 12 * time.Second, 30: 2 * time.Minute} {
		if got := c.cooldownAfter(attempts); got != want {
			t.Errorf("%d attempts: %v, want %v", attempts, got, want)
		}
	}
	c.Cooldown = 0
	if got := c.cooldownAfter(11); got != 2*time.Second {
		t.Errorf("zero cooldown still escalates: %v", got)
	}
}

func TestReconfigure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	s, _ := Open(path, challenge())
	now := time.Now()
	s.Submit("q1", "UserLoggedIn", now)
	s.Submit("q2", "Secret", now)

	// Changing answers keeps solves whose answer is still accepted.
	c := challenge()
	c.Questions[0].AcceptedAnswers = []string{"UserLoggedIn", "Other"}
	c.Questions[1].AcceptedAnswers = []string{"Different"}
	s, err := Open(path, c)
	if err != nil {
		t.Fatal(err)
	}
	state := s.State()
	if !state.Questions[0].Solved || state.Questions[1].Solved || state.Flag != "" {
		t.Fatalf("answers changed: %+v", state)
	}
	// A new revision resets the question.
	c.Questions[0].Revision = 2
	s, _ = Open(path, c)
	if s.State().Questions[0].Solved {
		t.Fatal("revision change must reset progress")
	}
}

func TestCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	os.WriteFile(path, []byte("{"), 0o600)
	if _, err := Open(path, challenge()); err == nil {
		t.Fatal("a corrupt progress file must not be silently reset")
	}
}

func TestTooLong(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "p.json"), challenge())
	if _, err := s.Submit("q1", string(make([]byte, MaxAnswerLength+1)), time.Now()); err != ErrAnswerTooLong {
		t.Fatal(err)
	}
}

func TestOpenEmptyProgressFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, Challenge{Questions: []Question{{ID: "q", AcceptedAnswers: []string{"a"}}}}); err != nil {
		t.Fatalf("an empty file holds no progress: %v", err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, Challenge{}); err == nil || !strings.Contains(err.Error(), "delete the file") {
		t.Fatalf("a corrupt file explains itself: %v", err)
	}
}
