package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/progress"
)

const manifest = `challengeName: Test
flag: flag{done}
submissionCooldown: 1s
questions:
  - id: q1
    title: One
    prompt: Which user?
    acceptedAnswers: [bob]
datasets:
  - name: logs
    table: Logs
    path: logs.json
    timestampPath: ts
`

const records = `{"ts":"2026-08-04T08:00:00Z","user":"alice","n":9007199254740993}
{"ts":"2026-08-04T09:00:00Z","user":"bob","n":1}
`

func newServer(t *testing.T, ready bool) *Server {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "m.yaml"), []byte(manifest), 0o644)
	os.WriteFile(filepath.Join(dir, "logs.json"), []byte(records), 0o644)
	s := New(slog.New(slog.DiscardHandler), fstest.MapFS{"index.html": {Data: []byte("<html>")}})
	s.now = func() time.Time { return time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC) }
	if !ready {
		return s
	}
	d, err := deploy.Load(context.Background(), filepath.Join(dir, "m.yaml"), deploy.Options{DataDir: filepath.Join(dir, "data")})
	if err != nil {
		t.Fatal(err)
	}
	challenge, _ := d.Manifest.Challenge()
	p, err := progress.Open(filepath.Join(dir, "progress.json"), challenge)
	if err != nil {
		t.Fatal(err)
	}
	s.SetDeployment(&Deployment{ChallengeName: "Test", Catalog: d.Catalog, Progress: p})
	return s
}

func post(h http.Handler, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Striem-Request", "1")
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func get(h http.Handler, path string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestQuery(t *testing.T) {
	h := newServer(t, true).Handler()
	w := post(h, "/api/query", `{"query":"Logs | project user, n, TimeGenerated | sort by user asc"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var body struct {
		Columns []struct{ Name, Type string }
		Rows    [][]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Rows) != 2 || body.Columns[1].Type != "long" {
		t.Fatalf("%s", w.Body)
	}
	// Integers past 2^53 go out as exact strings.
	if body.Rows[0][1] != "9007199254740993" || body.Rows[1][1] != 1.0 {
		t.Fatalf("big integers: %v", body.Rows)
	}
	if body.Rows[0][2] != "2026-08-04T08:00:00Z" {
		t.Fatalf("datetime: %v", body.Rows[0][2])
	}

	w = post(h, "/api/query", `{"query":"Logs | where nope == 1"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"position":{"column":`) {
		t.Fatalf("error: %d %s", w.Code, w.Body)
	}
	w = post(h, "/api/query", `{"query":"Logs | count","timeRange":{"start":"2026-08-04T08:30:00Z","end":"2026-08-04T10:00:00Z"}}`)
	if !strings.Contains(w.Body.String(), `"rows":[[1]]`) {
		t.Fatalf("time range: %s", w.Body)
	}
	w = post(h, "/api/query", `{"query":"range x from 1 to 5000 step 1"}`)
	if !strings.Contains(w.Body.String(), `"truncated":"rows"`) || !strings.Contains(w.Body.String(), `"rowCount":1000`) {
		t.Fatalf("truncation: %.300s", w.Body)
	}
	w = post(h, "/api/query", `{"query":"print 1 | render barchart"}`)
	if !strings.Contains(w.Body.String(), `"visualization":{"visualization":"barchart"`) {
		t.Fatalf("render: %s", w.Body)
	}
}

func TestValidate(t *testing.T) {
	h := newServer(t, true).Handler()
	if w := post(h, "/api/query/validate", `{"query":"Logs | where user == 'x'"}`); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := post(h, "/api/query/validate", `{"query":"Logs | where usr == 'x'"}`); w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestRequestChecks(t *testing.T) {
	h := newServer(t, true).Handler()
	cases := []struct {
		name    string
		body    string
		headers []string
		code    int
	}{
		{"no csrf header", `{"query":"print 1"}`, []string{"X-Striem-Request", ""}, 403},
		{"cross site", `{"query":"print 1"}`, []string{"Sec-Fetch-Site", "cross-site"}, 403},
		{"other origin", `{"query":"print 1"}`, []string{"Origin", "https://evil.example"}, 403},
		{"same origin", `{"query":"print 1"}`, []string{"Origin", "http://example.com"}, 200},
		{"wrong type", `{"query":"print 1"}`, []string{"Content-Type", "text/plain"}, 415},
		{"unknown field", `{"query":"print 1","x":1}`, nil, 400},
		{"two objects", `{"query":"print 1"}{}`, nil, 400},
		{"empty", `{"query":"  "}`, nil, 400},
		{"too long", `{"query":"` + strings.Repeat("x", 40<<10) + `"}`, nil, 400},
		{"too big", `{"query":"` + strings.Repeat("x", 70<<10) + `"}`, nil, 400},
		{"bad range", `{"query":"print 1","timeRange":{"start":"x","end":"y"}}`, nil, 400},
	}
	for _, c := range cases {
		if w := post(h, "/api/query", c.body, c.headers...); w.Code != c.code {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	w := get(h, "/api/schema")
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("headers: %v", w.Header())
	}
	if w := get(h, "/api/nope"); w.Code != 404 {
		t.Errorf("unknown api: %d", w.Code)
	}
}

func TestAnswers(t *testing.T) {
	h := newServer(t, true).Handler()
	w := get(h, "/api/questions")
	if strings.Contains(w.Body.String(), "flag{") || strings.Contains(w.Body.String(), "bob") {
		t.Fatalf("questions leak answers: %s", w.Body)
	}
	w = post(h, "/api/questions/q1/answer", `{"answer":"alice"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"correct":false`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = post(h, "/api/questions/q1/answer", `{"answer":"bob"}`)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("cooldown: %d %s", w.Code, w.Body)
	}
	if w := post(h, "/api/questions/zz/answer", `{"answer":"bob"}`); w.Code != 404 {
		t.Fatalf("unknown question: %d", w.Code)
	}
	if w := post(h, "/api/questions/q1/answer", `{"answer":""}`); w.Code != 400 {
		t.Fatalf("empty answer: %d", w.Code)
	}
}

func TestFlagAfterSolve(t *testing.T) {
	h := newServer(t, true).Handler()
	w := post(h, "/api/questions/q1/answer", `{"answer":" BOB "}`)
	if !strings.Contains(w.Body.String(), `"flag":"flag{done}"`) {
		t.Fatalf("%s", w.Body)
	}
}

func TestLoading(t *testing.T) {
	s := newServer(t, false)
	s.SetChallengeName("Secret Name")
	h := s.Handler()
	if w := get(h, "/api/ready"); w.Code != 503 || !strings.Contains(w.Body.String(), "loading") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := post(h, "/api/query", `{"query":"print 1"}`); w.Code != 503 {
		t.Fatalf("query while loading: %d", w.Code)
	}
}

func TestAccessKey(t *testing.T) {
	s := newServer(t, true)
	if err := s.SetAccessKey("short"); err == nil {
		t.Fatal("short keys must be refused")
	}
	key := "abcdefghijklmnop1234"
	if err := s.SetAccessKey(key); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	if w := get(h, "/api/schema"); w.Code != 401 {
		t.Fatalf("no key: %d", w.Code)
	}
	if w := get(h, "/"); w.Code != 401 {
		t.Fatalf("page without key: %d", w.Code)
	}
	if w := get(h, "/api/ready"); w.Code != 200 || strings.Contains(w.Body.String(), "Test") {
		t.Fatalf("ready without key hides the name: %d %s", w.Code, w.Body)
	}
	if w := get(h, "/?key=wrong"); w.Code != 401 {
		t.Fatalf("wrong key: %d", w.Code)
	}
	w := get(h, "/?key="+key)
	if w.Code != 303 || w.Header().Get("Location") != "/" {
		t.Fatalf("key link: %d %v", w.Code, w.Header())
	}
	for path, want := range map[string]string{"//evil.example/x": "/evil.example/x", "/\\evil.example": "/evil.example", "/a/b": "/a/b"} {
		if w := get(h, path+"?key="+key+"&q=1"); w.Header().Get("Location") != want+"?q=1" {
			t.Errorf("%s redirects to %q", path, w.Header().Get("Location"))
		}
	}
	cookie := w.Result().Cookies()[0]
	if cookie.Value == key || !cookie.HttpOnly {
		t.Fatalf("cookie %+v", cookie)
	}
	if w := get(h, "/api/schema", "Cookie", cookie.Name+"="+cookie.Value); w.Code != 200 {
		t.Fatalf("cookie access: %d", w.Code)
	}
	if w := get(h, "/api/schema", "Authorization", "bearer "+key); w.Code != 200 {
		t.Fatalf("the bearer scheme is case-insensitive: %d", w.Code)
	}
	if w := get(h, "/api/schema", "Authorization", "Bearer "+key); w.Code != 200 {
		t.Fatalf("bearer access: %d", w.Code)
	}
}

func TestSignInPage(t *testing.T) {
	var log strings.Builder
	s := newServer(t, true)
	s.logger = slog.New(slog.NewTextHandler(&log, nil))
	key := "abcdefghijklmnop1234"
	if err := s.SetAccessKey(key); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	form := []string{"Content-Type", "application/x-www-form-urlencoded", "X-Striem-Request", ""}
	if w := get(h, "/"); w.Code != 401 || !strings.Contains(w.Body.String(), `action="/access"`) || strings.Contains(w.Body.String(), "Test") {
		t.Errorf("page: %d %s", w.Code, w.Body)
	}
	if policy := get(h, "/").Header().Get("Referrer-Policy"); policy != "same-origin" {
		t.Errorf("under %q browsers post the form with a null origin", policy)
	}
	if w := get(h, "/access.js"); w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Errorf("script: %d %v", w.Code, w.Header())
	}
	if w := post(h, "/access", "key=wrongwrongwrongwrong", form...); w.Code != 401 || len(w.Result().Cookies()) != 0 || !strings.Contains(w.Body.String(), "not right") {
		t.Errorf("wrong key: %d %s", w.Code, w.Body)
	}
	if w := post(h, "/access", "key="+key, append(form, "Origin", "https://evil.example")...); w.Code != 400 {
		t.Errorf("cross-site sign-in: %d", w.Code)
	}
	w := post(h, "/access", "key="+key, form...)
	if w.Code != 303 || w.Header().Get("Location") != "/" || len(w.Result().Cookies()) != 1 {
		t.Fatalf("sign in: %d %v", w.Code, w.Header())
	}
	cookie := w.Result().Cookies()[0]
	if w := get(h, "/", "Cookie", cookie.Name+"="+cookie.Value); w.Code != 200 {
		t.Errorf("after signing in: %d", w.Code)
	}
	if text := log.String(); !strings.Contains(text, "access denied") || !strings.Contains(text, "access granted") || strings.Contains(text, "wrongwrong") || strings.Contains(text, key) {
		t.Errorf("log: %s", text)
	}
}

func TestMetrics(t *testing.T) {
	s := newServer(t, true)
	h := s.Handler()
	post(h, "/api/query", `{"query":"Logs | count"}`)
	post(h, "/api/query", `{"query":"Logs | nope"}`)
	body := get(h, "/metrics").Body.String()
	for _, want := range []string{`striem_queries_total{outcome="ok"} 1`, `striem_queries_total{outcome="invalid"} 1`, `striem_query_duration_seconds_count 2`, `striem_table_rows{table="Logs"} 2`, "striem_ready 1", "striem_questions 1"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in\n%s", want, body)
		}
	}
	s.SetAccessKey("abcdefghijklmnop1234")
	if w := get(h, "/metrics"); w.Code != 401 {
		t.Errorf("metrics without the key: %d", w.Code)
	}
}

func TestStatic(t *testing.T) {
	h := newServer(t, true).Handler()
	w := get(h, "/")
	body, _ := io.ReadAll(w.Body)
	if w.Code != 200 || string(body) != "<html>" || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("%d %s %v", w.Code, body, w.Header())
	}
}

func TestClientKey(t *testing.T) {
	s := newServer(t, false)
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "[2001:db8::1]:5000"
	if got := s.clientKey(r); got != "2001:db8::/64" {
		t.Fatalf("ipv6 grouping: %s", got)
	}
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := s.clientKey(r); got != "2001:db8::/64" {
		t.Fatalf("untrusted header used: %s", got)
	}
	s.SetClientIPHeader("X-Forwarded-For")
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 1.2.3.4")
	if got := s.clientKey(r); got != "1.2.3.4" {
		t.Fatalf("trusted header: %s", got)
	}
	// A proxy that adds its own line: the client's forged first line is ignored.
	r.Header.Set("X-Forwarded-For", "6.6.6.6")
	r.Header.Add("X-Forwarded-For", "10.0.0.5")
	if got := s.clientKey(r); got != "10.0.0.5" {
		t.Fatalf("forged first line used: %s", got)
	}
}
