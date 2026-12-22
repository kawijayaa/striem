package ingest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"sort"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/evtx"
)

// The layout of an EVTX file: a header block, then 64 KiB chunks, each a
// 512-byte header followed by records. The evtx package parses records but
// says nothing of the ones it cannot reach, so the chunks are checked here
// first and handed to it with the damaged records taken out.
const (
	evtxHeaderBlock  = 4096
	evtxRecordHeader = evtx.EVTX_EVENT_RECORD_SIZE
	// evtxMinRecord is a record header and the size repeated at the end.
	evtxMinRecord = evtxRecordHeader + 4
	// evtxChunkRecords bounds the records of a chunk.
	evtxChunkRecords = evtx.EVTX_CHUNK_SIZE / evtxMinRecord
)

// decodeEVTX parses an EVTX file. Chunks are read at offsets, so a stream
// is first copied to a temporary file in dir.
func decodeEVTX(input io.Reader, dir string, in *importer) error {
	temporary, err := os.CreateTemp(dir, ".evtx-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	size, err := io.Copy(temporary, input)
	if err != nil {
		return err
	}
	header := make([]byte, 128)
	if _, err := temporary.ReadAt(header, 0); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	first, used := int64(evtxHeaderBlock), 0
	var next uint64 // the record ID after the last, if known
	if string(header[:8]) == evtx.EVTX_HEADER_MAGIC {
		if major := binary.LittleEndian.Uint16(header[38:]); major != 3 {
			return fmt.Errorf("unsupported EVTX version %d", major)
		}
		next = binary.LittleEndian.Uint64(header[24:])
		used = int(binary.LittleEndian.Uint16(header[42:]))
		if n := int64(binary.LittleEndian.Uint16(header[40:])); n >= 128 {
			first = n
		}
	} else {
		// Without a header the file is EVTX only if its first chunk is.
		magic := make([]byte, 8)
		temporary.ReadAt(magic, first)
		if string(magic) != evtx.EVTX_CHUNK_HEADER_MAGIC {
			return errors.New("not an EVTX file")
		}
		if err := in.damaged("EVTX file header", 1, errors.New("damaged")); err != nil {
			return err
		}
	}
	d := &evtxDecoder{in: in}
	number := 0
	for offset := first; offset < size; offset += evtx.EVTX_CHUNK_SIZE {
		buf := make([]byte, evtx.EVTX_CHUNK_SIZE)
		n, err := temporary.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if err := d.chunk(buf, number, n < len(buf), number < used); err != nil {
			return err
		}
		number++
	}
	if number < used {
		if err := in.damaged("EVTX file", used-number, fmt.Errorf("it is cut off: %d of its %d chunks are missing", used-number, used)); err != nil {
			return err
		}
		d.chunks += used - number
		d.assumed += used - number
	}
	d.settle(next)
	return nil
}

type evtxDecoder struct {
	in *importer
	// lastID is the last record read before a run of chunks with unknown
	// losses, since is how many were read in the run, and assumed how
	// many the run was counted as losing.
	lastID  uint64
	since   int
	chunks  int
	assumed int
}

// settle ends a run of chunks with unknown losses: next, the first record
// ID after it, tells how many records there were. Zero means none follow.
func (d *evtxDecoder) settle(next uint64) {
	if d.chunks > 0 && d.lastID > 0 && next > d.lastID {
		if missing := next - d.lastID - 1; missing <= uint64(d.chunks*evtxChunkRecords) {
			if lost := int(missing) - d.since; lost > d.assumed {
				d.in.lost += lost - d.assumed
			}
		}
	}
	d.chunks, d.since, d.assumed = 0, 0, 0
}

// evtxEntry is a record of a chunk, or a damaged stretch.
type evtxEntry struct {
	offset, size int
	id           uint64
	good         bool
}

// chunk reads one chunk. cut marks a chunk the file ends in, and used one
// within the count the file header gives.
func (d *evtxDecoder) chunk(buf []byte, number int, cut, used bool) error {
	u32 := func(at int) int { return int(binary.LittleEndian.Uint32(buf[at:])) }
	u64 := func(at int) uint64 { return binary.LittleEndian.Uint64(buf[at:]) }
	magic := string(buf[:8]) == evtx.EVTX_CHUNK_HEADER_MAGIC
	sum := crc32.NewIEEE()
	sum.Write(buf[:120])
	sum.Write(buf[128:512])
	// Other tools may write files without checksums.
	header := magic && (u32(124) == 0 || uint32(u32(124)) == sum.Sum32())
	firstNumber, lastNumber := u64(8), u64(16)
	if header && (lastNumber == ^uint64(0) || lastNumber < firstNumber) {
		// An empty chunk; what follows are remains of a cleared log.
		return nil
	}
	var reasons []string
	end, expected := len(buf), 0
	if header {
		if free := u32(48); free >= 512 && free <= len(buf) {
			end = free
		}
		if n := lastNumber - firstNumber + 1; n <= evtxChunkRecords {
			expected = int(n)
		}
		if s := u32(52); s != 0 && uint32(s) != crc32.ChecksumIEEE(buf[512:end]) {
			reasons = append(reasons, "its records do not match their checksum")
		}
	}
	entries := evtxWalk(buf, end, header)
	if !magic && !used && len(entries) == 0 {
		return nil // preallocated space
	}
	if !header {
		reasons = append(reasons, "its header is damaged")
	}
	if cut {
		reasons = append(reasons, "the file ends inside it")
	}
	events := evtxParse(buf, entries)
	good := 0
	var first, last uint64
	for _, e := range entries {
		if e.good {
			if good++; first == 0 {
				first = e.id
			}
			last = e.id
		}
	}
	// Losses are known within the range the header gives, or else between
	// the records read.
	lost := expected - good
	if !header {
		lost = 0
		if good > 0 {
			lost = int(last-first) + 1 - good
		}
	}
	if lost = max(lost, 0); lost > 0 {
		reasons = append(reasons, fmt.Sprintf("%d of its records cannot be read", lost))
	}
	if first > 0 && header {
		d.settle(first)
	}
	if len(reasons) > 0 {
		counted := max(lost, 1)
		where := fmt.Sprintf("EVTX chunk %d (after record %d)", number+1, d.in.records)
		if err := d.in.damaged(where, counted, errors.New(joinReasons(reasons))); err != nil {
			return err
		}
		if !header {
			d.chunks++
			d.since += good
			d.assumed += counted
		}
	}
	if d.chunks == 0 {
		// A sound header names the last record even if it was lost.
		if header {
			last = u64(32)
		}
		d.lastID = max(d.lastID, last)
	}
	for _, event := range events {
		if err := d.event(event); err != nil {
			return err
		}
	}
	return nil
}

func joinReasons(reasons []string) string {
	text := "damaged: "
	for k, r := range reasons {
		if k > 0 {
			text += ", "
		}
		text += r
	}
	return text
}

func (d *evtxDecoder) event(record any) error {
	dict, ok := record.(*ordereddict.Dict)
	var event any
	if ok {
		event, ok = dict.Get("Event")
	}
	if !ok {
		d.in.records++
		return d.in.invalid(0, 1, errors.New("no Event value"))
	}
	flattenEventID(event)
	encoded, err := json.Marshal(map[string]any{"Event": event})
	if err != nil {
		d.in.records++
		return d.in.invalid(0, 1, err)
	}
	return d.in.record(encoded, 0)
}

// evtxWalk finds the records of a chunk that end before end. Each follows
// the one before and repeats its size at its end, so records after a
// damaged one are found again. With bounded set, the records fill the
// chunk up to end; otherwise what follows the last record is unknown.
func evtxWalk(buf []byte, end int, bounded bool) []evtxEntry {
	var entries []evtxEntry
	previous := uint64(0)
	read := func(at int, reach uint64) (evtxEntry, bool) {
		if at+evtxMinRecord > end || string(buf[at:at+4]) != evtx.EVTX_EVENT_RECORD_MAGIC {
			return evtxEntry{}, false
		}
		size := int(binary.LittleEndian.Uint32(buf[at+4:]))
		id := binary.LittleEndian.Uint64(buf[at+8:])
		if size < evtxMinRecord || size > end-at || int(binary.LittleEndian.Uint32(buf[at+size-4:])) != size {
			return evtxEntry{}, false
		}
		if previous > 0 && (id <= previous || id-previous > reach) {
			return evtxEntry{}, false
		}
		return evtxEntry{offset: at, size: size, id: id, good: true}, true
	}
	for at := 512; at < end; {
		entry, ok := read(at, 1)
		if !ok {
			next := at + evtxMinRecord
			for ; next < end; next++ {
				if entry, ok = read(next, evtxChunkRecords); ok {
					break
				}
			}
			if !ok && !bounded {
				break
			}
			gap := evtxEntry{offset: at, size: min(next, end) - at}
			if ok && previous > 0 && entry.id == previous+2 && int(binary.LittleEndian.Uint32(buf[next-4:])) == gap.size &&
				bytes.HasPrefix(buf[at+evtxRecordHeader:], []byte{0x0f, 1, 1, 0}) {
				// Only the record's own header is damaged: rebuild it.
				gap.id, gap.good = previous+1, true
				evtxPatch(buf, gap)
			}
			if gap.size >= evtxMinRecord {
				entries = append(entries, gap)
			}
			if !ok {
				break
			}
		}
		entries = append(entries, entry)
		previous = entry.id
		at = entry.offset + entry.size
	}
	return entries
}

// evtxPatch writes a record header for e.
func evtxPatch(buf []byte, e evtxEntry) {
	copy(buf[e.offset:], evtx.EVTX_EVENT_RECORD_MAGIC)
	binary.LittleEndian.PutUint32(buf[e.offset+4:], uint32(e.size))
	binary.LittleEndian.PutUint64(buf[e.offset+8:], e.id)
}

// evtxParse parses the good entries of a chunk, marking those that turn
// out unreadable, and returns their events in order.
func evtxParse(buf []byte, entries []evtxEntry) []any {
	for {
		evtxDropDependents(buf, entries)
		for _, e := range entries {
			if !e.good {
				// An empty record in its place keeps the chain whole.
				evtxPatch(buf, e)
				buf[e.offset+evtxRecordHeader] = 0
			}
		}
		if records, ok := evtxRecords(buf, len(entries)); ok {
			var events []any
			for k := range entries {
				if k >= len(records) {
					entries[k].good = false
				} else if entries[k].good {
					events = append(events, records[k].Event)
				}
			}
			return events
		}
		// The parser panics on some record: the last of the shortest
		// prefix it fails on.
		bad := sort.Search(len(entries), func(k int) bool {
			_, ok := evtxRecords(buf, k+1)
			return !ok
		})
		if bad == len(entries) || !entries[bad].good {
			for k := range entries {
				entries[k].good = false
			}
			return nil
		}
		entries[bad].good = false
	}
}

// evtxDropDependents marks the records that use a template defined in a
// damaged one. Without its definition the parser would read them wrongly.
func evtxDropDependents(buf []byte, entries []evtxEntry) {
	for changed := true; changed; {
		changed = false
		for _, gap := range entries {
			if gap.good {
				continue
			}
			for k, e := range entries {
				if !e.good || e.offset < gap.offset {
					continue
				}
				body := buf[e.offset+evtxRecordHeader : e.offset+e.size]
				for at := 0; at+10 <= len(body); at++ {
					n := bytes.Index(body[at:], []byte{0x0c, 0x01})
					if n < 0 || at+n+10 > len(body) {
						break
					}
					at += n
					if definition := int(binary.LittleEndian.Uint32(body[at+6:])); definition >= gap.offset && definition < gap.offset+gap.size {
						entries[k].good, changed = false, true
						break
					}
				}
			}
		}
	}
}

// evtxRecords parses the first n records of a chunk, or reports false if
// the parser fails.
func evtxRecords(buf []byte, n int) (records []*evtx.EventRecord, ok bool) {
	defer func() {
		if recover() != nil {
			records, ok = nil, false
		}
	}()
	if n == 0 {
		return nil, true
	}
	chunk := &evtx.Chunk{Header: evtx.ChunkHeader{FirstEventRecNumber: 1, LastEventRecNumber: uint64(n)}, Fd: bytes.NewReader(buf)}
	records, err := chunk.Parse(0)
	return records, err == nil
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
