package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// castagnoli is CRC-32C, which processors compute in hardware.
var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// FileMeta is a segment file's size and CRC-32C.
type FileMeta struct {
	Size int64  `json:"size"`
	CRC  uint32 `json:"crc"`
}

// sumFile is a file being written, and the checksum of what was.
type sumFile struct {
	f    *os.File
	name string
	meta FileMeta
}

func createFile(dir, name string) (*sumFile, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return nil, err
	}
	return &sumFile{f: f, name: name}, nil
}

func (s *sumFile) Write(p []byte) (int, error) {
	n, err := s.f.Write(p)
	s.meta.CRC = crc32.Update(s.meta.CRC, castagnoli, p[:n])
	s.meta.Size += int64(n)
	return n, err
}

// finish makes the file durable and closes it.
func (s *sumFile) finish() error {
	err := s.f.Sync()
	if closeErr := s.f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// writeFile writes a whole file durably.
func writeFile(dir, name string, data []byte) (FileMeta, error) {
	s, err := createFile(dir, name)
	if err != nil {
		return FileMeta{}, err
	}
	_, err = s.Write(data)
	if finishErr := s.finish(); err == nil {
		err = finishErr
	}
	return s.meta, err
}

// SyncDir makes a directory's entries durable. File systems that cannot
// sync directories are left to their own ordering.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	d.Sync()
	return nil
}

// metaFile is meta.json: the metadata and its own checksum.
type metaFile struct {
	CRC  uint32          `json:"crc"`
	Meta json.RawMessage `json:"meta"`
}

func writeMeta(dir string, meta Meta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	data, err := json.Marshal(metaFile{CRC: crc32.Checksum(raw, castagnoli), Meta: raw})
	if err != nil {
		return err
	}
	_, err = writeFile(dir, "meta.json", data)
	return err
}

func readMeta(dir string) (Meta, error) {
	var meta Meta
	data, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return meta, err
	}
	var file metaFile
	if err := json.Unmarshal(data, &file); err != nil {
		return meta, fmt.Errorf("read segment metadata: %w", err)
	}
	if file.Meta == nil {
		return meta, errors.New("the segment is from an older version")
	}
	if crc32.Checksum(file.Meta, castagnoli) != file.CRC {
		return meta, errors.New("segment metadata does not match its checksum")
	}
	if err := json.Unmarshal(file.Meta, &meta); err != nil {
		return meta, fmt.Errorf("read segment metadata: %w", err)
	}
	if meta.Version != FormatVersion {
		return meta, fmt.Errorf("segment format %d is not %d", meta.Version, FormatVersion)
	}
	return meta, nil
}

// openFile maps a segment file, checking its size.
func (s *Segment) openFile(dir, name string) ([]byte, error) {
	want, ok := s.Meta.Files[name]
	if !ok {
		return nil, fmt.Errorf("segment metadata does not list %s", name)
	}
	data, err := mapFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	s.mapped = append(s.mapped, data)
	if int64(len(data)) != want.Size {
		return nil, fmt.Errorf("segment file %s has %d bytes, expected %d", name, len(data), want.Size)
	}
	return data, nil
}

// verifyReaders is how many files Verify reads at once.
const verifyReaders = 4

// Verify reads a segment's files in full and checks their checksums.
func Verify(dir string) error {
	meta, err := readMeta(dir)
	if err != nil {
		return err
	}
	names := make(chan string)
	errs := make(chan error, verifyReaders)
	var readers sync.WaitGroup
	for range verifyReaders {
		readers.Go(func() {
			var first error
			buf := make([]byte, 1<<18)
			for name := range names {
				if first == nil {
					first = verifyFile(dir, name, meta.Files[name], buf)
				}
			}
			errs <- first
		})
	}
	for name := range meta.Files {
		names <- name
	}
	close(names)
	readers.Wait()
	close(errs)
	for e := range errs {
		if err == nil {
			err = e
		}
	}
	return err
}

func verifyFile(dir, name string, want FileMeta, buf []byte) error {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer f.Close()
	var got FileMeta
	for {
		n, err := f.Read(buf)
		got.CRC = crc32.Update(got.CRC, castagnoli, buf[:n])
		got.Size += int64(n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read segment file %s: %w", name, err)
		}
	}
	if got != want {
		return fmt.Errorf("segment file %s does not match its checksum", name)
	}
	return nil
}
