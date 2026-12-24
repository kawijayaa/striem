// Package query runs one query and encodes its result for the API.
package query

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/catalog"
	"github.com/kawijayaa/striem/internal/engine"
	"github.com/kawijayaa/striem/internal/value"
)

const (
	// ResultLimit is how many rows a query returns.
	ResultLimit = 1000
	// MaxResultBytes bounds the encoded result; rows past it are cut off,
	// including a single row that would cross it, such as a whole table
	// packed into one value by make_list. Hunting needs far less, and a low
	// bound keeps the query API from copying a dataset out quickly.
	MaxResultBytes = 4 << 20
	// TimeLimit bounds a query, and ValidateTimeLimit a check against
	// empty tables.
	TimeLimit         = 5 * time.Second
	ValidateTimeLimit = time.Second
	// ExportTimeLimit bounds a query whose whole result goes to a file.
	ExportTimeLimit = 10 * time.Minute
	// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER.
	maxSafeInteger = 1<<53 - 1
	// MaxErrorBytes bounds a query error message. Some errors quote values
	// (assert's message, an invalid regular expression built from data), so
	// an unbounded message would carry data past the result limits.
	MaxErrorBytes = 1024
)

// Request is one query to run.
type Request struct {
	Query     string            `json:"query"`
	Now       time.Time         `json:"now"`
	TimeRange *engine.TimeRange `json:"timeRange,omitempty"`
	// Validate checks the query against empty tables and returns no rows.
	Validate bool `json:"validate,omitempty"`
	// Export writes the whole result to a file instead of returning it. Only
	// the desktop application asks for it; the API has no way to.
	Export *Export `json:"export,omitempty"`
}

// Limit is how long the request may run.
func (r Request) Limit() time.Duration {
	if r.Validate {
		return ValidateTimeLimit
	}
	if r.Export != nil {
		return ExportTimeLimit
	}
	return TimeLimit
}

// Outcome says how a query ended.
type Outcome string

// The outcomes. They label metrics, so there are few of them.
const (
	OK       Outcome = "ok"
	Invalid  Outcome = "invalid"
	Timeout  Outcome = "timeout"
	Memory   Outcome = "memory"
	Canceled Outcome = "canceled"
	Failed   Outcome = "failed"
)

// Response is a finished query: an encoded result, or a message for the
// player with the position it is about.
type Response struct {
	Outcome Outcome `json:"outcome"`
	Message string  `json:"message,omitempty"`
	Line    int     `json:"line,omitempty"`
	Column  int     `json:"column,omitempty"`
	// Detail is for the log only.
	Detail string `json:"detail,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	// Truncated is "rows" or "size" when the result is cut.
	Truncated string `json:"truncated,omitempty"`
	Body      []byte `json:"-"`
}

// Fail is the response to a query that ended with outcome.
func Fail(outcome Outcome) Response {
	r := Response{Outcome: outcome, Line: 1, Column: 1}
	switch outcome {
	case Timeout:
		r.Message = "query exceeded the 5-second time limit; filter earlier, or add take or summarize"
	case Memory:
		r.Message = engine.ErrBudget.Error()
	case Canceled:
		r.Message = "query was canceled"
	default:
		r.Message = "query could not be executed"
	}
	return r
}

// Runner runs queries over one deployment's tables.
type Runner struct {
	Tables *catalog.Catalog
	Empty  *catalog.Catalog
	// MaxBytes is each query's memory budget.
	MaxBytes int64
}

// NewRunner returns a runner for tables.
func NewRunner(tables *catalog.Catalog, maxBytes int64) *Runner {
	return &Runner{Tables: tables, Empty: tables.Empty(), MaxBytes: maxBytes}
}

// Run runs a query to its end or its time limit.
func (r *Runner) Run(ctx context.Context, request Request) Response {
	ctx, cancel := context.WithTimeout(ctx, request.Limit())
	defer cancel()
	started := time.Now()
	options := engine.Options{Now: request.Now, TimeRange: request.TimeRange, MaxBytes: r.MaxBytes}
	if request.Export != nil {
		return r.export(ctx, request, options)
	}
	tables := r.Empty
	if !request.Validate {
		tables = r.Tables
		options.ResultRows, options.ResultBytes = ResultLimit, MaxResultBytes
	}
	result, err := engine.Run(ctx, tables, request.Query, options)
	if err != nil {
		return failure(err, request.Validate)
	}
	if request.Validate {
		return Response{Outcome: OK}
	}
	body, rows, truncated := encodeResult(result, time.Since(started))
	return Response{Outcome: OK, Rows: rows, Truncated: truncated, Body: body}
}

func failure(err error, validate bool) Response {
	var queryError *engine.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		if validate {
			// Running out of time on empty tables says nothing about the
			// query.
			return Response{Outcome: OK}
		}
		return Fail(Timeout)
	case errors.Is(err, context.Canceled):
		return Fail(Canceled)
	case errors.Is(err, engine.ErrBudget):
		return Fail(Memory)
	case errors.As(err, &queryError):
	case strings.HasPrefix(err.Error(), "internal error"):
		r := Fail(Failed)
		r.Detail = truncateUTF8(err.Error(), MaxErrorBytes)
		return r
	default:
		// Limits and runtime failures carry messages meant for the player.
		queryError = &engine.Error{Message: err.Error()}
	}
	return Response{
		Outcome: Invalid, Message: truncateUTF8(queryError.Message, MaxErrorBytes),
		Line: max(queryError.Span.Line, 1), Column: max(queryError.Span.Column, 1),
	}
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
func encodeResult(result *engine.Result, elapsed time.Duration) ([]byte, int, string) {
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
		if len(b) > MaxResultBytes {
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
	return b, count, truncation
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
