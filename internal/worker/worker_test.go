package worker

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/query"
)

// The test binary is its own worker.
func TestMain(m *testing.M) {
	if os.Getenv("STRIEM_TEST_WORKER") != "" {
		if err := Serve(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newPool(t *testing.T, workers int, memory int64) *Pool {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "m.yaml"), []byte("challengeName: T\ndatasets:\n  - {name: logs, table: Logs, path: logs.json, timestampPath: ts}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "logs.json"), []byte(`{"ts":"2026-08-04T08:00:00Z","user":"alice"}`+"\n"), 0o644)
	d, err := deploy.Load(context.Background(), filepath.Join(dir, "m.yaml"), deploy.Options{DataDir: filepath.Join(dir, "data"), SchemaOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	t.Setenv("STRIEM_ACCESS_KEY", "must-not-reach-a-worker")
	p, err := New(context.Background(), Options{
		Workers: workers, Memory: memory, Segments: d.Segments, Command: []string{os.Args[0]},
		Env: []string{"STRIEM_TEST_WORKER=1"}, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func ask(p *Pool, text string) query.Response {
	return p.Run(context.Background(), query.Request{Query: text, Now: time.Now()})
}

func works(t *testing.T, p *Pool) {
	t.Helper()
	for range p.Workers() + 1 {
		if r := ask(p, "Logs | project user"); r.Outcome != query.OK || !strings.Contains(string(r.Body), `[["alice"]]`) {
			t.Fatalf("%+v %s", r, r.Body)
		}
	}
}

func TestPool(t *testing.T) {
	p := newPool(t, 2, 512<<20)
	works(t, p)
	if r := ask(p, "Logs | where nope == 1"); r.Outcome != query.Invalid || r.Column < 2 || r.Message == "" {
		t.Errorf("%+v", r)
	}
	if r := p.Run(context.Background(), query.Request{Query: "Logs | where user == 1h", Validate: true}); r.Outcome == query.Failed {
		t.Errorf("%+v", r)
	}
	if p.Restarts() != 0 {
		t.Errorf("%d restarts", p.Restarts())
	}
	p.mu.Lock()
	for w := range p.alive {
		if text := strings.Join(w.cmd.Env, " "); strings.Contains(text, "must-not") {
			t.Error("the worker sees the server's environment")
		}
	}
	p.mu.Unlock()
}

// A worker that dies under a query fails that query alone, and is replaced.
func TestWorkerDeath(t *testing.T) {
	p := newPool(t, 2, 512<<20)
	done := make(chan query.Response)
	go func() { done <- ask(p, endless) }()
	time.Sleep(300 * time.Millisecond)
	p.mu.Lock()
	for w := range p.alive {
		w.kill()
	}
	p.mu.Unlock()
	want := query.Memory
	if runtime.GOOS == "windows" {
		// Nothing there kills processes for their memory.
		want = query.Failed
	}
	if r := <-done; r.Outcome != want {
		t.Errorf("%+v", r)
	}
	// The idle worker died too, which must not fail the next query.
	works(t, p)
	if p.Restarts() == 0 {
		t.Error("no restart counted")
	}
}

// endless doubles its work 40 times over, so it runs until it is stopped,
// and takes almost no memory.
var endless = "let f=(x:long){x+x}; range i from 1 to 1 step 1 | extend y=" + strings.Repeat("f(", 40) + "i" + strings.Repeat(")", 40)

// A query sent to a worker that is already dying runs on another one.
func TestIdleWorkerDeath(t *testing.T) {
	p := newPool(t, 2, 512<<20)
	for range 20 {
		p.mu.Lock()
		for w := range p.alive {
			w.kill()
		}
		p.mu.Unlock()
		if r := ask(p, "Logs | project user"); r.Outcome != query.OK {
			t.Fatalf("%+v", r)
		}
	}
}

func TestCancel(t *testing.T) {
	p := newPool(t, 1, 512<<20)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	r := p.Run(ctx, query.Request{Query: endless, Now: time.Now()})
	if r.Outcome != query.Canceled || time.Since(started) > 2*time.Second {
		t.Errorf("%+v after %v", r, time.Since(started))
	}
	works(t, p)
	if p.Restarts() != 0 {
		t.Error("a query that stops when canceled keeps its worker")
	}
}

// A worker stuck past its limit is ended.
func TestStuckWorker(t *testing.T) {
	p := newPool(t, 1, 512<<20)
	w := <-p.idle
	started := time.Now()
	stop := suspend(t, w.cmd.Process.Pid)
	defer stop()
	r, usable := p.run(context.Background(), w, query.Request{Query: "print 1", Validate: true}, 256<<20)
	if usable || r.Outcome != query.OK || time.Since(started) > 4*time.Second {
		t.Errorf("%+v %v after %v", r, usable, time.Since(started))
	}
	w.kill()
}

func TestDefaultWorkers(t *testing.T) {
	for _, c := range []struct {
		memory     int64
		processors int
		want       int
	}{{2 << 30, 20, 4}, {2 << 30, 2, 2}, {1 << 30, 8, 2}, {256 << 20, 1, 2}} {
		if got := DefaultWorkers(c.memory, c.processors); got != c.want {
			t.Errorf("%d/%d: %d", c.memory, c.processors, got)
		}
	}
}

// However many queries run, their memory stays within the pool's.
func TestGrant(t *testing.T) {
	for workers := 1; workers <= 6; workers++ {
		p := &Pool{options: Options{Workers: workers, Memory: 1200}}
		sum := int64(0)
		for k := range workers {
			got := p.grant()
			if sum += got; got < p.least() || k == 0 && got < p.options.Memory/2 {
				t.Errorf("%d workers: query %d is granted %d", workers, k, got)
			}
		}
		if sum > p.options.Memory {
			t.Errorf("%d workers: %d granted in all", workers, sum)
		}
	}
}

// A query past its memory ends in an error, not in a crash of the server.
func TestMemoryLimit(t *testing.T) {
	p := newPool(t, 2, 512<<20)
	for _, text := range []string{
		`range i from 1 to 15000000 step 1 | count`,
		`range i from 1 to 5000000 step 1 | extend a = i * 1.5, b = i * 2.5 | sort by a desc`,
		`range i from 1 to 2000000 step 1 | extend a = strcat("some longer text ", i) | sort by a desc | summarize make_set(a) by i % 10`,
	} {
		if r := ask(p, text); r.Outcome != query.Memory {
			t.Errorf("%s: %+v", text, r.Outcome)
		}
	}
	works(t, p)
}
