package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/query"
)

const (
	// grace is how long past its limit or its cancellation a query may
	// take to stop before its process is ended.
	grace = time.Second
	// startLimit bounds a worker's start.
	startLimit = 30 * time.Second
	// maxRestartDelay bounds the wait between attempts to start a worker
	// that keeps failing to.
	maxRestartDelay = 10 * time.Second
)

// Options configure a pool.
type Options struct {
	Workers int
	// Memory is what the workers' heaps may take together.
	Memory   int64
	Segments []deploy.Segment
	// Command is the worker's command line.
	Command []string
	// Env is added to the workers' environment, which is otherwise empty.
	Env    []string
	Logger *slog.Logger
}

// Pool runs queries on a fixed number of worker processes.
type Pool struct {
	options Options
	idle    chan *process
	// closing ends restarts; processes are ended by Close.
	closing context.Context
	close   context.CancelFunc
	wg      sync.WaitGroup

	mu    sync.Mutex
	alive map[*process]struct{}
	// granted is the memory of the queries running now, and running how
	// many they are.
	granted int64
	running int

	restarts atomic.Int64
	lastID   atomic.Uint64
}

// minWorkerMemory is the least heap a worker is useful with.
const minWorkerMemory = 384 << 20

// maxWorkers bounds the default number of workers. A deployment serves one
// team, whose queries rarely overlap more than this, and fewer workers
// leave each query more memory.
const maxWorkers = 4

// DefaultWorkers is how many workers suit the given memory and processors.
// There are at least two, so one slow query never blocks the team.
func DefaultWorkers(memory int64, processors int) int {
	return max(2, min(maxWorkers, processors, int(memory/minWorkerMemory)))
}

// New starts a pool. It returns once every worker is ready.
func New(ctx context.Context, options Options) (*Pool, error) {
	p := &Pool{
		options: options,
		idle:    make(chan *process, options.Workers),
		alive:   map[*process]struct{}{},
	}
	p.closing, p.close = context.WithCancel(context.Background())
	started := make(chan error, options.Workers)
	for range options.Workers {
		go func() {
			w, err := p.start(ctx)
			if err == nil {
				p.idle <- w
			}
			started <- err
		}()
	}
	var failed error
	for range options.Workers {
		failed = errors.Join(failed, <-started)
	}
	if failed != nil {
		p.Close()
		return nil, failed
	}
	return p, nil
}

// Workers is the number of queries the pool runs at once.
func (p *Pool) Workers() int { return p.options.Workers }

// Restarts is how many workers ended and were replaced.
func (p *Pool) Restarts() int64 { return p.restarts.Load() }

// Close ends the workers and the queries they run.
func (p *Pool) Close() {
	p.mu.Lock()
	p.close()
	for w := range p.alive {
		w.kill()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

// Run runs a query on the next idle worker.
func (p *Pool) Run(ctx context.Context, request query.Request) query.Response {
	for attempt := 0; ; attempt++ {
		var w *process
		select {
		case w = <-p.idle:
		case <-ctx.Done():
			return query.Fail(query.Canceled)
		case <-p.closing.Done():
			return query.Fail(query.Canceled)
		}
		select {
		case <-w.ended:
			// It died while idle, as under memory pressure, which is not
			// this query's doing.
			p.retire(w)
			continue
		default:
		}
		memory := p.grant()
		response, usable := p.run(ctx, w, request, memory)
		if !usable {
			p.retire(w)
		} else if w.heap > p.least() {
			// The next query may be granted less than this one left
			// behind. A new process starts in milliseconds.
			p.replaceWorker(w)
		} else {
			p.idle <- w
		}
		p.mu.Lock()
		p.granted -= memory
		p.running--
		p.mu.Unlock()
		if w.unstarted && attempt <= p.options.Workers {
			// It died while idle, but that showed only now.
			continue
		}
		if response.Outcome == query.Memory && memory < p.most() {
			response.Message = "query needs more memory than is free while other queries run; try again, or filter earlier"
		}
		return response
	}
}

// least is the memory every query is granted however busy the pool is, and
// most is what one is granted while the others are idle.
func (p *Pool) least() int64 { return p.options.Memory / int64(2*p.options.Workers) }
func (p *Pool) most() int64 {
	return max(p.options.Memory/2, p.options.Memory/int64(p.options.Workers))
}

// grant shares out memory: a query gets up to most, as long as the least
// remains for each worker that could still start one. The queries running
// at once therefore never exceed the pool's memory together.
func (p *Pool) grant() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running++
	reserved := int64(p.options.Workers-p.running) * p.least()
	memory := max(p.least(), min(p.most(), p.options.Memory-p.granted-reserved))
	p.granted += memory
	return memory
}

// retire ends w because of the query it ran and starts another.
func (p *Pool) retire(w *process) {
	p.restarts.Add(1)
	p.replaceWorker(w)
}

func (p *Pool) replaceWorker(w *process) {
	w.kill()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing.Err() != nil {
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.replace()
	}()
}

// run sends w the request and waits for the reply. It reports false when
// the process ended or must be ended.
func (p *Pool) run(ctx context.Context, w *process, request query.Request, memory int64) (query.Response, bool) {
	id := p.lastID.Add(1)
	started := false
	if err := w.send(message{ID: id, Run: &request, Memory: memory}); err != nil {
		w.unstarted = true
		w.kill()
		return p.crashed(w), false
	}
	timer := time.NewTimer(request.Limit() + grace)
	defer timer.Stop()
	done, canceled := ctx.Done(), false
	for {
		select {
		case r, ok := <-w.replies:
			if !ok {
				w.unstarted = !started
				return p.crashed(w), false
			}
			if r.ID != id {
				continue
			}
			if r.Started {
				started = true
				continue
			}
			w.heap = r.Heap
			if canceled {
				return query.Fail(query.Canceled), true
			}
			return r.Response, true
		case <-done:
			done, canceled = nil, true
			w.send(message{ID: id, Cancel: true})
			timer.Reset(grace)
		case <-timer.C:
			p.options.Logger.Warn("ended a query that did not stop at its limit", "canceled", canceled)
			if canceled {
				return query.Fail(query.Canceled), false
			}
			if request.Validate {
				return query.Response{Outcome: query.OK}, false
			}
			return query.Fail(query.Timeout), false
		}
	}
}

// crashed explains why w ended from what it wrote to its standard error.
func (p *Pool) crashed(w *process) query.Response {
	<-w.ended
	reason := w.stderr.reason()
	// The runtime can also fault on the memory it did not get.
	outOfMemory := strings.HasPrefix(reason, "SIGSEGV") && strings.Contains(reason, "\nruntime.") || strings.Contains(reason, "out of memory") || strings.Contains(reason, "cannot allocate memory") ||
		// So a program with cgo, as the desktop application is, puts it.
		strings.Contains(reason, "pthread_create failed") ||
		// Only the kernel's OOM killer, or an operator, sends SIGKILL here.
		reason == "" && w.state == "signal: killed"
	outcome := query.Failed
	if outOfMemory {
		outcome = query.Memory
	}
	if w.unstarted {
		p.options.Logger.Warn("an idle query worker ended", "state", w.state, "reason", reason)
		return query.Fail(outcome)
	}
	p.options.Logger.Warn("a query ended its worker process", "outcome", outcome, "state", w.state, "reason", reason)
	return query.Fail(outcome)
}

// replace starts a worker in place of one that ended.
func (p *Pool) replace() {
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, maxRestartDelay) {
		w, err := p.start(p.closing)
		if err == nil {
			p.idle <- w
			return
		}
		if p.closing.Err() != nil {
			return
		}
		p.options.Logger.Error("could not restart a query worker", "error", err)
		select {
		case <-time.After(delay):
		case <-p.closing.Done():
			return
		}
	}
}

// process is a running worker.
type process struct {
	cmd     *exec.Cmd
	mu      sync.Mutex // guards writes to in
	in      io.WriteCloser
	replies chan reply
	stderr  *firstBytes
	// ended closes when the process has ended, after state is set.
	ended chan struct{}
	state string
	// heap is the memory it held after its last query.
	heap int64
	// unstarted says it ended before it took up its last query.
	unstarted bool
}

func (p *Pool) start(ctx context.Context) (*process, error) {
	cmd := exec.Command(p.options.Command[0], p.options.Command[1:]...)
	// The server's environment holds the access key, so little is passed on.
	cmd.Env = append([]string{
		// The first lines say why a process died; the stacks can be huge.
		"GOTRACEBACK=none",
	}, p.options.Env...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	w := &process{cmd: cmd, in: in, replies: make(chan reply, 1), stderr: &firstBytes{}, ended: make(chan struct{})}
	cmd.Stderr = w.stderr
	p.mu.Lock()
	if p.closing.Err() != nil {
		p.mu.Unlock()
		return nil, p.closing.Err()
	}
	if err := cmd.Start(); err != nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("start query worker: %w", err)
	}
	p.alive[w] = struct{}{}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.wg.Done()
		r := bufio.NewReaderSize(out, 64<<10)
		for {
			got, err := readReply(r)
			if err != nil {
				break
			}
			w.replies <- got
		}
		// Whatever ended the replies, the process is of no more use.
		cmd.Process.Kill()
		cmd.Wait()
		w.state = cmd.ProcessState.String()
		p.mu.Lock()
		delete(p.alive, w)
		p.mu.Unlock()
		close(w.ended)
		close(w.replies)
	}()
	if err := w.send(message{Setup: &setup{Segments: p.options.Segments}}); err != nil {
		w.kill()
		return nil, fmt.Errorf("set up query worker: %w", err)
	}
	timer := time.NewTimer(startLimit)
	defer timer.Stop()
	select {
	case r, ok := <-w.replies:
		if ok && r.Error == "" {
			return w, nil
		}
		w.kill()
		if ok {
			return nil, fmt.Errorf("set up query worker: %s", r.Error)
		}
		return nil, fmt.Errorf("query worker ended at start: %s %s", w.state, w.stderr.reason())
	case <-timer.C:
		w.kill()
		return nil, errors.New("query worker took too long to start")
	case <-ctx.Done():
		w.kill()
		return nil, ctx.Err()
	}
}

func (w *process) send(m message) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.in.Write(append(line, '\n'))
	return err
}

func (w *process) kill() { w.cmd.Process.Kill() }

// firstBytes keeps the start of what is written to it.
type firstBytes struct {
	mu   sync.Mutex
	data []byte
}

func (f *firstBytes) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if room := 4096 - len(f.data); room > 0 {
		f.data = append(f.data, b[:min(room, len(b))]...)
	}
	return len(b), nil
}

// reason is the line that says why a Go process died, or all there is.
func (f *firstBytes) reason() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for line := range bytes.Lines(f.data) {
		if text := string(bytes.TrimSpace(line)); strings.HasPrefix(text, "fatal error:") || strings.HasPrefix(text, "panic:") || strings.HasPrefix(text, "unexpected fault") {
			return text
		}
	}
	text := strings.TrimSpace(string(f.data))
	return text[:min(len(text), 300)]
}

// Command is the command line that starts this binary as a worker.
func Command() ([]string, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{path, "worker"}, nil
}
