package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/query"
)

func TestResultBudgetRefills(t *testing.T) {
	var b resultBudget
	b.setCapacity(1000)
	now := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	if b.wait("a", now) != 0 {
		t.Fatal("a new client starts with a full budget")
	}
	// The last query may overdraw; the first overdraft is reported once.
	if b.spend("a", 600, now) || !b.spend("a", 900, now) || b.spend("a", 10, now) {
		t.Fatal("exhaustion is reported once")
	}
	wait := b.wait("a", now)
	// 510 bytes short at 1000 bytes per window: about half the window.
	if wait < resultBudgetWindow/2 || wait > resultBudgetWindow*52/100 {
		t.Fatalf("wait %v", wait)
	}
	if b.wait("b", now) != 0 {
		t.Fatal("clients have separate budgets")
	}
	if b.wait("a", now.Add(wait)) != 0 {
		t.Fatal("the budget refills over the window")
	}
	// Refilled past zero, a later overdraft is reported again.
	if !b.spend("a", 5000, now.Add(wait)) {
		t.Fatal("a new exhaustion is reported")
	}
	if b.wait("a", now.Add(10*resultBudgetWindow)) != 0 {
		t.Fatal("the budget refills fully")
	}

	var off resultBudget
	if off.spend("a", 1<<40, now) || off.wait("a", now) != 0 {
		t.Fatal("a zero budget is off")
	}
}

func TestResultBudgetForgetsRefilledClients(t *testing.T) {
	var b resultBudget
	b.setCapacity(1000)
	now := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	b.spend("busy", 2000, now)
	for i := range maxBudgetClients {
		b.wait(strings.Repeat("x", i+1), now)
	}
	b.wait("new", now)
	if len(b.clients) > maxBudgetClients || b.clients["busy"] == nil {
		t.Fatalf("pruning kept %d clients; busy kept: %v", len(b.clients), b.clients["busy"] != nil)
	}
}

func TestResultBudgetLimitsQueries(t *testing.T) {
	s := newServer(t, true)
	s.SetResultBudget(1000)
	h := s.Handler()
	query := func(address string) (int, string, string) {
		r := httptest.NewRequest("POST", "/api/query", strings.NewReader(`{"query":"range x from 1 to 300 step 1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Striem-Request", "1")
		r.RemoteAddr = address + ":1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Header().Get("Retry-After"), w.Body.String()
	}
	if code, _, body := query("192.0.2.1"); code != 200 {
		t.Fatalf("first query: %d %s", code, body)
	}
	code, retry, body := query("192.0.2.1")
	if code != 429 || retry == "" || !strings.Contains(body, "retryAfterMs") || !strings.Contains(body, "share of query results") {
		t.Fatalf("over budget: %d %q %s", code, retry, body)
	}
	if code, _, _ := query("192.0.2.2"); code != 200 {
		t.Fatal("another client keeps its budget")
	}
}

func TestResultSizeDropsOversizedRow(t *testing.T) {
	h := newServer(t, true).Handler()
	// One row holding a list larger than the result bound.
	w := post(h, "/api/query", `{"query":"range x from 1 to 400000 step 1 | summarize make_list(strcat('padding-', x))"}`)
	if w.Code != 200 {
		t.Fatalf("%d %.300s", w.Code, w.Body)
	}
	if w.Body.Len() > query.MaxResultBytes || !strings.Contains(w.Body.String(), `"rowCount":0`) || !strings.Contains(w.Body.String(), `"truncated":"size"`) {
		t.Fatalf("%d bytes: %.300s", w.Body.Len(), w.Body)
	}
	// Rows up to the bound still arrive.
	w = post(h, "/api/query", `{"query":"range x from 1 to 50000 step 1 | extend pad = strrep('y', 200) | take 1000"}`)
	if !strings.Contains(w.Body.String(), `"rowCount":1000`) {
		t.Fatalf("%.300s", w.Body)
	}
}

func TestQueryErrorsAreBoundedAndCharged(t *testing.T) {
	s := newServer(t, true)
	s.SetResultBudget(3000)
	h := s.Handler()
	// assert quotes its message: a whole column could ride along in it.
	w := post(h, "/api/query", `{"query":"print assert(false, strrep('x', 100000))"}`)
	if w.Code != 400 || w.Body.Len() > 2*query.MaxErrorBytes || !strings.Contains(w.Body.String(), "…") {
		t.Fatalf("%d, %d bytes: %.200s", w.Code, w.Body.Len(), w.Body)
	}
	for range 3 {
		w = post(h, "/api/query", `{"query":"print assert(false, strrep('x', 100000))"}`)
	}
	if w.Code != 429 {
		t.Fatalf("errors must count against the budget: %d %.200s", w.Code, w.Body)
	}
}
