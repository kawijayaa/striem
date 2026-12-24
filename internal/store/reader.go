package store

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"unsafe"

	"github.com/kawijayaa/striem/internal/value"
)

// Segment is an open, read-only segment.
type Segment struct {
	Meta    Meta
	times   []byte
	columns []*StoredColumn
	terms   *termIndex
	mapped  [][]byte
}

// StoredColumn is one column of a segment.
type StoredColumn struct {
	Meta ColumnMeta
	Type value.Type
	off  []byte
	dat  []byte
	rows int
	seg  *Segment
}

// Segment returns the segment holding the column.
func (c *StoredColumn) Segment() *Segment { return c.seg }

// Open maps a complete segment, checking its metadata and file sizes but
// not their contents, as Verify does.
func Open(dir string) (_ *Segment, err error) {
	meta, err := readMeta(dir)
	if err != nil {
		return nil, err
	}
	s := &Segment{Meta: meta}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	if s.times, err = s.openFile(dir, "time.bin"); err != nil {
		return nil, err
	}
	if len(s.times) != meta.Rows*8 {
		return nil, fmt.Errorf("segment time column has %d bytes, expected %d", len(s.times), meta.Rows*8)
	}
	for i, cm := range meta.Columns {
		c := &StoredColumn{Meta: cm, Type: cm.Type(), rows: meta.Rows, seg: s}
		if c.off, err = s.openFile(dir, "c"+strconv.Itoa(i)+".off"); err != nil {
			return nil, err
		}
		if c.dat, err = s.openFile(dir, "c"+strconv.Itoa(i)+".dat"); err != nil {
			return nil, err
		}
		if len(c.off) != (meta.Rows+1)*4 {
			return nil, fmt.Errorf("segment column %q offsets are truncated", cm.Name)
		}
		if last := binary.LittleEndian.Uint32(c.off[len(c.off)-4:]); int(last) != len(c.dat) {
			return nil, fmt.Errorf("segment column %q data is truncated", cm.Name)
		}
		s.columns = append(s.columns, c)
	}
	if s.terms, err = openTermIndex(s, dir); err != nil {
		return nil, err
	}
	return s, nil
}

// Close unmaps the segment's files. Nothing read from it may be used any
// more, apart from Meta. A process that queries segments keeps them for its
// lifetime instead, as values point into the mappings.
func (s *Segment) Close() {
	for _, data := range s.mapped {
		unmapFile(data)
	}
	s.mapped = nil
}

// MayHaveTerms reports whether the block holding row could contain every
// term hash; false means no row of the block does.
func (s *Segment) MayHaveTerms(row int, hashes []uint64) bool {
	return len(hashes) == 0 || s.terms.mayHave(row, hashes)
}

// Rows is the segment's row count.
func (s *Segment) Rows() int { return s.Meta.Rows }

// Columns lists the stored columns.
func (s *Segment) Columns() []*StoredColumn { return s.columns }

// Time returns row i's time in ticks.
func (s *Segment) Time(i int) int64 {
	return int64(binary.LittleEndian.Uint64(s.times[i*8:]))
}

// TimeVector reads the time column as datetimes.
type TimeVector struct{ S *Segment }

func (t TimeVector) Len() int      { return t.S.Meta.Rows }
func (t TimeVector) Get(i int) any { return value.DatetimeValue(t.S.Time(i)) }

// Raw returns row i's encoded value. It points into the mapping.
func (c *StoredColumn) Raw(i int) []byte {
	start := binary.LittleEndian.Uint32(c.off[i*4:])
	end := binary.LittleEndian.Uint32(c.off[i*4+4:])
	if start > end || int(end) > len(c.dat) {
		return nil
	}
	return c.dat[start:end]
}

func (c *StoredColumn) Len() int { return c.rows }

// Get decodes row i as the column's type. Strings point into the mapping
// rather than being copied.
func (c *StoredColumn) Get(i int) any {
	return c.GetAs(i, c.Type)
}

// GetAs decodes row i as type t.
func (c *StoredColumn) GetAs(i int, t value.Type) any {
	raw := c.Raw(i)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == tagString {
		s := unsafeString(raw[1:])
		if t == value.String || t == value.Dynamic || t == value.Guid {
			return s
		}
		return value.Convert(s, t)
	}
	if raw[0] == tagLong && (t == value.Long || t == value.Dynamic) {
		n, _ := binary.Varint(raw[1:])
		return n
	}
	if raw[0] == tagReal && (t == value.Real || t == value.Dynamic) && len(raw) >= 9 {
		return math.Float64frombits(binary.LittleEndian.Uint64(raw[1:]))
	}
	v, err := Decode(raw, t)
	if err != nil {
		return nil
	}
	return v
}

// JSONPayload returns row i's raw JSON when it holds an object or array.
func (c *StoredColumn) JSONPayload(i int) []byte {
	raw := c.Raw(i)
	if len(raw) == 0 || raw[0] != tagJSON {
		return nil
	}
	return raw[1:]
}

// StringPayload returns row i's string bytes when it holds a string.
func (c *StoredColumn) StringPayload(i int) ([]byte, bool) {
	raw := c.Raw(i)
	if len(raw) == 0 || raw[0] != tagString {
		return nil, false
	}
	return raw[1:], true
}

// unsafeString views b as a string without copying; b must not change.
func unsafeString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(&b[0], len(b))
}
