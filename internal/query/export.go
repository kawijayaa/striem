package query

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kawijayaa/striem/internal/engine"
	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

// Export says where a result goes, and as what.
type Export struct {
	// Path is an existing file, whose content is replaced.
	Path string `json:"path"`
	// Format is "csv" or "json".
	Format string `json:"format"`
}

// export runs a query and writes every row of its result to a file.
func (r *Runner) export(ctx context.Context, request Request, options engine.Options) Response {
	file, err := os.OpenFile(request.Export.Path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return failure(err, false)
	}
	defer file.Close()
	w := bufio.NewWriterSize(file, 256<<10)
	rows := 0
	options.Stream = func(t *table.Table) (func([]any) error, error) {
		write, err := rowWriter(w, t, request.Export.Format)
		return func(row []any) error {
			rows++
			return write(row)
		}, err
	}
	if _, err := engine.Run(ctx, r.Tables, request.Query, options); err != nil {
		return failure(err, false)
	}
	if request.Export.Format == "json" {
		if rows > 0 {
			w.WriteByte('\n')
		}
		w.WriteString("]\n")
	}
	if err := w.Flush(); err != nil {
		return failure(err, false)
	}
	if err := file.Close(); err != nil {
		return failure(err, false)
	}
	return Response{Outcome: OK, Rows: rows}
}

// rowWriter writes what precedes t's rows and returns what writes each. w
// keeps the first error it meets.
func rowWriter(w *bufio.Writer, t *table.Table, format string) (func([]any) error, error) {
	var b []byte
	switch format {
	case "csv":
		for k, c := range t.Columns {
			if k > 0 {
				b = append(b, ',')
			}
			b = appendCSV(b, c.Name)
		}
		_, err := w.Write(append(b, '\n'))
		return func(row []any) error {
			b = b[:0]
			for k, cell := range row {
				if k > 0 {
					b = append(b, ',')
				}
				b = appendCSV(b, csvText(cell))
			}
			if len(b) == 0 {
				// Readers skip empty lines, and this is a row.
				b = append(b, `""`...)
			}
			_, err := w.Write(append(b, '\n'))
			return err
		}, err
	case "json":
		names := make([][]byte, len(t.Columns))
		for k, c := range t.Columns {
			names[k] = append(value.AppendQuoted(nil, c.Name), ':')
		}
		first := true
		return func(row []any) error {
			b = append(b[:0], ",\n{"...)
			if first {
				b, first = append(b[:0], "\n{"...), false
			}
			for k, cell := range row {
				if k > 0 {
					b = append(b, ',')
				}
				b = append(b, names[k]...)
				b = value.AppendJSON(b, cell)
			}
			_, err := w.Write(append(b, '}'))
			return err
		}, w.WriteByte('[')
	}
	return nil, fmt.Errorf("unknown export format %q", format)
}

// csvText is a value as a CSV field: text as it is, nothing for null, and
// JSON for bags and arrays.
func csvText(cell any) string {
	switch v := cell.(type) {
	case nil:
		return ""
	case string:
		return v
	case value.DatetimeValue:
		return value.FormatDatetime(v)
	case value.TimespanValue:
		return value.FormatTimespan(v)
	case float64:
		return value.FormatReal(v)
	}
	return string(value.AppendJSON(nil, cell))
}

func appendCSV(b []byte, field string) []byte {
	if !strings.ContainsAny(field, ",\"\r\n") && strings.TrimSpace(field) == field {
		return append(b, field...)
	}
	b = append(b, '"')
	b = append(b, strings.ReplaceAll(field, `"`, `""`)...)
	return append(b, '"')
}
