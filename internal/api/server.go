// Package api serves the workspace's HTTP API and interface.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/catalog"
	"github.com/kawijayaa/striem/internal/engine"
	"github.com/kawijayaa/striem/internal/progress"
	"github.com/kawijayaa/striem/internal/value"
)

// Limits on requests and results.
const (
	maxRequestBytes = 64 << 10
	maxQueryBytes   = 32 << 10
	maxAnswerBytes  = 4 << 10
	// ResultLimit is how many rows a query returns.
	ResultLimit = 1000
	// maxResultBytes bounds the encoded result; rows past it are cut off,
	// including a single row that would cross it, such as a whole table
	// packed into one value by make_list. Hunting needs far less, and a low
	// bound keeps the query API from copying a dataset out quickly.
	maxResultBytes = 4 << 20
	queryTimeLimit = 5 * time.Second
	// validateTimeLimit bounds a validation run against empty tables.
	validateTimeLimit = time.Second
	// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER.
	maxSafeInteger = 1<<53 - 1
)

// Deployment is what the server publishes once loading finishes.
type Deployment struct {
	ChallengeName string
	Catalog       *catalog.Catalog
	Progress      *progress.Store
}

// Server is the HTTP API.
type Server struct {
	logger *slog.Logger
	static fs.FS

	mu             sync.RWMutex
	deployment     *Deployment
	empty          *catalog.Catalog
	challengeName  string
	clientIPHeader string
	accessKeyHash  []byte
	accessSession  string
	secureCookies  bool

	queryLimiter clientLimiter
	results      resultBudget
	errorLogs    logLimiter
	// now is replaceable in tests.
	now func() time.Time
	// queryBytes is each query's byte budget.
	queryBytes int64
}

// New returns a server that reports itself loading until SetDeployment.
// static holds the built interface.
func New(logger *slog.Logger, static fs.FS) *Server {
	s := &Server{logger: logger, static: static, now: time.Now}
	s.results.setCapacity(DefaultResultBudget)
	// Queries are CPU bound; more running at once only adds memory.
	slots := max(2, runtime.GOMAXPROCS(0))
	s.queryLimiter.setCapacity(slots)
	s.queryBytes = queryByteBudget(debug.SetMemoryLimit(-1), slots)
	return s
}

// queryByteBudget shares half the memory limit among the query slots, so
// queries running at once stay within it.
func queryByteBudget(limit int64, slots int) int64 {
	if limit <= 0 || limit == math.MaxInt64 {
		return engine.DefaultMaxBytes
	}
	return min(engine.DefaultMaxBytes, max(64<<20, limit/int64(2*slots)))
}

// SetChallengeName shows the deployment name while it loads.
func (s *Server) SetChallengeName(name string) {
	s.mu.Lock()
	s.challengeName = name
	s.mu.Unlock()
}

// SetDeployment publishes a loaded deployment.
func (s *Server) SetDeployment(d *Deployment) {
	s.mu.Lock()
	s.deployment = d
	s.empty = d.Catalog.Empty()
	s.challengeName = d.ChallengeName
	s.mu.Unlock()
}

func (s *Server) current() (*Deployment, *catalog.Catalog) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deployment, s.empty
}

// Handler returns the server's routes behind its access and header checks.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/ready", s.readiness)
	mux.HandleFunc("GET /api/schema", s.whenReady(s.schema))
	mux.HandleFunc("GET /api/questions", s.whenReady(s.questions))
	mux.HandleFunc("POST /api/questions/{id}/answer", s.whenReady(requireSameOrigin(s.submitAnswer)))
	mux.HandleFunc("POST /api/query", s.whenReady(requireSameOrigin(s.limitClientQueries(s.query))))
	mux.HandleFunc("POST /api/query/validate", s.whenReady(requireSameOrigin(s.limitClientQueries(s.validate))))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found", nil)
	})
	if s.static != nil {
		mux.Handle("/", staticHandler(s.static))
	}
	return s.logRequests(securityHeaders(blockAIAgents(s.requireAccessKey(mux))))
}

// staticHandler serves the interface; hashed assets are cached for a year.
// contentSecurityPolicy allows only the bundled scripts, fonts and API.
// CodeMirror injects its editor styles at run time, so styles may be inline.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders sets browser protections on every response. API
// responses are never cached, so answers and flags stay out of caches.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy", contentSecurityPolicy)
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			header.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	ready, name := s.deployment != nil, s.challengeName
	s.mu.RUnlock()
	if !hasAccess(r.Context()) {
		// Readiness stays open to health checkers, but only visitors with
		// the access key learn what the deployment is.
		name = ""
	}
	status, code := "ok", http.StatusOK
	if !ready {
		status, code = "loading", http.StatusServiceUnavailable
	}
	writeJSON(w, code, map[string]string{"status": status, "challengeName": name})
}

func (s *Server) whenReady(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d, _ := s.current(); d == nil {
			writeError(w, http.StatusServiceUnavailable, "deployment is still loading", nil)
			return
		}
		next(w, r)
	}
}

type schemaColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type schemaTable struct {
	Name     string         `json:"name"`
	Rows     int            `json:"rows"`
	Datasets []string       `json:"datasets"`
	Columns  []schemaColumn `json:"columns"`
}

func (s *Server) schema(w http.ResponseWriter, r *http.Request) {
	d, _ := s.current()
	infos := d.Catalog.Infos()
	tables := make([]schemaTable, 0, len(infos))
	for _, info := range infos {
		t := schemaTable{Name: info.Name, Rows: info.Rows, Datasets: info.Datasets, Columns: make([]schemaColumn, len(info.Columns))}
		if t.Datasets == nil {
			t.Datasets = []string{}
		}
		for k, c := range info.Columns {
			t.Columns[k] = schemaColumn{Name: c.Name, Type: c.Type.String()}
		}
		tables = append(tables, t)
	}
	response := map[string]any{
		"challengeName": d.ChallengeName, "tables": tables,
		"functions": engine.FunctionNames(), "aggregates": engine.AggregateNames(), "operators": engine.OperatorNames,
	}
	if len(infos) > 0 && infos[0].Rows > 0 {
		// The time range picker offers ranges relative to the data, which
		// in a CTF is usually far from now.
		response["timeSpan"] = map[string]string{
			"start": value.FormatDatetime(infos[0].MinTime),
			"end":   value.FormatDatetime(infos[0].MaxTime),
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) questions(w http.ResponseWriter, r *http.Request) {
	d, _ := s.current()
	writeJSON(w, http.StatusOK, d.Progress.State())
}

type answerRequest struct {
	Answer string `json:"answer"`
}

func (s *Server) submitAnswer(w http.ResponseWriter, r *http.Request) {
	var request answerRequest
	if !decodeRequest(w, r, maxAnswerBytes, &request) {
		return
	}
	request.Answer = strings.TrimSpace(request.Answer)
	if request.Answer == "" || utf8.RuneCountInString(request.Answer) > 512 {
		writeError(w, http.StatusBadRequest, "answer must contain 1 to 512 characters", nil)
		return
	}
	d, _ := s.current()
	id := r.PathValue("id")
	result, err := d.Progress.Submit(id, request.Answer, s.now().UTC())
	switch {
	case errors.Is(err, progress.ErrQuestionNotFound):
		writeError(w, http.StatusNotFound, "question not found", nil)
		return
	case err != nil:
		if s.errorLogs.allow(time.Now()) {
			s.logger.Error("could not record answer", "question", id, "error", err)
		}
		writeError(w, http.StatusInternalServerError, "could not submit answer", nil)
		return
	}
	if result.Refused {
		w.Header().Set("Retry-After", strconv.FormatInt((result.RetryAfterMs+999)/1000, 10))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "wait before trying again", "retryAfterMs": result.RetryAfterMs})
		return
	}
	if !result.AlreadySolved {
		s.logger.Info("answer submitted", "question", id, "correct", result.Correct, "solved", result.State.Solved, "total", result.State.Total)
	}
	writeJSON(w, http.StatusOK, result)
}

type queryRequest struct {
	Query string `json:"query"`
	// TimeRange limits every table in the query, like Sentinel's picker.
	TimeRange *timeRange `json:"timeRange"`
}

type timeRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

func (t *timeRange) parse() (*engine.TimeRange, error) {
	if t == nil {
		return nil, nil
	}
	start, startErr := time.Parse(time.RFC3339Nano, t.Start)
	end, endErr := time.Parse(time.RFC3339Nano, t.End)
	if startErr != nil || endErr != nil || !start.Before(end) {
		return nil, errors.New("timeRange needs RFC 3339 start and end datetimes, with start before end")
	}
	return &engine.TimeRange{Start: value.FromTime(start), End: value.FromTime(end)}, nil
}

// readQuery decodes and checks a query request.
func readQuery(w http.ResponseWriter, r *http.Request) (queryRequest, *engine.TimeRange, bool) {
	var request queryRequest
	if !decodeRequest(w, r, maxRequestBytes, &request) {
		return request, nil, false
	}
	if strings.TrimSpace(request.Query) == "" {
		writeError(w, http.StatusBadRequest, "query is required", nil)
		return request, nil, false
	}
	if len(request.Query) > maxQueryBytes {
		writeError(w, http.StatusBadRequest, "query cannot exceed 32 KiB", nil)
		return request, nil, false
	}
	tr, err := request.TimeRange.parse()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error(), nil)
		return request, nil, false
	}
	return request, tr, true
}

func (s *Server) query(w http.ResponseWriter, r *http.Request) {
	request, tr, ok := readQuery(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeLimit)
	defer cancel()
	started := time.Now()
	d, _ := s.current()
	client := s.clientKey(r)
	if wait := s.results.wait(client, time.Now()); wait > 0 {
		minutes := int64((wait + time.Minute - 1) / time.Minute)
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":        "this client has received its share of query results for now; try again in " + strconv.FormatInt(minutes, 10) + " min, or narrow the query with project, where or summarize",
			"retryAfterMs": wait.Milliseconds(),
		})
		return
	}
	result, err := engine.Run(ctx, d.Catalog, request.Query, engine.Options{Now: s.now(), TimeRange: tr, ResultRows: ResultLimit, MaxBytes: s.queryBytes})
	if err != nil {
		// Errors can quote data (assert, regex text built from toscalar),
		// so they count against the budget too.
		n := s.writeQueryError(w, err)
		if s.results.spend(client, n, time.Now()) {
			s.logger.Warn("client used up its result budget; it may be copying data out", "client", client, "budgetBytes", s.resultBudgetBytes(), "window", resultBudgetWindow.String())
		}
		return
	}
	body, truncation := encodeResult(result, time.Since(started))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(body)
	if s.results.spend(client, len(body), time.Now()) {
		s.logger.Warn("client used up its result budget; it may be copying data out", "client", client, "budgetBytes", s.resultBudgetBytes(), "window", resultBudgetWindow.String())
	}
	s.logger.Debug("query result", "client", client, "bytes", len(body), "truncated", truncation)
}

func (s *Server) validate(w http.ResponseWriter, r *http.Request) {
	request, tr, ok := readQuery(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), validateTimeLimit)
	defer cancel()
	_, empty := s.current()
	_, err := engine.Run(ctx, empty, request.Query, engine.Options{Now: s.now(), TimeRange: tr, MaxBytes: s.queryBytes})
	// Running out of time on empty tables says nothing about the query.
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		s.writeQueryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errQueryTimeout = &engine.Error{Message: "query exceeded the 5-second time limit; filter earlier, or add take or summarize"}

// writeQueryError explains why a query failed. Failures the query causes
// itself are logged only at debug level, so a client repeating them cannot
// flood the logs; internal errors are logged at a bounded rate.
// maxErrorBytes bounds a query error message. Some errors quote values
// (assert's message, an invalid regular expression built from data), so an
// unbounded message would carry data past the result limits.
const maxErrorBytes = 1024

// writeQueryError writes err for the player and returns the bytes written.
func (s *Server) writeQueryError(w http.ResponseWriter, err error) int {
	var queryError *engine.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		queryError = errQueryTimeout
	case errors.Is(err, context.Canceled):
		writeError(w, http.StatusBadRequest, "query was canceled", nil)
		return 0
	case errors.As(err, &queryError):
	default:
		if strings.HasPrefix(err.Error(), "internal error") {
			if s.errorLogs.allow(time.Now()) {
				s.logger.Error("query failed", "error", err)
			}
			writeError(w, http.StatusInternalServerError, "query could not be executed", nil)
			return 0
		}
		// Limits and runtime failures carry messages meant for the player.
		queryError = &engine.Error{Message: err.Error()}
	}
	s.logger.Debug("query stopped", "error", err)
	line, column := max(queryError.Span.Line, 1), max(queryError.Span.Column, 1)
	message := truncateUTF8(queryError.Message, maxErrorBytes)
	writeError(w, http.StatusBadRequest, message, map[string]int{"line": line, "column": column})
	return len(message) + 64
}

// truncateUTF8 cuts s to at most n bytes on a rune boundary, marking the cut.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// encodeResult writes the query response by hand, since results can be
// large and their values need Kusto's formatting.
func encodeResult(result *engine.Result, elapsed time.Duration) ([]byte, string) {
	t := result.Table
	b := make([]byte, 0, 4096)
	b = append(b, `{"columns":[`...)
	for k, c := range t.Columns {
		if k > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"name":`...)
		b = value.AppendQuoted(b, c.Name)
		b = append(b, `,"type":`...)
		b = value.AppendQuoted(b, c.Type.String())
		b = append(b, '}')
	}
	b = append(b, `],"rows":[`...)
	truncation := ""
	if result.Truncated {
		truncation = "rows"
	}
	count := 0
	for _, row := range result.Rows {
		before := len(b)
		if count > 0 {
			b = append(b, ',')
		}
		b = append(b, '[')
		for k, cell := range row {
			if k > 0 {
				b = append(b, ',')
			}
			b = appendCell(b, cell)
		}
		b = append(b, ']')
		// A row that crosses the bound is dropped whole, however large.
		if len(b) > maxResultBytes {
			b = b[:before]
			truncation = "size"
			break
		}
		count++
	}
	b = append(b, `],"rowCount":`...)
	b = strconv.AppendInt(b, int64(count), 10)
	b = append(b, `,"durationMs":`...)
	b = strconv.AppendInt(b, elapsed.Milliseconds(), 10)
	if truncation != "" {
		// The player sees only part of the result, so say so and why.
		b = append(b, `,"truncated":`...)
		b = value.AppendQuoted(b, truncation)
		b = append(b, `,"rowLimit":`...)
		b = strconv.AppendInt(b, ResultLimit, 10)
	}
	if result.Render != nil {
		if encoded, err := json.Marshal(result.Render); err == nil {
			b = append(b, `,"visualization":`...)
			b = append(b, encoded...)
		}
	}
	b = append(b, "}\n"...)
	return b, truncation
}

// appendCell writes one value. Integers beyond ±2^53, such as hashes and
// 64-bit IDs, go out as exact decimal strings, since browsers parse JSON
// numbers as doubles.
func appendCell(b []byte, cell any) []byte {
	switch v := cell.(type) {
	case int64:
		if v > maxSafeInteger || v < -maxSafeInteger {
			b = append(b, '"')
			b = strconv.AppendInt(b, v, 10)
			return append(b, '"')
		}
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return value.AppendQuoted(b, value.FormatReal(v))
		}
	}
	return value.AppendJSON(b, cell)
}

// decodeRequest reads one JSON object of at most limit bytes.
func decodeRequest(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json", nil)
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || !utf8.Valid(body) {
		writeError(w, http.StatusBadRequest, "request must be UTF-8 JSON within "+strconv.FormatInt(limit>>10, 10)+" KiB", nil)
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "request is not valid JSON for this endpoint", nil)
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object", nil)
		return false
	}
	return true
}

// requireSameOrigin rejects cross-site requests: the custom header cannot
// be sent cross-origin without a CORS preflight, which Striem never grants.
func requireSameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Striem-Request") != "1" {
			writeError(w, http.StatusForbidden, "request could not be verified", nil)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			writeError(w, http.StatusForbidden, "cross-origin requests are not allowed", nil)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			parsed, err := url.Parse(origin)
			if err != nil || parsed.Host == "" || !strings.EqualFold(parsed.Host, r.Host) {
				writeError(w, http.StatusForbidden, "cross-origin requests are not allowed", nil)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.logger.Enabled(r.Context(), slog.LevelDebug) {
			next.ServeHTTP(w, r)
			return
		}
		started := time.Now()
		next.ServeHTTP(w, r)
		s.logger.DebugContext(r.Context(), r.Method+" "+r.URL.Path, "duration", time.Since(started))
	})
}

func writeError(w http.ResponseWriter, status int, message string, position map[string]int) {
	response := map[string]any{"error": message}
	if position != nil {
		response["position"] = position
	}
	writeJSON(w, status, response)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("encode response", "error", err)
	}
}
