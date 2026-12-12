package ingest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/evtx"
)

// decodeEVTX parses an EVTX file. The parser needs to seek, so a stream is
// first copied to a temporary file in dir's parent.
func decodeEVTX(input io.Reader, dir string, consume func(int, []byte) error) (err error) {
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
			flattenEventID(event)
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

// flattenEventID makes System.EventID the number, as Windows tools show
// it, so where Event.System.EventID == 4624 works. The parser gives it as
// {"Value": 4624} or {"Qualifiers": 16384, "Value": 4624}; qualifiers move
// to System.EventIDQualifiers.
func flattenEventID(event any) {
	e, ok := event.(*ordereddict.Dict)
	if !ok {
		return
	}
	system, ok := e.Get("System")
	if !ok {
		return
	}
	sys, ok := system.(*ordereddict.Dict)
	if !ok {
		return
	}
	id, ok := sys.Get("EventID")
	if !ok {
		return
	}
	inner, ok := id.(*ordereddict.Dict)
	if !ok {
		return
	}
	v, ok := inner.Get("Value")
	if !ok {
		return
	}
	sys.Set("EventID", v)
	if q, ok := inner.Get("Qualifiers"); ok {
		sys.Set("EventIDQualifiers", q)
	}
}
