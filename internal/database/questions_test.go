package database

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestChallengeProgressAndCompletion(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	challenge := ChallengeDefinition{
		Flag: "flag{complete}", Cooldown: 2 * time.Second,
		Questions: []QuestionDefinition{
			{ID: "source-ip", Revision: 1, Title: "Source", Prompt: "Which IP?", AcceptedAnswers: []string{"192.0.2.1"}},
			{ID: "account", Revision: 1, Title: "Account", Prompt: "Which account?", AcceptedAnswers: []string{"Admin", "administrator"}},
		},
	}
	if err := store.ConfigureChallenge(t.Context(), challenge); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 22, 1, 2, 3, 0, time.UTC)
	incorrect, err := store.SubmitAnswer(t.Context(), "source-ip", "wrong", now)
	if err != nil || incorrect.Correct || incorrect.State.Questions[0].Attempts != 1 {
		t.Fatalf("incorrect submission = %#v, %v", incorrect, err)
	}
	cooldown, err := store.SubmitAnswer(t.Context(), "source-ip", "192.0.2.1", now.Add(time.Second))
	if err != nil || cooldown.RetryAfter != time.Second {
		t.Fatalf("cooldown submission = %#v, %v", cooldown, err)
	}
	first, err := store.SubmitAnswer(t.Context(), "source-ip", " 192.0.2.1 ", now.Add(2*time.Second))
	if err != nil || !first.Correct || first.State.Completed || first.State.Flag != "" || first.State.Questions[0].Answer != "192.0.2.1" {
		t.Fatalf("first solve = %#v, %v", first, err)
	}
	final, err := store.SubmitAnswer(t.Context(), "account", "ADMIN", now.Add(4*time.Second))
	if err != nil || !final.Correct || !final.State.Completed || final.State.Flag != "flag{complete}" {
		t.Fatalf("final solve = %#v, %v", final, err)
	}
	repeated, err := store.SubmitAnswer(t.Context(), "account", "anything", now.Add(5*time.Second))
	// A solved question stays solved, but a non-matching answer is not
	// reported as correct.
	if err != nil || repeated.Correct || !repeated.AlreadySolved || repeated.State.Flag != "flag{complete}" {
		t.Fatalf("repeated solve = %#v, %v", repeated, err)
	}
	if _, err := store.SubmitAnswer(t.Context(), "missing", "answer", now); !errors.Is(err, ErrQuestionNotFound) {
		t.Fatalf("unknown question error = %v", err)
	}
}

func TestChallengeRevisionResetsProgress(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	question := QuestionDefinition{ID: "answer", Revision: 1, Title: "Answer", Prompt: "Answer?", AcceptedAnswers: []string{"yes"}}
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "flag", Questions: []QuestionDefinition{question}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SubmitAnswer(t.Context(), "answer", "yes", time.Now()); err != nil {
		t.Fatal(err)
	}
	question.Revision = 2
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "flag", Questions: []QuestionDefinition{question}}); err != nil {
		t.Fatal(err)
	}
	state, err := store.ChallengeState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if state.Solved != 0 || state.Questions[0].Attempts != 0 || state.Questions[0].Answer != "" {
		t.Fatalf("revision did not reset progress: %#v", state)
	}
}

func TestSolvedQuestionCanRecoverLegacyAnswer(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	question := QuestionDefinition{ID: "answer", Revision: 1, Title: "Answer", Prompt: "Answer?", AcceptedAnswers: []string{"yes"}}
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Questions: []QuestionDefinition{question}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SubmitAnswer(t.Context(), "answer", "yes", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec("UPDATE investigation_progress SET answer = NULL WHERE question_id = 'answer'"); err != nil {
		t.Fatal(err)
	}
	incorrect, err := store.SubmitAnswer(t.Context(), "answer", "no", time.Now())
	if err != nil || incorrect.Correct || incorrect.State.Questions[0].Answer != "" {
		t.Fatalf("legacy incorrect answer = %#v, %v", incorrect, err)
	}
	correct, err := store.SubmitAnswer(t.Context(), "answer", " yes ", time.Now())
	if err != nil || !correct.Correct || correct.State.Questions[0].Answer != "yes" {
		t.Fatalf("legacy recovered answer = %#v, %v", correct, err)
	}
}

// Once a question is solved, wrong answers are still reported as wrong, and
// concurrent wrong guesses cannot bypass the cooldown.
func TestSolvedQuestionsAndConcurrentGuesses(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "f", Cooldown: time.Minute,
		Questions: []QuestionDefinition{{ID: "q", Revision: 1, Title: "T", Prompt: "P", AcceptedAnswers: []string{"right"}}}}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 22, 1, 2, 3, 0, time.UTC)
	var wg sync.WaitGroup
	errs := make(chan error, 30)
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Every guess must get an answer: concurrent writers once failed
			// with "database is locked" and lost teammates' answers.
			if _, err := store.SubmitAnswer(t.Context(), "q", fmt.Sprint("guess", i), now); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent guess failed: %v", err)
	}
	state, err := store.ChallengeState(t.Context())
	if err != nil || state.Questions[0].Attempts != 1 {
		t.Fatalf("concurrent guesses recorded %d attempts, want 1 (%v)", state.Questions[0].Attempts, err)
	}
	solved, err := store.SubmitAnswer(t.Context(), "q", "right", now.Add(time.Minute))
	if err != nil || !solved.Correct {
		t.Fatalf("solve = %#v, %v", solved, err)
	}
	wrong, err := store.SubmitAnswer(t.Context(), "q", "nope", now.Add(2*time.Minute))
	if err != nil || wrong.Correct || !wrong.AlreadySolved || !wrong.State.Questions[0].Solved {
		t.Fatalf("wrong answer after solve = %#v, %v", wrong, err)
	}
}

// Wrong answers beyond the tenth double the cooldown up to its cap, so a
// small answer space cannot be guessed exhaustively.
func TestCooldownEscalatesAfterRepeatedWrongAnswers(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	challenge := ChallengeDefinition{
		Flag: "flag{x}", Cooldown: time.Second, MaxCooldown: 5 * time.Second,
		Questions: []QuestionDefinition{{ID: "q", Revision: 1, Title: "Q", Prompt: "P", AcceptedAnswers: []string{"right"}}},
	}
	if err := store.ConfigureChallenge(t.Context(), challenge); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	want := []time.Duration{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 4, 5, 5}
	for attempt, wait := range want {
		wait *= time.Second
		result, err := store.SubmitAnswer(t.Context(), "q", fmt.Sprintf("wrong-%d", attempt), now)
		if err != nil || result.Correct || result.Refused() || result.RetryAfter != wait {
			t.Fatalf("attempt %d = %#v, %v", attempt+1, result, err)
		}
		early, err := store.SubmitAnswer(t.Context(), "q", "right", now.Add(wait-time.Millisecond))
		if err != nil || early.RetryAfter != time.Millisecond {
			t.Fatalf("after %d wrong answers, retry = %v, %v; want a %v cooldown", attempt+1, early.RetryAfter, err, wait)
		}
		now = now.Add(wait)
	}
	solved, err := store.SubmitAnswer(t.Context(), "q", "right", now)
	if err != nil || !solved.Correct {
		t.Fatalf("solve after escalation = %#v, %v", solved, err)
	}
}

func TestCooldownAfter(t *testing.T) {
	for _, test := range []struct {
		challenge ChallengeDefinition
		attempts  int
		want      time.Duration
	}{
		{ChallengeDefinition{Cooldown: 0, MaxCooldown: time.Minute}, 10, 0},
		// A zero cooldown still escalates, from one second.
		{ChallengeDefinition{Cooldown: 0, MaxCooldown: time.Minute}, 11, 2 * time.Second},
		{ChallengeDefinition{Cooldown: 0, MaxCooldown: time.Minute}, 50, time.Minute},
		{ChallengeDefinition{Cooldown: 0}, 50, time.Second},
		{ChallengeDefinition{Cooldown: 3 * time.Second}, 50, 3 * time.Second},
		{ChallengeDefinition{Cooldown: 3 * time.Second, MaxCooldown: 2 * time.Minute}, 10, 3 * time.Second},
		{ChallengeDefinition{Cooldown: 3 * time.Second, MaxCooldown: 2 * time.Minute}, 11, 6 * time.Second},
		{ChallengeDefinition{Cooldown: 3 * time.Second, MaxCooldown: 2 * time.Minute}, 1 << 30, 2 * time.Minute},
	} {
		if got := test.challenge.cooldownAfter(test.attempts); got != test.want {
			t.Errorf("cooldownAfter(%d) with %v..%v = %v, want %v", test.attempts, test.challenge.Cooldown, test.challenge.MaxCooldown, got, test.want)
		}
	}
}

// Concurrent answers to different questions all succeed and all count.
func TestConcurrentAnswersToDifferentQuestions(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var questions []QuestionDefinition
	for i := range 8 {
		questions = append(questions, QuestionDefinition{ID: fmt.Sprint("q", i), Revision: 1, Title: "T", Prompt: "P", AcceptedAnswers: []string{"right"}})
	}
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "f", Questions: questions}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for round := range 20 {
		var wg sync.WaitGroup
		errs := make(chan error, len(questions))
		for _, question := range questions {
			wg.Add(1)
			go func() {
				defer wg.Done()
				answer := "wrong"
				if round == 19 {
					answer = "right"
				}
				if _, err := store.SubmitAnswer(t.Context(), question.ID, answer, now.Add(time.Duration(round)*time.Hour)); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	state, err := store.ChallengeState(t.Context())
	if err != nil || !state.Completed || state.Flag != "f" {
		t.Fatalf("state = %#v, %v", state, err)
	}
}

func TestAnswerNormalization(t *testing.T) {
	for _, test := range []struct {
		answer, accepted string
		caseSensitive    bool
		want             bool
	}{
		{"  198.51.100.77 ", "198.51.100.77", false, true},
		{"\uff11\uff19\uff18.51.100.77", "198.51.100.77", false, true}, // full-width digits
		{"Cafe\u0301", "Caf\u00e9", true, true},                        // decomposed accent
		{"cmd.exe  /c   whoami", "cmd.exe /c whoami", true, true},
		{"EVIL.EXE", "evil.exe", false, true},
		{"EVIL.EXE", "evil.exe", true, false},
		{"evil.exe2", "evil.exe", false, false},
	} {
		question := QuestionDefinition{AcceptedAnswers: []string{test.accepted}, CaseSensitive: test.caseSensitive}
		if got := question.accepts(test.answer); got != test.want {
			t.Errorf("accepts(%q) with %q = %v, want %v", test.answer, test.accepted, got, test.want)
		}
	}
}

// Changing a question's answers without bumping its revision reopens solves
// whose recorded answer is no longer accepted, and keeps the others.
func TestChangedAnswersReopenStaleSolves(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	challenge := func(first, second []string) ChallengeDefinition {
		return ChallengeDefinition{Flag: "f", Questions: []QuestionDefinition{
			{ID: "a", Revision: 1, Title: "A", Prompt: "P", AcceptedAnswers: first},
			{ID: "b", Revision: 1, Title: "B", Prompt: "P", AcceptedAnswers: second},
		}}
	}
	if err := store.ConfigureChallenge(t.Context(), challenge([]string{"old"}, []string{"keep"})); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for id, answer := range map[string]string{"a": "old", "b": "keep"} {
		if result, err := store.SubmitAnswer(t.Context(), id, answer, now); err != nil || !result.Correct {
			t.Fatalf("solve %s = %#v, %v", id, result, err)
		}
	}
	// Organizers fix question a and add a variant to question b.
	if err := store.ConfigureChallenge(t.Context(), challenge([]string{"new"}, []string{"keep", "also"})); err != nil {
		t.Fatal(err)
	}
	state, err := store.ChallengeState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if state.Questions[0].Solved || !state.Questions[1].Solved || state.Completed || state.Flag != "" {
		t.Fatalf("state after answer change = %#v", state)
	}
	if state.Questions[0].Attempts != 1 {
		t.Fatalf("reopening kept attempts %d, want 1", state.Questions[0].Attempts)
	}
	// Redeploying the same answers changes nothing.
	if err := store.ConfigureChallenge(t.Context(), challenge([]string{"new"}, []string{"keep", "also"})); err != nil {
		t.Fatal(err)
	}
	if state, err := store.ChallengeState(t.Context()); err != nil || !state.Questions[1].Solved {
		t.Fatalf("state after identical redeploy = %#v, %v", state, err)
	}
}

// Taking a question out of the manifest and putting it back keeps its
// solve; removed questions never count toward completion.
func TestRemovedQuestionsKeepTheirProgress(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	a := QuestionDefinition{ID: "a", Revision: 1, Title: "A", Prompt: "P", AcceptedAnswers: []string{"x"}}
	b := QuestionDefinition{ID: "b", Revision: 1, Title: "B", Prompt: "P", AcceptedAnswers: []string{"y"}}
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "f", Questions: []QuestionDefinition{a, b}}); err != nil {
		t.Fatal(err)
	}
	if result, err := store.SubmitAnswer(t.Context(), "a", "x", time.Now()); err != nil || !result.Correct {
		t.Fatalf("solve = %#v, %v", result, err)
	}
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "f", Questions: []QuestionDefinition{b}}); err != nil {
		t.Fatal(err)
	}
	if state, err := store.ChallengeState(t.Context()); err != nil || state.Total != 1 || state.Solved != 0 {
		t.Fatalf("state without a = %#v, %v", state, err)
	}
	if err := store.ConfigureChallenge(t.Context(), ChallengeDefinition{Flag: "f", Questions: []QuestionDefinition{a, b}}); err != nil {
		t.Fatal(err)
	}
	if state, err := store.ChallengeState(t.Context()); err != nil || !state.Questions[0].Solved {
		t.Fatalf("state with a restored = %#v, %v", state, err)
	}
}
