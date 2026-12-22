package api

import (
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"
)

// queryBuckets are the upper bounds, in seconds, of the duration histogram.
var queryBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// metrics counts what an operator running a deployment per team needs to
// tell a busy one from a broken one.
type metrics struct {
	mu       sync.Mutex
	outcomes map[string]int64
	buckets  [10]int64 // one per bound of queryBuckets, and the rest
	seconds  float64
	granted  int64
	denied   int64
}

// query counts a query that ended with outcome after took. Throttled ones
// did not run, so they are not timed.
func (m *metrics) query(outcome string, took time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.outcomes == nil {
		m.outcomes = map[string]int64{}
	}
	m.outcomes[outcome]++
	if outcome == "throttled" {
		return
	}
	k := 0
	for k < len(queryBuckets) && took.Seconds() > queryBuckets[k] {
		k++
	}
	m.buckets[k]++
	m.seconds += took.Seconds()
}

func (m *metrics) access(granted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if granted {
		m.granted++
	} else {
		m.denied++
	}
}

// Version is the build's version, shown by /metrics and the interface.
var Version = "dev"

// serveMetrics writes the metrics in Prometheus's text format.
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	family := func(name, kind, help string) { fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind) }
	single := func(name, kind, help string, v any) {
		family(name, kind, help)
		fmt.Fprintf(w, "%s %v\n", name, v)
	}
	family("striem_build_info", "gauge", "The running version.")
	fmt.Fprintf(w, "striem_build_info{version=%q} 1\n", Version)

	d := s.current()
	ready := 0
	if d != nil {
		ready = 1
	}
	single("striem_ready", "gauge", "Whether the deployment is loaded.", ready)

	s.metrics.mu.Lock()
	outcomes, buckets, seconds := maps.Clone(s.metrics.outcomes), s.metrics.buckets, s.metrics.seconds
	granted, denied := s.metrics.granted, s.metrics.denied
	s.metrics.mu.Unlock()
	family("striem_queries_total", "counter", "Queries by how they ended.")
	for _, outcome := range slices.Sorted(maps.Keys(outcomes)) {
		fmt.Fprintf(w, "striem_queries_total{outcome=%q} %d\n", outcome, outcomes[outcome])
	}
	family("striem_query_duration_seconds", "histogram", "How long queries ran, including the wait for a worker.")
	total := int64(0)
	for k, n := range buckets {
		bound := "+Inf"
		if k < len(queryBuckets) {
			bound = strconv.FormatFloat(queryBuckets[k], 'g', -1, 64)
		}
		total += n
		fmt.Fprintf(w, "striem_query_duration_seconds_bucket{le=%q} %d\n", bound, total)
	}
	fmt.Fprintf(w, "striem_query_duration_seconds_sum %g\nstriem_query_duration_seconds_count %d\n", seconds, total)
	running, waiting := s.queryLimiter.load()
	single("striem_queries_running", "gauge", "Queries running now.", running)
	single("striem_queries_waiting", "gauge", "Queries waiting for a worker.", waiting)
	family("striem_access_attempts_total", "counter", "Uses of the access key.")
	fmt.Fprintf(w, "striem_access_attempts_total{result=\"granted\"} %d\nstriem_access_attempts_total{result=\"denied\"} %d\n", granted, denied)

	if d != nil {
		single("striem_query_workers", "gauge", "Query worker processes.", d.Workers)
		if pool, ok := d.Queries.(interface{ Restarts() int64 }); ok {
			single("striem_query_worker_restarts_total", "counter", "Workers ended by a query and replaced.", pool.Restarts())
		}
		family("striem_table_rows", "gauge", "Rows of each table.")
		for _, info := range d.Catalog.Infos() {
			fmt.Fprintf(w, "striem_table_rows{table=%q} %d\n", info.Name, info.Rows)
		}
		family("striem_records_left_out", "gauge", "Records the import left out, by reason.")
		fmt.Fprintf(w, "striem_records_left_out{reason=\"invalid\"} %d\nstriem_records_left_out{reason=\"timestamp\"} %d\n", d.Invalid, d.Skipped)
		state := d.Progress.State()
		single("striem_questions", "gauge", "Questions in the challenge.", state.Total)
		single("striem_questions_solved", "gauge", "Questions solved.", state.Solved)
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	single("striem_server_heap_bytes", "gauge", "Heap of the server process, without the workers.", memory.HeapAlloc)
}
