package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"sync"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/query"
)

// maxStack ends runaway recursion long before Go's default of 1 GB would.
const maxStack = 128 << 20

// skipHeapLimit is set under the race detector, whose shadow memory would
// count against the limit.
var skipHeapLimit bool

// Serve is the worker process: it runs the queries read from in and writes
// their results to out, until in closes.
func Serve(in io.Reader, out io.Writer) error {
	preferOOMKill()
	debug.SetMaxStack(maxStack)
	decoder := json.NewDecoder(in)
	w := bufio.NewWriterSize(out, 64<<10)
	var first message
	if err := decoder.Decode(&first); err != nil || first.Setup == nil {
		return err
	}
	tables, err := deploy.OpenCatalog(first.Setup.Segments)
	if err != nil {
		return writeReply(w, reply{Error: err.Error()})
	}
	runner := query.NewRunner(tables, 0)
	if err := writeReply(w, reply{}); err != nil {
		return err
	}

	// Messages are read while a query runs, so it can be canceled, and so
	// the process ends with the server even in the middle of a query.
	var mu sync.Mutex
	var running uint64
	cancel := func() {}
	queries := make(chan message)
	go func() {
		for {
			var m message
			if err := decoder.Decode(&m); err != nil {
				os.Exit(0)
			}
			if m.Cancel {
				mu.Lock()
				if m.ID == running {
					cancel()
				}
				mu.Unlock()
				continue
			}
			queries <- m
		}
	}()
	for m := range queries {
		if m.Run == nil {
			continue
		}
		if err := writeReply(w, reply{ID: m.ID, Started: true}); err != nil {
			return err
		}
		ctx, stop := context.WithCancel(context.Background())
		mu.Lock()
		running, cancel = m.ID, stop
		mu.Unlock()
		// The collector aims for the granted memory. The budget the engine
		// counts is an estimate, so it is set below that, and the limit
		// that ends the process above it.
		debug.SetMemoryLimit(m.Memory)
		runner.MaxBytes = m.Memory * 4 / 5
		if !skipHeapLimit {
			limitHeap(m.Memory*5/4 + 48<<20)
		}
		response := runner.Run(ctx, *m.Run)
		stop()
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		if err := writeReply(w, reply{ID: m.ID, Heap: int64(memory.HeapSys), Response: response}); err != nil {
			return err
		}
	}
	return nil
}
