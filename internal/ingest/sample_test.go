package ingest

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/kawijayaa/striem/internal/value"
)

func textFile(text string) File {
	return File{Name: "a", Format: FormatAuto, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }}
}

func TestSample(t *testing.T) {
	const text = `{"b":"{\"x\":1}","a":1}` + "\n" + `{"a":2}` + "\n{broken\n" + `{"a":3}`
	sampled, err := Sample(t.Context(), textFile(text), Mapping{}, 2)
	if err != nil || sampled.Format != FormatJSON || len(sampled.Records) != 2 {
		t.Fatalf("%+v, %v", sampled, err)
	}
	first := sampled.Records[0]
	if strings.Join(first.Names, " ") != "b a" {
		t.Errorf("names %q", first.Names)
	}
	if _, ok := first.Values["b"].(value.Bag); !ok {
		t.Errorf("JSON in a string stays %T", first.Values["b"])
	}
	// Records before a damaged one are kept with the error.
	sampled, err = Sample(t.Context(), textFile(text), Mapping{}, 9)
	if err == nil || len(sampled.Records) != 2 {
		t.Errorf("%d records, %v", len(sampled.Records), err)
	}
	sampled, err = Sample(t.Context(), textFile(text), Mapping{SkipInvalidRecords: true}, 9)
	if err != nil || len(sampled.Records) != 3 || sampled.Invalid != 1 {
		t.Errorf("%d records, %d invalid, %v", len(sampled.Records), sampled.Invalid, err)
	}
}

func TestTimes(t *testing.T) {
	sampled, err := Sample(t.Context(), textFile(`{"t":{"at":"2024-01-01T00:00:00Z"}}`+`{"t":{}}`), Mapping{}, 9)
	if err != nil {
		t.Fatal(err)
	}
	times, failed := Times(sampled.Records, Mapping{TimestampPath: "t.at"})
	if failed[0] != nil || value.FormatDatetime(times[0]) != "2024-01-01T00:00:00Z" || failed[1] == nil {
		t.Errorf("%v %v", times, failed)
	}
}

// A file refused for its first bytes is closed once, without a panic.
func TestUnknownContent(t *testing.T) {
	closed := 0
	file := textFile("")
	file.Open = func() (io.ReadCloser, error) {
		return closeFunc{strings.NewReader("\x00\x01\x02"), func() error { closed++; return nil }}, nil
	}
	if _, err := ImportFiles(t.Context(), []File{file}, Mapping{}, t.TempDir()); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("error %v", err)
	}
	if closed != 1 {
		t.Errorf("closed %d times", closed)
	}
}

type closeFunc struct {
	io.Reader
	close func() error
}

func (c closeFunc) Close() error { return c.close() }
