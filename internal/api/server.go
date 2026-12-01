package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kawijayaa/ksql"
	ksqlruntime "github.com/kawijayaa/ksql/runtime"
	"github.com/kawijayaa/striem/internal/database"
	"github.com/kawijayaa/striem/internal/kql"
	webassets "github.com/kawijayaa/striem/web"
	"github.com/mattn/go-sqlite3"
)

type Server struct {
	store         *database.Store
	logger        *slog.Logger
	mu            sync.RWMutex
	tableCatalog  kql.TableCatalog
	ready         bool
	startupError  string
	challengeName string
	prepareQuery  func(context.Context, string) (*sql.Stmt, error)
	nativeKusto   NativeKustoConfig
	// queryLimiter caps each client's concurrent queries; clientIPHeader
	// names the trusted proxy header that identifies clients, if any.
	queryLimiter   clientLimiter
	clientIPHeader string
	errorLogs      logLimiter
	accessKeyHash  []byte
	accessSession  string
	secureCookies  bool
}

func New(store *database.Store, logger *slog.Logger) *Server {
	tableCatalog, err := buildTableCatalog(context.Background(), store)
	if err != nil {
		panic(err)
	}
	challengeName, err := store.ChallengeName(context.Background())
	if err != nil {
		panic(err)
	}
	server := &Server{
		store:         store,
		logger:        logger,
		tableCatalog:  tableCatalog,
		ready:         true,
		challengeName: challengeName,
		prepareQuery:  store.QueryDB().PrepareContext,
	}
	server.queryLimiter.setCapacity(store.QueryConnections())
	return server
}

// SetChallengeName makes the deployment name available to the startup screen.
func (s *Server) SetChallengeName(name string) {
	s.mu.Lock()
	s.challengeName = name
	s.mu.Unlock()
}

func buildTableCatalog(ctx context.Context, store *database.Store) (kql.TableCatalog, error) {
	datasets, err := store.ListDatasets(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := store.ListFieldGroups(ctx)
	if err != nil {
		return nil, err
	}
	fieldsByTable := make(map[string][]kql.Field, len(groups))
	for _, group := range groups {
		fieldsByTable[group.Table] = logicalFields(group.Fields)
	}
	tableCatalog := make(kql.TableCatalog, len(datasets))
	for _, dataset := range datasets {
		if dataset.Table != "" {
			table := tableCatalog[dataset.Table]
			table.IDs = append(table.IDs, dataset.ID)
			table.Fields = fieldsByTable[dataset.Table]
			tableCatalog[dataset.Table] = table
		}
	}
	return tableCatalog, nil
}

// SetLoading keeps the static interface online while deployment data is ingested.
func (s *Server) SetLoading() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = false
	s.startupError = ""
}

// SetStartupError makes readiness failures visible without taking down the web server.
func (s *Server) SetStartupError(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = false
	s.startupError = message
}

// RefreshCatalog publishes the datasets and fields added during ingestion.
func (s *Server) RefreshCatalog(ctx context.Context) error {
	catalog, err := buildTableCatalog(ctx, s.store)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.tableCatalog = catalog
	s.ready = true
	s.startupError = ""
	s.mu.Unlock()
	return nil
}

func logicalFields(fields []database.Field) []kql.Field {
	reserved := map[string]struct{}{"timegenerated": {}, "source": {}, "rawdata": {}}
	result := make([]kql.Field, 0, len(fields))
	indexes := make(map[string]int)
	ambiguous := make(map[string]struct{})
	for _, field := range fields {
		if !isLogicalFieldName(field.Path) {
			continue
		}
		key := strings.ToLower(field.Path)
		if _, found := reserved[key]; found {
			continue
		}
		if _, found := ambiguous[key]; found {
			continue
		}
		if index, found := indexes[key]; found {
			result[index].Name = ""
			ambiguous[key] = struct{}{}
			continue
		}
		indexes[key] = len(result)
		result = append(result, kql.Field{Name: field.Path, Type: field.Type})
	}
	filtered := result[:0]
	for _, field := range result {
		if field.Name != "" {
			filtered = append(filtered, field)
		}
	}
	return filtered
}

func isLogicalFieldName(value string) bool {
	if value == "" {
		return false
	}
	for index, character := range value {
		if character != '_' && !unicode.IsLetter(character) && (index == 0 || !unicode.IsDigit(character)) {
			return false
		}
	}
	return true
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/ready", s.readiness)
	mux.HandleFunc("GET /api/schema", s.whenReady(s.schema))
	mux.HandleFunc("GET /api/fields", s.whenReady(s.fields))
	mux.HandleFunc("GET /api/questions", s.whenReady(s.questions))
	mux.HandleFunc("POST /api/questions/{id}/answer", s.whenReady(requireSameOrigin(s.submitAnswer)))
	mux.HandleFunc("POST /api/query", s.whenReady(requireSameOrigin(s.limitClientQueries(s.query))))
	mux.HandleFunc("POST /api/query/validate", s.whenReady(requireSameOrigin(s.limitClientQueries(s.validateQuery))))
	mux.HandleFunc("POST /api/kusto/query", s.whenReady(requireSameOrigin(s.limitClientQueries(s.nativeQuery))))
	mux.HandleFunc("GET /api/kusto/capabilities", s.whenReady(s.nativeCapabilities))
	mux.HandleFunc("POST /api/kusto/management", s.whenReady(requireSameOrigin(s.limitClientQueries(s.nativeManagement))))

	static, err := fs.Sub(webassets.Files, "dist")
	if err != nil {
		panic(err)
	}
	mux.Handle("/", http.FileServerFS(static))
	return s.logRequests(securityHeaders(s.requireAccessKey(mux)))
}

// contentSecurityPolicy allows only the bundled scripts, fonts and API.
// CodeMirror injects its editor styles at run time, so styles may be inline.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders sets browser protections on every response: the content
// security policy, no framing, no MIME sniffing and no referrer. API
// responses are never cached, so answers and flags stay out of caches.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy", contentSecurityPolicy)
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			header.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) fields(w http.ResponseWriter, r *http.Request) {
	groups, err := s.store.ListFieldGroups(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list available fields", nil)
		return
	}
	common := []database.Field{
		{Path: "TimeGenerated", Type: "datetime"},
		{Path: "Source", Type: "string"},
		{Path: "RawData", Type: "dynamic"},
	}
	writeJSON(w, http.StatusOK, map[string]any{"common": common, "tables": groups})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := s.store.DB().PingContext(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.mu.RLock()
	ready, startupError, challengeName := s.ready, s.startupError, s.challengeName
	s.mu.RUnlock()
	if !hasAccess(r.Context()) {
		// Readiness stays open to health checkers, but only visitors with
		// the access key learn what the deployment is.
		challengeName = ""
	}
	if startupError != "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error", "error": startupError, "challengeName": challengeName})
		return
	}
	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "loading", "challengeName": challengeName})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := s.store.DB().PingContext(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "challengeName": challengeName})
}

func (s *Server) whenReady(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		ready, startupError := s.ready, s.startupError
		s.mu.RUnlock()
		if !ready {
			message := "deployment is still ingesting"
			if startupError != "" {
				message = startupError
			}
			writeError(w, http.StatusServiceUnavailable, message, nil)
			return
		}
		next(w, r)
	}
}

func (s *Server) schema(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	tableCatalog := s.tableCatalog
	s.mu.RUnlock()
	datasets, err := s.store.ListDatasets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list tables", nil)
		return
	}
	challengeName, err := s.store.ChallengeName(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load workspace metadata", nil)
		return
	}
	sort.Slice(datasets, func(i, j int) bool {
		if datasets[i].Table == datasets[j].Table {
			return datasets[i].Name < datasets[j].Name
		}
		return datasets[i].Table < datasets[j].Table
	})
	var totalEvents int64
	tables := make([]map[string]any, 0, len(tableCatalog)+1)
	for _, dataset := range datasets {
		totalEvents += dataset.EventCount
	}
	tables = append(tables, map[string]any{
		"name": "Events", "description": "All datasets", "eventCount": totalEvents, "columns": schemaColumns(tableCatalog.Columns("Events")),
	})
	for index := 0; index < len(datasets); {
		dataset := datasets[index]
		if dataset.Table == "" {
			index++
			continue
		}
		eventCount := dataset.EventCount
		datasetNames := []string{dataset.Name}
		index++
		for index < len(datasets) && datasets[index].Table == dataset.Table {
			eventCount += datasets[index].EventCount
			datasetNames = append(datasetNames, datasets[index].Name)
			index++
		}
		tables = append(tables, map[string]any{
			"name": dataset.Table, "description": strings.Join(datasetNames, ", "), "eventCount": eventCount, "columns": schemaColumns(tableCatalog.Columns(dataset.Table)),
		})
	}
	first, last, err := s.store.EventTimeSpan(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load workspace metadata", nil)
		return
	}
	response := map[string]any{
		"challengeName": challengeName,
		"tables":        tables,
		"statements":    []string{"let", "declare query_parameters"},
		"operators":     []string{"where", "filter", "search", "project", "project-away", "project-keep", "project-rename", "project-reorder", "extend", "summarize", "distinct", "order by", "sort by", "top", "take", "limit", "sample", "sample-distinct", "count", "serialize", "as", "mv-expand", "mv-apply", "union", "join", "lookup", "invoke", "parse", "parse-where", "parse-kv", "render", "evaluate bag_unpack", "make-series"},
		"commands":      []string{".show tables", ".show table <name> cslschema", ".show table <name> kqlschema", ".show table <name> schema as json"},
		"functions":     []string{"prev", "next", "row_number", "row_cumsum", "row_rank_dense", "row_rank_min", "now", "ago", "datetime", "bool", "boolean", "toscalar", "materialize", "arg_max", "arg_min", "argmax", "argmin", "tostring", "toguid", "toint", "tolong", "toreal", "todouble", "todatetime", "tolower", "toupper", "isnull", "isnotnull", "isempty", "isnotempty", "parse_json", "parse_csv", "parse_xml", "extract_all", "extractall", "parsejson", "todynamic", "toobject", "array_length", "repeat", "array_concat", "array_iff", "array_iif", "array_index_of", "array_sum", "series_sum", "zip", "array_reverse", "array_slice", "array_split", "array_rotate_left", "array_rotate_right", "array_shift_left", "array_shift_right", "bag_keys", "bag_has_key", "bag_merge", "bag_zip", "bag_remove_keys", "bag_set_key", "set_has_element", "set_union", "set_intersect", "set_difference", "set_equals", "jaccard_index", "gzip_compress_to_base64_string", "gzip_decompress_from_base64_string", "zlib_compress_to_base64_string", "zlib_decompress_from_base64_string", "base64_decode_tostring", "base64_decodestring", "base64_encode_tostring", "base64_encodestring", "base64_decode_toarray", "base64_encode_fromarray", "range", "binary_all_and", "binary_all_or", "binary_all_xor", "tohex", "make_datetime", "datetime_add", "datetime_diff", "unixtime_seconds_todatetime", "unixtime_milliseconds_todatetime", "unixtime_microseconds_todatetime", "unixtime_nanoseconds_todatetime", "datetime_part", "datepart", "getyear", "getmonth", "monthofyear", "dayofmonth", "dayofyear", "hourofday", "week_of_year", "totimespan", "totime", "rand", "bin_at", "row_window_session", "hash", "hash_many", "hash_combine", "gettype", "parse_version", "parse_user_agent", "punycode_from_string", "punycode_to_string", "punycode_domain_to_string", "punycode_domain_from_string", "column_ifexists", "columnifexists", "bag_pack_columns", "array_strcat", "arraylength", "hash_xxhash64", "parse_command_line", "parse_path", "regex_quote", "indexof_regex", "has_any_index", "extract_json", "extractjson", "dynamic_to_json", "around", "buildschema", "bin_auto", "make_list_if", "make_set_if", "make_list_with_nulls", "makelist", "makeset", "has_ipv4", "has_ipv4_prefix", "has_any_ipv4", "has_any_ipv4_prefix", "percentile", "percentiles", "percentiles_array", "percentilew", "percentilesw", "percentilesw_array", "tdigest", "tdigest_merge", "merge_tdigest", "percentile_tdigest", "percentiles_array_tdigest", "rank_tdigest", "percentrank_tdigest", "hll", "hll_if", "hll_merge", "dcount_hll", "pack_all", "column_names_of", "string_size", "base64_encode_fromguid", "base64_decode_toguid", "datetime_utc_to_local", "datetime_local_to_utc", "new_guid", "array_sort_asc", "array_sort_desc", "format_datetime", "format_timespan", "make_timespan", "dayofweek", "typeof", "pi", "degrees", "radians", "cot", "exp2", "exp10", "log2", "gamma", "loggamma", "erf", "erfc", "isfinite", "isinf", "isnan", "max_of", "min_of", "strcmp", "isascii", "isutf8", "notempty", "notnull", "weekofyear", "countof", "strcat_array", "strcat_delim", "strrep", "translate", "reverse", "binary_and", "binary_or", "binary_xor", "binary_not", "binary_shift_left", "binary_shift_right", "bitset_count_ones", "unicode_codepoints_from_string", "unicode_codepoints_to_string", "to_utf8", "make_string", "hash_md5", "hash_sha1", "hash_sha256", "url_decode", "url_encode", "url_encode_component", "parse_url", "parseurl", "parse_urlquery", "parseurlquery", "ipv4_is_private", "ipv4_is_in_range", "parse_ipv4", "parse_ipv4_mask", "format_ipv4", "format_ipv4_mask", "ipv4_netmask_suffix", "ipv4_compare", "ipv4_is_match", "ipv4_range_to_cidr_list", "parse_ipv6", "parse_ipv6_mask", "ipv6_compare", "ipv6_is_match", "ipv6_is_in_range", "ipv4_is_in_any_range", "ipv6_is_in_any_range", "iff", "case", "coalesce", "strlen", "substring", "strcat", "split", "extract", "trim", "replace_string", "count", "countif", "sumif", "sum", "min", "minif", "max", "maxif", "avg", "avgif", "make_set", "make_list", "take_any", "take_anyif", "any", "anyif"},
	}
	if first != "" {
		// The time range picker offers ranges relative to the data, which in a
		// CTF is usually far from now.
		response["timeSpan"] = map[string]string{"start": first, "end": last}
	}
	writeJSON(w, http.StatusOK, response)
}

func schemaColumns(fields []kql.Field) []map[string]string {
	columns := make([]map[string]string, len(fields))
	for index, field := range fields {
		columns[index] = map[string]string{"name": field.Name, "type": field.Type}
	}
	return columns
}

type queryRequest struct {
	Query      string               `json:"query"`
	Parameters localParameterValues `json:"parameters"`
	// TimeRange limits every table in the query, like Sentinel's picker.
	TimeRange *queryTimeRange `json:"timeRange"`
}

type queryTimeRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// parse validates the range: RFC 3339 instants with start before end.
func (r *queryTimeRange) parse() (*kql.TimeRange, error) {
	if r == nil {
		return nil, nil
	}
	start, startErr := time.Parse(time.RFC3339Nano, r.Start)
	end, endErr := time.Parse(time.RFC3339Nano, r.End)
	if startErr != nil || endErr != nil || !start.Before(end) {
		return nil, errors.New("timeRange needs RFC 3339 start and end datetimes, with start before end")
	}
	return &kql.TimeRange{Start: start.UTC(), End: end.UTC()}, nil
}

type answerRequest struct {
	Answer string `json:"answer"`
}

func (s *Server) questions(w http.ResponseWriter, r *http.Request) {
	state, err := s.store.ChallengeState(r.Context())
	if err != nil {
		s.logger.Error("Could not list investigation questions", "error", err)
		writeError(w, http.StatusInternalServerError, "could not load investigation questions", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) submitAnswer(w http.ResponseWriter, r *http.Request) {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json", nil)
		return
	}
	var request answerRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "answer is required", nil)
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object", nil)
		return
	}
	request.Answer = strings.TrimSpace(request.Answer)
	if request.Answer == "" || utf8.RuneCountInString(request.Answer) > 512 {
		writeError(w, http.StatusBadRequest, "answer must contain 1 to 512 characters", nil)
		return
	}
	result, err := s.store.SubmitAnswer(r.Context(), r.PathValue("id"), request.Answer, time.Now().UTC())
	if errors.Is(err, database.ErrQuestionNotFound) {
		writeError(w, http.StatusNotFound, "question not found", nil)
		return
	}
	if err != nil {
		if s.errorLogs.allow(time.Now()) {
			s.logger.Error("Could not submit investigation answer", "question", r.PathValue("id"), "error", err)
		}
		writeError(w, http.StatusInternalServerError, "could not submit answer", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if result.Refused() {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "wait before trying again", "retryAfterMs": result.RetryAfterMilliseconds,
		})
		return
	}
	if result.Correct || !result.AlreadySolved {
		s.logger.Info("Answer submitted", "question", r.PathValue("id"), "correct", result.Correct, "solved", result.State.Solved, "total", result.State.Total)
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) query(w http.ResponseWriter, r *http.Request) {
	// One deadline covers compilation, whose pivot and bag_unpack key
	// discovery runs queries, and execution.
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeLimit)
	defer cancel()
	started := time.Now()
	compiled, ok := s.compileQuery(ctx, w, r, false)
	if !ok {
		return
	}

	var columns []string
	var results []map[string]any
	var truncation string
	opened := false
	err := s.store.RunQuery(ctx, compiled.SQL, compiled.Args, func(rows *sql.Rows) error {
		opened = true
		var err error
		columns, results, truncation, err = scanRows(rows, columnTypes{
			dynamic: compiled.DynamicColumns, boolean: compiled.BooleanColumns, timespan: compiled.TimespanColumns,
		}, kql.ResultLimit)
		return err
	})
	if err != nil {
		s.writeExecutionError(w, err, opened)
		return
	}
	response := map[string]any{
		"columns":    columns,
		"rows":       results,
		"rowCount":   len(results),
		"durationMs": time.Since(started).Milliseconds(),
	}
	if truncation != "" {
		// The player sees only part of the result, so say so and why.
		response["truncated"] = truncation
		response["rowLimit"] = kql.ResultLimit
	}
	if compiled.Visualization != nil {
		response["visualization"] = compiled.Visualization
	}
	writeJSON(w, http.StatusOK, response)
}

// writeExecutionError explains why a query failed. Failures the query
// causes itself, such as its limits or a failed assert(), are logged only at
// debug level, so a client repeating them cannot flood the server logs.
// Unexpected failures are logged as errors, at a bounded rate.
func (s *Server) writeExecutionError(w http.ResponseWriter, err error, opened bool) {
	var queryError *kql.Error
	var executionError sqlite3.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		queryError = errQueryTimeout
	case isOutOfMemory(err):
		queryError = errQueryMemory
	case opened && errors.As(err, &executionError) && executionError.Code == sqlite3.ErrError:
		// SQL errors during execution carry Striem's own runtime messages,
		// such as a function's size limit or a failed assert().
		queryError = &kql.Error{Message: executionError.Error(), Line: 1, Column: 1}
	}
	if queryError != nil {
		s.logger.Debug("Query stopped", "error", err)
		writeQueryError(w, queryError)
		return
	}
	if !opened {
		if s.errorLogs.allow(time.Now()) {
			s.logger.Error("Query execution failed", "error", err)
		}
		writeQueryError(w, invalidSQLExpressionError())
		return
	}
	if s.errorLogs.allow(time.Now()) {
		s.logger.Error("Could not read query result", "error", err)
	}
	writeError(w, http.StatusInternalServerError, "could not read query result", nil)
}

func (s *Server) validateQuery(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeLimit)
	defer cancel()
	if _, ok := s.compileQuery(ctx, w, r, true); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) compileQuery(ctx context.Context, w http.ResponseWriter, r *http.Request, prepare bool) (kql.CompiledQuery, bool) {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json", nil)
		return kql.CompiledQuery{}, false
	}
	var request queryRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || !utf8.Valid(body) {
		writeError(w, http.StatusBadRequest, "request must be UTF-8 JSON within 64 KiB", nil)
		return kql.CompiledQuery{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || strings.TrimSpace(request.Query) == "" {
		writeError(w, http.StatusBadRequest, "query is required", nil)
		return kql.CompiledQuery{}, false
	}
	if len(request.Query) > 32<<10 {
		writeError(w, http.StatusBadRequest, "query cannot exceed 32 KiB", nil)
		return kql.CompiledQuery{}, false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object", nil)
		return kql.CompiledQuery{}, false
	}

	timeRange, err := request.TimeRange.parse()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error(), nil)
		return kql.CompiledQuery{}, false
	}
	s.mu.RLock()
	tableCatalog := s.tableCatalog
	s.mu.RUnlock()
	compiled, err := kql.Compile(request.Query, time.Now(), kql.CompileConfig{
		TimeRange:     timeRange,
		Parameters:    localQueryParameters(request.Parameters),
		Tables:        tableCatalog,
		FullTextIndex: s.store.FullTextIndexEnabled(),
		BagKeys:       s.bagKeys(ctx),
		Values:        s.discoveredValues(ctx),
	})
	// Discovery queries run during compilation under their own shorter
	// deadline; compiler diagnostics carry its error only as text.
	if err != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), context.DeadlineExceeded.Error())) {
		writeQueryError(w, errQueryTimeout)
		return kql.CompiledQuery{}, false
	}
	if err != nil {
		writeQueryError(w, err)
		return kql.CompiledQuery{}, false
	}
	if !prepare {
		return compiled, true
	}
	statement, err := s.prepareQuery(ctx, compiled.SQL)
	if err != nil {
		writeQueryError(w, invalidSQLExpressionError())
		return kql.CompiledQuery{}, false
	}
	statement.Close()
	return compiled, true
}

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

// maxResultBytes bounds the result a query sends. Rows past it are cut
// off as rows past kql.ResultLimit are, and the response says so.
const maxResultBytes = 32 << 20

// Truncation reasons reported in query responses.
const (
	truncatedRows = "rows"
	truncatedSize = "size"
)

// queryTimeLimit bounds a query's compilation and execution together.
const queryTimeLimit = 5 * time.Second

var errQueryTimeout = &kql.Error{Message: "query exceeded the 5-second time limit; filter earlier, or add take or summarize", Line: 1, Column: 1}

// errQueryMemory reports a query stopped by the SQLite memory limit.
var errQueryMemory = &kql.Error{Message: "query needed more memory than the server allows; filter earlier, or add take or summarize", Line: 1, Column: 1}

func isOutOfMemory(err error) bool {
	var sqliteError sqlite3.Error
	return errors.As(err, &sqliteError) && sqliteError.Code == sqlite3.ErrNomem
}

// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER.
const maxSafeInteger = 1<<53 - 1

// columnTypes names the result columns the API converts from SQLite values.
type columnTypes struct {
	dynamic, boolean, timespan map[string]struct{}
}

// cellOverhead approximates what one decoded cell costs beyond its text:
// its map entry, interface value and JSON punctuation.
const cellOverhead = 64

// scanRows reads at most limit rows. When more rows exist, or the result
// would pass maxResultBytes, it stops and names the reason it truncated.
func scanRows(rows *sql.Rows, types columnTypes, limit int) ([]string, []map[string]any, string, error) {
	dynamicColumns, booleanColumns, timespans := types.dynamic, types.boolean, types.timespan
	columns, err := rows.Columns()
	if err != nil {
		return nil, nil, "", err
	}
	results := make([]map[string]any, 0)
	size := 0
	for rows.Next() {
		if len(results) >= limit {
			return columns, results, truncatedRows, nil
		}
		if size > maxResultBytes {
			return columns, results, truncatedSize, nil
		}
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, nil, "", err
		}
		row := make(map[string]any, len(columns))
		for index, column := range columns {
			value := values[index]
			// JSON has no nonfinite numbers. Infinite reals, such as 1.0/0.0,
			// go out as tostring() writes them; SQLite stores NaN as null.
			if number, ok := value.(float64); ok && (math.IsInf(number, 0) || math.IsNaN(number)) {
				value = ksqlruntime.FormatReal(number)
			}
			if _, timespan := timespans[column]; timespan {
				if ticks, ok := value.(int64); ok {
					value = ksql.FormatTimespan(ticks)
				}
			}
			if _, boolean := booleanColumns[column]; boolean {
				switch current := value.(type) {
				case int64:
					value = current != 0
				case float64:
					value = current != 0
				}
			}
			// Browsers parse JSON numbers as doubles; integers beyond ±2^53,
			// such as hashes and 64-bit IDs, go out as exact decimal strings.
			if integer, ok := value.(int64); ok && (integer > maxSafeInteger || integer < -maxSafeInteger) {
				value = strconv.FormatInt(integer, 10)
			}
			if bytes, ok := value.([]byte); ok {
				value = string(bytes)
			}
			size += cellOverhead + len(column)
			if text, ok := value.(string); ok {
				size += len(text)
			}
			if text, ok := value.(string); ok {
				if _, dynamic := dynamicColumns[column]; !dynamic {
					row[column] = value
					continue
				}
				trimmed := strings.TrimSpace(text)
				raw := json.RawMessage(trimmed)
				if integer, err := strconv.ParseInt(trimmed, 10, 64); err == nil && (integer > maxSafeInteger || integer < -maxSafeInteger) {
					// A bare dynamic integer beyond ±2^53 is sent exactly, as
					// top-level integers are.
					value = trimmed
				} else if json.Valid(raw) {
					value = raw
				}
			}
			row[column] = value
		}
		results = append(results, row)
	}
	return columns, results, "", rows.Err()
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

func writeQueryError(w http.ResponseWriter, err error) {
	var queryError *kql.Error
	if errors.As(err, &queryError) {
		writeError(w, http.StatusBadRequest, queryError.Message, map[string]int{"line": queryError.Line, "column": queryError.Column})
		return
	}
	writeError(w, http.StatusBadRequest, "query could not be executed", nil)
}

func invalidSQLExpressionError() *kql.Error {
	return &kql.Error{Message: "query contains an invalid column or expression", Line: 1, Column: 1}
}

func writeError(w http.ResponseWriter, status int, message string, position map[string]int) {
	response := map[string]any{"error": message}
	if position != nil {
		response["position"] = position
	}
	writeJSON(w, status, response)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("encode response", "error", err)
	}
}

// discoveredValues runs partition key discovery with its own deadline; the
// compiler bounds the discovery query's row count.
func (s *Server) discoveredValues(ctx context.Context) func(string, []any) ([]any, error) {
	return func(query string, args []any) ([]any, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var values []any
		err := s.store.RunQuery(ctx, query, args, func(rows *sql.Rows) error {
			for rows.Next() {
				var value any
				if err := rows.Scan(&value); err != nil {
					return err
				}
				values = append(values, value)
			}
			return rows.Err()
		})
		return values, err
	}
}

// bagKeys runs bag_unpack key discovery with its own deadline; the compiler
// bounds the discovery query's row count.
func (s *Server) bagKeys(ctx context.Context) func(string, []any) ([]ksql.BagKey, error) {
	return func(query string, args []any) ([]ksql.BagKey, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var keys []ksql.BagKey
		err := s.store.RunQuery(ctx, query, args, func(rows *sql.Rows) error {
			for rows.Next() {
				var key ksql.BagKey
				if err := rows.Scan(&key.Name, &key.JSONType); err != nil {
					return err
				}
				keys = append(keys, key)
			}
			return rows.Err()
		})
		return keys, err
	}
}
