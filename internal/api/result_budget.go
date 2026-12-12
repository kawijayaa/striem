package api

import (
	"sync"
	"time"
)

// DefaultResultBudget is how many result bytes a client receives per
// window when STRIEM_RESULT_BUDGET_MB is unset.
const DefaultResultBudget = 50 << 20

// SetResultBudget sets how many result bytes each client receives per ten
// minutes; zero turns the budget off.
func (s *Server) SetResultBudget(bytes int64) {
	s.results.setCapacity(bytes)
}

func (s *Server) resultBudgetBytes() int64 {
	s.results.mu.Lock()
	defer s.results.mu.Unlock()
	return int64(s.results.capacity)
}

// resultBudgetWindow is how long a client's result budget takes to refill.
const resultBudgetWindow = 10 * time.Minute

// maxBudgetClients bounds the clients tracked at once; buckets that have
// refilled are dropped first, since forgetting them changes nothing.
const maxBudgetClients = 4096

// resultBudget limits how many result bytes each client receives, so the
// query API cannot copy a dataset out in bulk. Each client has a bucket of
// capacity bytes that refills at capacity per window. A query runs only
// while the bucket is above zero, and its result is charged in full, so the
// last query may overdraw it.
type resultBudget struct {
	mu       sync.Mutex
	capacity float64 // bytes; 0 disables the budget
	clients  map[string]*resultBucket
}

type resultBucket struct {
	bytes float64
	at    time.Time
	// reported is set once the bucket runs dry, so it is logged once.
	reported bool
}

func (b *resultBudget) setCapacity(bytes int64) {
	b.mu.Lock()
	b.capacity = float64(bytes)
	b.clients = nil
	b.mu.Unlock()
}

// bucket returns client's bucket refilled to now. Callers hold mu.
func (b *resultBudget) bucket(client string, now time.Time) *resultBucket {
	if b.clients == nil {
		b.clients = map[string]*resultBucket{}
	}
	c := b.clients[client]
	if c == nil {
		if len(b.clients) >= maxBudgetClients {
			b.prune(now)
		}
		// Still full of clients in debt: forget arbitrary ones, so memory
		// stays bounded. Address rotation on this scale already gets fresh
		// budgets, so this gives an attacker nothing new.
		for victim := range b.clients {
			if len(b.clients) < maxBudgetClients {
				break
			}
			delete(b.clients, victim)
		}
		c = &resultBucket{bytes: b.capacity, at: now}
		b.clients[client] = c
		return c
	}
	if elapsed := now.Sub(c.at); elapsed > 0 {
		c.bytes = min(b.capacity, c.bytes+b.capacity*elapsed.Seconds()/resultBudgetWindow.Seconds())
		c.at = now
	}
	if c.bytes > 0 {
		c.reported = false
	}
	return c
}

func (b *resultBudget) prune(now time.Time) {
	for client, c := range b.clients {
		if c.bytes+b.capacity*now.Sub(c.at).Seconds()/resultBudgetWindow.Seconds() >= b.capacity {
			delete(b.clients, client)
		}
	}
}

// wait returns how long client must wait before its next query, or zero.
func (b *resultBudget) wait(client string, now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.capacity <= 0 {
		return 0
	}
	c := b.bucket(client, now)
	if c.bytes > 0 {
		return 0
	}
	// Wait until the bucket holds a little more than nothing.
	missing := -c.bytes + 1
	return time.Duration(missing / b.capacity * float64(resultBudgetWindow))
}

// spend charges client for n result bytes. It reports true the first time
// the bucket runs dry, so the caller can log the client once.
func (b *resultBudget) spend(client string, n int, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.capacity <= 0 {
		return false
	}
	c := b.bucket(client, now)
	c.bytes -= float64(n)
	if c.bytes <= 0 && !c.reported {
		c.reported = true
		return true
	}
	return false
}
