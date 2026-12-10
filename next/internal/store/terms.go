package store

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"strconv"

	"github.com/kawijayaa/striem/next/internal/value"
)

// The term index holds, for each block of TermBlockRows rows, a Bloom
// filter of the terms in the block's values and column names. A block
// whose filter lacks a term the query needs is skipped without reading
// its rows. terms.bin holds the filters; terms.idx holds each block's
// offset and size as two little-endian uint64s.

// TermBlockRows is how many rows share one filter.
const TermBlockRows = 4096

// termProbes is how many bits each term sets.
const termProbes = 4

type termWriter struct {
	file    *os.File
	out     *bufio.Writer
	index   []byte
	offset  uint64
	terms   map[uint64]struct{}
	hashes  []uint64
	scratch []byte
	seen    []bool // columns whose names the block holds
}

func newTermWriter(dir string) (*termWriter, error) {
	f, err := os.Create(filepath.Join(dir, "terms.bin"))
	if err != nil {
		return nil, err
	}
	return &termWriter{file: f, out: bufio.NewWriterSize(f, 1<<16), terms: map[uint64]struct{}{}}, nil
}

// add records the terms of one encoded value of column c named name.
func (t *termWriter) add(c int, name string, encoded []byte) {
	if len(encoded) == 0 {
		return
	}
	for len(t.seen) <= c {
		t.seen = append(t.seen, false)
	}
	t.hashes = t.hashes[:0]
	if !t.seen[c] {
		t.seen[c] = true
		t.hashes = value.AppendTextTerms(t.hashes, []byte(name))
	}
	t.hashes, t.scratch = appendEncodedTerms(t.hashes, t.scratch, encoded)
	for _, h := range t.hashes {
		t.terms[h] = struct{}{}
	}
}

func appendEncodedTerms(dst []uint64, scratch []byte, encoded []byte) ([]uint64, []byte) {
	payload := encoded[1:]
	switch encoded[0] {
	case tagString:
		return value.AppendTextTerms(dst, payload), scratch
	case tagJSON:
		return value.AppendJSONTerms(dst, payload, scratch)
	case tagLong:
		n, _ := binary.Varint(payload)
		scratch = strconv.AppendInt(scratch[:0], n, 10)
		return value.AppendTextTerms(dst, scratch), scratch
	case tagReal:
		if len(payload) >= 8 {
			f := math.Float64frombits(binary.LittleEndian.Uint64(payload))
			scratch = append(scratch[:0], value.FormatReal(f)...)
			return value.AppendTextTerms(dst, scratch), scratch
		}
	case tagTrue:
		return append(dst, value.TermHash([]byte("true"))), scratch
	case tagFalse:
		return append(dst, value.TermHash([]byte("false"))), scratch
	}
	return dst, scratch
}

// flush writes the filter of the finished block.
func (t *termWriter) flush() error {
	n := len(t.terms)
	size := uint64(1) << max(12, bits.Len(uint(n*10)))
	filter := make([]byte, size/8)
	for h := range t.terms {
		setTerm(filter, size, h)
	}
	if _, err := t.out.Write(filter); err != nil {
		return err
	}
	t.index = binary.LittleEndian.AppendUint64(t.index, t.offset)
	t.index = binary.LittleEndian.AppendUint64(t.index, uint64(len(filter)))
	t.offset += uint64(len(filter))
	clear(t.terms)
	clear(t.seen)
	return nil
}

func probe(h uint64, j int, size uint64) uint64 {
	return (h + uint64(j)*(h>>32|1)) & (size - 1)
}

func setTerm(filter []byte, size, h uint64) {
	for j := 0; j < termProbes; j++ {
		b := probe(h, j, size)
		filter[b/8] |= 1 << (b % 8)
	}
}

func (t *termWriter) close(dir string) error {
	if err := t.out.Flush(); err != nil {
		t.file.Close()
		return err
	}
	if err := t.file.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "terms.idx"), t.index, 0o640)
}

func (t *termWriter) abort() { t.file.Close() }

// termIndex reads the filters of a segment.
type termIndex struct {
	data  []byte
	index []byte
}

func openTermIndex(dir string, rows int) (*termIndex, error) {
	index, err := os.ReadFile(filepath.Join(dir, "terms.idx"))
	if err != nil {
		return nil, err
	}
	blocks := (rows + TermBlockRows - 1) / TermBlockRows
	if len(index) != blocks*16 {
		return nil, fmt.Errorf("term index has %d bytes, want %d", len(index), blocks*16)
	}
	data, err := mapFile(filepath.Join(dir, "terms.bin"))
	if err != nil {
		return nil, err
	}
	for b := 0; b < blocks; b++ {
		offset := binary.LittleEndian.Uint64(index[b*16:])
		size := binary.LittleEndian.Uint64(index[b*16+8:])
		if size == 0 || size&(size-1) != 0 || offset+size > uint64(len(data)) || offset+size < offset {
			return nil, fmt.Errorf("term index block %d is damaged", b)
		}
	}
	return &termIndex{data: data, index: index}, nil
}

// mayHave reports whether the block holding row could contain every term.
func (t *termIndex) mayHave(row int, hashes []uint64) bool {
	b := row / TermBlockRows
	offset := binary.LittleEndian.Uint64(t.index[b*16:])
	n := binary.LittleEndian.Uint64(t.index[b*16+8:])
	filter := t.data[offset : offset+n]
	size := n * 8
	for _, h := range hashes {
		for j := 0; j < termProbes; j++ {
			bit := probe(h, j, size)
			if filter[bit/8]&(1<<(bit%8)) == 0 {
				return false
			}
		}
	}
	return true
}
