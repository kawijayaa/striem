// Package store keeps ingested datasets as memory-mapped column segments.
//
// A segment is a directory holding meta.json, time.bin (one little-endian
// int64 tick count per row) and, per column, c<N>.off (n+1 little-endian
// uint32 offsets) and c<N>.dat (the encoded values). A value is a tag byte
// followed by its payload; an empty value is null.
package store

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync"

	"github.com/kawijayaa/striem/internal/value"
)

// Value tags.
const (
	tagFalse  = 1
	tagTrue   = 2
	tagLong   = 3
	tagReal   = 4
	tagString = 5
	tagJSON   = 6
)

// FormatVersion changes whenever the segment layout does, so cached
// segments from older builds are rebuilt.
const FormatVersion = 7

// MaxColumns bounds the columns of one dataset. Further keys are kept in
// the overflow column, so a hostile file cannot exhaust file descriptors.
const MaxColumns = 512

// OverflowColumn holds keys past MaxColumns as one bag. Like other
// internal columns its name starts with a NUL, which ingest never lets a
// record's own keys do.
const OverflowColumn = "\x00Overflow"

// ColumnMeta describes one stored column.
type ColumnMeta struct {
	Name string `json:"name"`
	// Counts of each tag, indexed by tag.
	Tags [7]int64 `json:"tags"`
}

// Type infers the column's KQL type from the tags it holds.
func (c ColumnMeta) Type() value.Type {
	bools := c.Tags[tagFalse] + c.Tags[tagTrue]
	longs, reals, strings, objects := c.Tags[tagLong], c.Tags[tagReal], c.Tags[tagString], c.Tags[tagJSON]
	kinds := 0
	for _, n := range []int64{bools, longs + reals, strings, objects} {
		if n > 0 {
			kinds++
		}
	}
	switch {
	case kinds == 0:
		return value.String
	case kinds > 1 || objects > 0:
		return value.Dynamic
	case bools > 0:
		return value.Bool
	case reals > 0:
		return value.Real
	case longs > 0:
		return value.Long
	}
	return value.String
}

// Meta is a segment's metadata, kept in meta.json.
type Meta struct {
	Version int `json:"version"`
	Rows    int `json:"rows"`
	// Skipped counts records left out for their timestamps, and Invalid
	// malformed or damaged ones.
	Skipped int          `json:"skipped"`
	Invalid int          `json:"invalid"`
	MinTime int64        `json:"minTime"`
	MaxTime int64        `json:"maxTime"`
	Columns []ColumnMeta `json:"columns"`
	// Files lists every file but meta.json.
	Files map[string]FileMeta `json:"files"`
}

// Writer builds a segment.
type Writer struct {
	// Invalid is recorded in the metadata.
	Invalid int
	dir     string
	rows    int
	minTime int64
	maxTime int64
	time    *bufio.Writer
	timeF   *sumFile
	columns []*columnWriter
	byName  map[string]int
	scratch []byte
	terms   *termWriter
}

type columnWriter struct {
	meta   ColumnMeta
	offF   *sumFile
	datF   *sumFile
	off    *bufio.Writer
	dat    *bufio.Writer
	size   uint64
	rows   int // offsets written after the first
	tmpBuf [8]byte
}

// NewWriter starts a segment in dir, which must not exist yet.
func NewWriter(dir string) (*Writer, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	f, err := createFile(dir, "time.bin")
	if err != nil {
		return nil, err
	}
	terms, err := newTermWriter(dir)
	if err != nil {
		f.f.Close()
		return nil, err
	}
	return &Writer{dir: dir, timeF: f, time: bufio.NewWriterSize(f, 1<<16), byName: map[string]int{}, minTime: math.MaxInt64, maxTime: math.MinInt64, terms: terms}, nil
}

// Row is one record being written: its time and its column values, each
// already encoded with Encode.
type Row struct {
	Time   int64
	Fields []Field
}

// Field is a column name and its encoded value.
type Field struct {
	Name    string
	Encoded []byte
}

// Append writes one row.
func (w *Writer) Append(row Row) error {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(row.Time))
	if _, err := w.time.Write(b[:]); err != nil {
		return err
	}
	w.minTime = min(w.minTime, row.Time)
	w.maxTime = max(w.maxTime, row.Time)
	var overflow value.Bag
	for _, field := range row.Fields {
		if _, ok := w.byName[field.Name]; !ok && len(w.columns) >= MaxColumns-1 && field.Name != OverflowColumn {
			if overflow == nil {
				overflow = value.Bag{}
			}
			// A repeated key keeps its first value, as columns do.
			if _, seen := overflow[field.Name]; !seen {
				overflow[field.Name], _ = Decode(field.Encoded, value.Dynamic)
			}
			continue
		}
		if err := w.put(field.Name, field.Encoded); err != nil {
			return err
		}
	}
	if overflow != nil {
		w.scratch = EncodeJSONValue(w.scratch[:0], overflow)
		if err := w.put(OverflowColumn, w.scratch); err != nil {
			return err
		}
	}
	w.rows++
	if w.rows%TermBlockRows == 0 {
		return w.terms.flush()
	}
	return nil
}

// put writes the row's value of column name, adding the column if needed.
func (w *Writer) put(name string, encoded []byte) error {
	index, ok := w.byName[name]
	if !ok {
		var err error
		if index, err = w.addColumn(name); err != nil {
			return err
		}
	}
	if err := w.columns[index].write(w.rows, encoded); err != nil {
		return fmt.Errorf("column %q: %w", name, err)
	}
	w.terms.add(index, name, encoded)
	return nil
}

func (w *Writer) addColumn(name string) (int, error) {
	n := len(w.columns)
	off, err := createFile(w.dir, "c"+strconv.Itoa(n)+".off")
	if err != nil {
		return 0, err
	}
	dat, err := createFile(w.dir, "c"+strconv.Itoa(n)+".dat")
	if err != nil {
		off.f.Close()
		return 0, err
	}
	c := &columnWriter{meta: ColumnMeta{Name: name}, offF: off, datF: dat, off: bufio.NewWriterSize(off, 1<<14), dat: bufio.NewWriterSize(dat, 1<<15)}
	if err := c.writeOffset(); err != nil {
		return 0, err
	}
	w.columns = append(w.columns, c)
	w.byName[name] = n
	return n, nil
}

var errColumnTooLarge = errors.New("column data exceeds 4 GiB")

func (c *columnWriter) writeOffset() error {
	if c.size > math.MaxUint32 {
		return errColumnTooLarge
	}
	binary.LittleEndian.PutUint32(c.tmpBuf[:4], uint32(c.size))
	_, err := c.off.Write(c.tmpBuf[:4])
	return err
}

// write stores encoded at row, padding earlier rows with nulls. A key
// repeated within one record keeps its first value.
func (c *columnWriter) write(row int, encoded []byte) error {
	if c.rows > row {
		return nil
	}
	for c.rows < row {
		if err := c.writeOffset(); err != nil {
			return err
		}
		c.rows++
	}
	if len(encoded) > 0 {
		c.meta.Tags[encoded[0]]++
	}
	if _, err := c.dat.Write(encoded); err != nil {
		return err
	}
	c.size += uint64(len(encoded))
	c.rows++
	return c.writeOffset()
}

// Close finishes the segment and makes it durable, writing meta.json last,
// so a segment with meta.json is complete.
func (w *Writer) Close(skipped int) (Meta, error) {
	meta := Meta{Version: FormatVersion, Rows: w.rows, Skipped: skipped, Invalid: w.Invalid, MinTime: w.minTime, MaxTime: w.maxTime, Files: map[string]FileMeta{}}
	if w.rows == 0 {
		meta.MinTime, meta.MaxTime = 0, 0
	}
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	keep(w.time.Flush())
	if w.rows%TermBlockRows != 0 {
		keep(w.terms.flush())
	}
	keep(w.terms.out.Flush())
	files := []*sumFile{w.timeF, w.terms.file}
	for _, c := range w.columns {
		for c.rows < w.rows {
			keep(c.writeOffset())
			c.rows++
		}
		keep(c.off.Flush())
		keep(c.dat.Flush())
		files = append(files, c.offF, c.datF)
		meta.Columns = append(meta.Columns, c.meta)
	}
	keep(finishAll(files))
	if firstErr != nil {
		return meta, firstErr
	}
	for _, f := range files {
		meta.Files[f.name] = f.meta
	}
	index, err := writeFile(w.dir, "terms.idx", w.terms.index)
	if err != nil {
		return meta, err
	}
	meta.Files["terms.idx"] = index
	if err := writeMeta(w.dir, meta); err != nil {
		return meta, err
	}
	return meta, SyncDir(w.dir)
}

// finishAll syncs and closes files, several at once, since each sync may
// wait for the disk.
func finishAll(files []*sumFile) error {
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 16)
	for k, f := range files {
		slots <- struct{}{}
		wg.Go(func() {
			errs[k] = f.finish()
			<-slots
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Abort closes the writer's files without finishing the segment.
func (w *Writer) Abort() {
	w.timeF.f.Close()
	w.terms.file.f.Close()
	for _, c := range w.columns {
		c.offF.f.Close()
		c.datF.f.Close()
	}
}

// EncodeScalar encodes a decoded scalar or dynamic value.
func EncodeJSONValue(b []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return b
	case bool:
		if x {
			return append(b, tagTrue)
		}
		return append(b, tagFalse)
	case int64:
		b = append(b, tagLong)
		return binary.AppendVarint(b, x)
	case float64:
		b = append(b, tagReal)
		return binary.LittleEndian.AppendUint64(b, math.Float64bits(x))
	case string:
		b = append(b, tagString)
		return append(b, x...)
	}
	b = append(b, tagJSON)
	return value.AppendJSON(b, v)
}

// EncodeRawJSON encodes a JSON object or array without decoding it.
func EncodeRawJSON(b []byte, raw []byte) []byte {
	b = append(b, tagJSON)
	return append(b, raw...)
}

// Decode reads an encoded value as type t.
func Decode(encoded []byte, t value.Type) (any, error) {
	if len(encoded) == 0 {
		return nil, nil
	}
	payload := encoded[1:]
	var v any
	switch encoded[0] {
	case tagFalse:
		v = false
	case tagTrue:
		v = true
	case tagLong:
		n, _ := binary.Varint(payload)
		v = n
	case tagReal:
		if len(payload) < 8 {
			return nil, errors.New("truncated real")
		}
		v = math.Float64frombits(binary.LittleEndian.Uint64(payload))
	case tagString:
		v = string(payload)
	case tagJSON:
		parsed, err := value.ParseJSON(payload)
		if err != nil {
			return nil, err
		}
		v = parsed
	default:
		return nil, errors.New("unknown value tag")
	}
	if t == value.Dynamic {
		return v, nil
	}
	return value.FromDynamic(v, t), nil
}
