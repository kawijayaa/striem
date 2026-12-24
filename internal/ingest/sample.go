package ingest

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/kawijayaa/striem/internal/value"
)

// SampledRecord is a record read by Sample.
type SampledRecord struct {
	// Names are the record's keys in order.
	Names  []string
	Values value.Bag
}

// Sampled is the start of a file.
type Sampled struct {
	// Format is the file's, told by its content if it was auto.
	Format  string
	Records []SampledRecord
	// Invalid counts the records left out under SkipInvalidRecords.
	Invalid int
}

// errEnough ends an import that has the records it wants.
var errEnough = errors.New("enough records")

// Sample reads the first limit records of file, as an import would. With an
// error it returns those before it.
func Sample(ctx context.Context, file File, mapping Mapping, limit int) (Sampled, error) {
	if mapping.MaxInputBytes <= 0 {
		mapping.MaxInputBytes = DefaultMaxInputBytes
	}
	_, format, closer, err := openFile(file, mapping)
	if err != nil {
		return Sampled{Format: file.Format}, err
	}
	closer()
	sampled := Sampled{Format: format}
	dir, err := os.MkdirTemp("", "striem-sample-")
	if err != nil {
		return sampled, err
	}
	defer os.RemoveAll(dir)
	in := &importer{skip: mapping.SkipInvalidRecords, consume: func(index int, raw []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(raw) > MaxRecordSize {
			return errInvalid{errors.New("the record is too large")}
		}
		record := SampledRecord{Values: value.Bag{}}
		isObject, err := value.ObjectFields(raw, func(key string, rawValue []byte) error {
			if _, repeated := record.Values[key]; repeated {
				return nil
			}
			v, err := value.ParseJSON(rawValue)
			if err != nil {
				return err
			}
			record.Names = append(record.Names, key)
			record.Values[key] = expandEmbedded(v, 0)
			return nil
		})
		if err != nil {
			return errInvalid{explainJSON(raw, err)}
		}
		if !isObject {
			return errInvalid{errNotObject}
		}
		sampled.Records = append(sampled.Records, record)
		if len(sampled.Records) >= limit {
			return errEnough
		}
		return nil
	}}
	err = decodeFile(file, mapping, dir, in)
	if errors.Is(err, errEnough) {
		err = nil
	}
	sampled.Invalid = in.lost
	return sampled, err
}

// Times reads the timestamps of records by mapping, with an error for each
// that an import would refuse.
func Times(records []SampledRecord, mapping Mapping) ([]value.DatetimeValue, []error) {
	times, failed := make([]value.DatetimeValue, len(records)), make([]error, len(records))
	keys := splitPath(mapping.TimestampPath)
	var years yearTracker
	for i, record := range records {
		v, found := lookup(record.Values, nil, keys)
		ticks, err := parseTimestamp(v, found, mapping, &years)
		times[i], failed[i] = value.DatetimeValue(ticks), err
	}
	return times, failed
}

// Head returns up to n bytes of file, unpacked and as UTF-8.
func Head(file File, n int) ([]byte, error) {
	reader, _, closer, err := openFile(file, Mapping{MaxInputBytes: DefaultMaxInputBytes})
	if err != nil {
		return nil, err
	}
	defer closer()
	return io.ReadAll(io.LimitReader(reader, int64(n)))
}
