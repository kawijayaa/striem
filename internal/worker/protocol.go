// Package worker runs queries in child processes. A query that exhausts its
// memory or stack, or that does not stop at its deadline, then costs only
// its own process: the server, the other queries and the progress live on.
//
// The server starts its own binary again for each worker and talks to it
// over the standard streams. A worker runs one query at a time. It is told
// where the segments are and nothing else, so the flag, the answers and the
// access key are never in a process that evaluates queries.
package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/query"
)

// message goes from the server to a worker, one JSON object per line. The
// first has Setup; later ones have Run, or Cancel to stop the query with
// that ID.
type message struct {
	Setup *setup         `json:"setup,omitempty"`
	ID    uint64         `json:"id,omitempty"`
	Run   *query.Request `json:"run,omitempty"`
	// Memory is what the query's heap may take.
	Memory int64 `json:"memory,omitempty"`
	Cancel bool  `json:"cancel,omitempty"`
}

type setup struct {
	Segments []deploy.Segment `json:"segments"`
}

// reply goes from a worker to the server: a JSON line, then Size bytes of
// the encoded result. The reply to setup has ID 0.
type reply struct {
	// Started says the worker took up the query, before it runs it.
	Started bool   `json:"started,omitempty"`
	ID      uint64 `json:"id"`
	Size    int    `json:"size"`
	Error   string `json:"error,omitempty"`
	// Heap is the memory the process holds after the query.
	Heap     int64          `json:"heap,omitempty"`
	Response query.Response `json:"response"`
}

func writeReply(w *bufio.Writer, r reply) error {
	r.Size = len(r.Response.Body)
	header, err := json.Marshal(r)
	if err != nil {
		return err
	}
	w.Write(header)
	w.WriteByte('\n')
	w.Write(r.Response.Body)
	return w.Flush()
}

func readReply(r *bufio.Reader) (reply, error) {
	var out reply
	header, err := r.ReadBytes('\n')
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(header, &out); err != nil {
		return out, err
	}
	if out.Size < 0 || out.Size > 2*query.MaxResultBytes {
		return out, fmt.Errorf("result of %d bytes", out.Size)
	}
	out.Response.Body = make([]byte, out.Size)
	_, err = io.ReadFull(r, out.Response.Body)
	return out, err
}
