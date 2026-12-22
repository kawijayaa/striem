package api

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxClientQueries is how many queries one client may run at once. Further
// queries from the client wait, since teammates often share one address,
// but at most maxClientWaiting of them wait, each for at most maxClientWait.
//
// All clients share the query connections. When one frees, it goes to the
// waiting client running the fewest queries, and among those to the client
// served least recently, so a few busy clients, or one client posing as
// many, cannot keep everyone else waiting.
const (
	maxClientQueries = 2
	maxClientWaiting = 8
	maxClientWait    = 10 * time.Second
)

type clientState struct {
	running int
	// users counts running and waiting queries.
	users      int
	lastServed uint64
}

type queryWaiter struct {
	client  string
	granted chan struct{}
}

type clientLimiter struct {
	mu sync.Mutex
	// capacity is how many queries run at once across all clients; zero
	// leaves only the per-client limit.
	capacity int
	running  int
	served   uint64
	clients  map[string]*clientState
	waiting  []*queryWaiter
}

// setCapacity sets how many queries may run at once across all clients.
func (l *clientLimiter) setCapacity(capacity int) {
	l.mu.Lock()
	l.capacity = capacity
	l.dispatch()
	l.mu.Unlock()
}

// acquire waits for a query slot for client. It reports false when too
// many of the client's queries already wait, or no slot frees in time.
func (l *clientLimiter) acquire(ctx context.Context, client string) bool {
	l.mu.Lock()
	if l.clients == nil {
		l.clients = make(map[string]*clientState)
	}
	state := l.clients[client]
	if state == nil {
		state = &clientState{}
		l.clients[client] = state
	}
	if state.users >= maxClientQueries+maxClientWaiting {
		l.mu.Unlock()
		return false
	}
	state.users++
	waiter := &queryWaiter{client: client, granted: make(chan struct{})}
	l.waiting = append(l.waiting, waiter)
	l.dispatch()
	l.mu.Unlock()

	timer := time.NewTimer(maxClientWait)
	defer timer.Stop()
	select {
	case <-waiter.granted:
		return true
	case <-ctx.Done():
	case <-timer.C:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for index, queued := range l.waiting {
		if queued == waiter {
			l.waiting = append(l.waiting[:index], l.waiting[index+1:]...)
			l.leave(client, state)
			return false
		}
	}
	// The slot was granted as the wait ended; give it back.
	l.finish(client)
	return false
}

func (l *clientLimiter) release(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.finish(client)
}

// finish ends one of client's running queries. l.mu must be held.
func (l *clientLimiter) finish(client string) {
	state := l.clients[client]
	state.running--
	l.running--
	l.leave(client, state)
	l.dispatch()
}

// leave forgets an idle client. l.mu must be held.
func (l *clientLimiter) leave(client string, state *clientState) {
	if state.users--; state.users == 0 {
		delete(l.clients, client)
	}
}

// dispatch grants free slots to waiting queries, fairest first. l.mu must
// be held.
func (l *clientLimiter) dispatch() {
	for l.capacity <= 0 || l.running < l.capacity {
		best := -1
		for index, waiter := range l.waiting {
			state := l.clients[waiter.client]
			if state.running >= maxClientQueries {
				continue
			}
			if best < 0 {
				best = index
				continue
			}
			current := l.clients[l.waiting[best].client]
			if state.running < current.running || (state.running == current.running && state.lastServed < current.lastServed) {
				best = index
			}
		}
		if best < 0 {
			return
		}
		waiter := l.waiting[best]
		l.waiting = append(l.waiting[:best], l.waiting[best+1:]...)
		state := l.clients[waiter.client]
		state.running++
		l.running++
		l.served++
		state.lastServed = l.served
		close(waiter.granted)
	}
}

// SetClientIPHeader names a header, such as CF-Connecting-IP, that a trusted
// reverse proxy sets to the client address. Leave it empty unless every
// request passes through that proxy; clients can forge the header otherwise.
func (s *Server) SetClientIPHeader(name string) {
	s.mu.Lock()
	s.clientIPHeader = http.CanonicalHeaderKey(strings.TrimSpace(name))
	s.mu.Unlock()
}

// clientKey identifies the client that sent a request: the trusted proxy
// header when one is configured, and the connection's address otherwise.
// IPv6 addresses are grouped by /64, which one host can rotate within.
func (s *Server) clientKey(r *http.Request) string {
	s.mu.RLock()
	header := s.clientIPHeader
	s.mu.RUnlock()
	address := ""
	if header != "" {
		// A proxy appends to X-Forwarded-For, so the last entry is the one
		// the trusted proxy wrote.
		address = strings.TrimSpace(lastHeaderValue(r.Header, header))
	}
	if address == "" {
		address = r.RemoteAddr
		if host, _, err := net.SplitHostPort(address); err == nil {
			address = host
		}
	}
	parsed, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	parsed = parsed.Unmap()
	if parsed.Is6() {
		if prefix, err := parsed.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return parsed.String()
}

// limitClientQueries holds a query until its client has a free slot.
func (s *Server) limitClientQueries(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Read the body before taking a slot, so a client sending it slowly
		// holds only its own connection.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
		if err != nil {
			writeError(w, http.StatusBadRequest, "request must be UTF-8 JSON within "+strconv.FormatInt(maxRequestBytes>>10, 10)+" KiB", nil)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		client := s.clientKey(r)
		if !s.queryLimiter.acquire(r.Context(), client) {
			s.metrics.query("throttled", 0)
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "too many queries are running from this client; wait for one to finish", nil)
			return
		}
		defer s.queryLimiter.release(client)
		next(w, r)
	}
}

// logLimiter bounds how often clients can make the server log an error.
type logLimiter struct {
	mu     sync.Mutex
	window time.Time
	count  int
}

// maxErrorLogsPerMinute is how many query errors are logged each minute.
const maxErrorLogsPerMinute = 30

func (l *logLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.window) >= time.Minute {
		l.window, l.count = now, 0
	}
	l.count++
	return l.count <= maxErrorLogsPerMinute
}

// load returns how many queries run and wait.
func (l *clientLimiter) load() (running, waiting int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running, len(l.waiting)
}
