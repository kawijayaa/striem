package api

import (
	"context"
	"testing"
	"time"
)

func TestClientLimiterQueuesEachClient(t *testing.T) {
	var limiter clientLimiter
	ctx := t.Context()
	for range maxClientQueries {
		if !limiter.acquire(ctx, "a") {
			t.Fatal("slot refused below the limit")
		}
	}
	if !limiter.acquire(ctx, "b") {
		t.Fatal("another client was refused")
	}
	// A further query waits for one of its own client's slots.
	acquired := make(chan bool)
	go func() { acquired <- limiter.acquire(ctx, "a") }()
	select {
	case <-acquired:
		t.Fatal("slot granted above the limit")
	case <-time.After(50 * time.Millisecond):
	}
	limiter.release("a")
	if !<-acquired {
		t.Fatal("waiting query did not get the released slot")
	}
	// A query whose request ends stops waiting.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if limiter.acquire(canceled, "a") {
		t.Fatal("canceled query got a slot")
	}
	for range maxClientQueries {
		limiter.release("a")
	}
	limiter.release("b")
	if len(limiter.clients) != 0 || limiter.running != 0 {
		t.Errorf("idle clients remain tracked: %v, %d running", limiter.clients, limiter.running)
	}
}

// When the shared connections are busy, a freed one goes to the client
// running the fewest queries, then to the client served least recently, so
// busy clients or many identities cannot starve another client.
func TestClientLimiterSharesConnectionsFairly(t *testing.T) {
	var limiter clientLimiter
	limiter.setCapacity(2)
	ctx := t.Context()
	if !limiter.acquire(ctx, "a") || !limiter.acquire(ctx, "a") {
		t.Fatal("first client was refused")
	}
	result := make(map[string]chan bool)
	for _, client := range []string{"a", "b", "c"} {
		result[client] = make(chan bool, 1)
		go func() { result[client] <- limiter.acquire(ctx, client) }()
		waitForWaiters(t, &limiter, len(result))
	}
	// "a" queued first but already runs two queries; "b" queued before "c".
	limiter.release("a")
	if !<-result["b"] {
		t.Fatal("b did not get the freed connection")
	}
	limiter.release("a")
	if !<-result["c"] {
		t.Fatal("c did not get the freed connection")
	}
	limiter.release("b")
	if !<-result["a"] {
		t.Fatal("a did not get a connection once others were served")
	}
	limiter.release("c")
	limiter.release("a")
	if len(limiter.clients) != 0 || limiter.running != 0 || len(limiter.waiting) != 0 {
		t.Errorf("state after release: %v, %d running, %d waiting", limiter.clients, limiter.running, len(limiter.waiting))
	}
}

func waitForWaiters(t *testing.T, limiter *clientLimiter, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		limiter.mu.Lock()
		waiting := len(limiter.waiting)
		limiter.mu.Unlock()
		if waiting == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d waiting, want %d", waiting, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// Beyond maxClientWaiting waiting queries, a client's queries are refused
// at once rather than piling up.
func TestClientLimiterRefusesExcessWaiters(t *testing.T) {
	var limiter clientLimiter
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for range maxClientQueries {
		limiter.acquire(ctx, "a")
	}
	waiting := make(chan bool, maxClientWaiting)
	for range maxClientWaiting {
		go func() { waiting <- limiter.acquire(ctx, "a") }()
	}
	deadline := time.Now().Add(time.Second)
	for {
		limiter.mu.Lock()
		users := limiter.clients["a"].users
		limiter.mu.Unlock()
		if users == maxClientQueries+maxClientWaiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("users = %d, want %d", users, maxClientQueries+maxClientWaiting)
		}
		time.Sleep(time.Millisecond)
	}
	started := time.Now()
	if limiter.acquire(t.Context(), "a") || time.Since(started) > 100*time.Millisecond {
		t.Fatal("an excess waiter was not refused at once")
	}
	cancel()
	for range maxClientWaiting {
		if <-waiting {
			t.Error("a canceled waiter got a slot")
		}
	}
}

// Pivot key discovery runs queries during compilation. They share the
// request's deadline, so chaining many discoveries cannot run for minutes.
func TestLogLimiterBoundsErrorsPerMinute(t *testing.T) {
	var limiter logLimiter
	now := time.Unix(1000, 0)
	allowed := 0
	for range 3 * maxErrorLogsPerMinute {
		if limiter.allow(now) {
			allowed++
		}
	}
	if allowed != maxErrorLogsPerMinute {
		t.Errorf("allowed %d logs in a minute, want %d", allowed, maxErrorLogsPerMinute)
	}
	if !limiter.allow(now.Add(time.Minute)) {
		t.Error("the next minute was not allowed to log")
	}
}

// Failures a query causes itself are not server errors, so repeating them
// leaves nothing in the error log.
