package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/evtx"
)

// decodeEVTX parses an EVTX file. The parser needs to seek, so a stream is
// first copied to a temporary file in dir's parent.
func decodeEVTX(ctx context.Context, input io.Reader, maxInputBytes int64, dir string, consume func(int, []byte) error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("decode EVTX input: %v", recovered)
		}
	}()
	temporary, err := os.CreateTemp(dir, ".evtx-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	if _, err := io.Copy(temporary, input); err != nil {
		return err
	}
	chunks, err := evtx.GetChunks(temporary)
	if err != nil {
		return fmt.Errorf("decode EVTX header: %w", err)
	}
	count := 0
	for _, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if chunk.Header.LastEventRecNumber < chunk.Header.FirstEventRecNumber ||
			chunk.Header.LastEventRecNumber-chunk.Header.FirstEventRecNumber >= evtx.EVTX_CHUNK_SIZE/evtx.EVTX_EVENT_RECORD_SIZE {
			return fmt.Errorf("decode EVTX chunk at offset %d: invalid record range", chunk.Offset)
		}
		records, err := chunk.Parse(0)
		if err != nil {
			return fmt.Errorf("decode EVTX chunk at offset %d: %w", chunk.Offset, err)
		}
		for _, record := range records {
			dict, ok := record.Event.(*ordereddict.Dict)
			if !ok {
				return fmt.Errorf("decode EVTX record %d: unexpected payload", count+1)
			}
			event, ok := dict.Get("Event")
			if !ok {
				return fmt.Errorf("decode EVTX record %d: no Event value", count+1)
			}
			encoded, err := json.Marshal(map[string]any{"Event": event})
			if err != nil {
				return fmt.Errorf("encode EVTX record %d: %w", count+1, err)
			}
			count++
			if err := consume(count, encoded); err != nil {
				return err
			}
		}
	}
	return nil
}
