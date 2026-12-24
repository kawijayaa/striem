package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// decodeRecords reads the records of an array inside a JSON object, such as
// CloudTrail's {"Records": [...]}. The input may hold several such objects,
// one after another. The rest of each object is left out.
func decodeRecords(input io.Reader, in *importer, path string) error {
	r := &recordsReader{json: json.NewDecoder(input), in: in, path: path}
	keys := splitPath(path)
	for {
		token, err := r.json.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return r.damaged(err)
		}
		found, err := r.walk(token, keys)
		if err == nil && !found {
			in.records++
			err = in.damaged(fmt.Sprintf("JSON object ending at byte %d", r.json.InputOffset()), 1, fmt.Errorf("no array at %q", path))
		}
		if err != nil {
			return err
		}
	}
}

type recordsReader struct {
	json *json.Decoder
	in   *importer
	path string
}

// damaged reports JSON that does not parse; nothing after it can be read.
func (r *recordsReader) damaged(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = errors.New("the file ends inside the JSON object")
	}
	return fmt.Errorf("JSON damaged after record %d, at byte %d: %w", r.in.records, r.json.InputOffset(), err)
}

// walk reads the value that token starts, passing on the array at keys. It
// reports whether there was one; null counts as an empty array.
func (r *recordsReader) walk(token json.Token, keys []string) (bool, error) {
	if len(keys) == 0 {
		if token == nil {
			return true, nil
		}
		if token != json.Delim('[') {
			return false, r.skip(token)
		}
		for r.json.More() {
			var raw json.RawMessage
			if err := r.json.Decode(&raw); err != nil {
				return true, r.damaged(err)
			}
			if err := r.in.record(raw, 0); err != nil {
				return true, err
			}
		}
		if _, err := r.json.Token(); err != nil {
			return true, r.damaged(err)
		}
		return true, nil
	}
	if token != json.Delim('{') {
		return false, r.skip(token)
	}
	found := false
	for r.json.More() {
		key, err := r.json.Token()
		if err != nil {
			return found, r.damaged(err)
		}
		inner, err := r.json.Token()
		if err != nil {
			return found, r.damaged(err)
		}
		if key == keys[0] && !found {
			found, err = r.walk(inner, keys[1:])
		} else {
			err = r.skip(inner)
		}
		if err != nil {
			return found, err
		}
	}
	if _, err := r.json.Token(); err != nil {
		return found, r.damaged(err)
	}
	return found, nil
}

// skip reads past the rest of the value that token starts.
func (r *recordsReader) skip(token json.Token) error {
	depth := 0
	for {
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
		var err error
		if token, err = r.json.Token(); err != nil {
			return r.damaged(err)
		}
	}
}

// sniff tells the format of a file whose name does not.
func sniff(head []byte) (string, error) {
	text := strings.TrimLeft(string(head), " \t\r\n")
	directive, _, _ := strings.Cut(text, "\n")
	directive = strings.ToLower(directive)
	switch {
	case strings.HasPrefix(directive, "#separator "):
		return FormatZeek, nil
	case strings.HasPrefix(directive, "#version:"), strings.HasPrefix(directive, "#software:"), strings.HasPrefix(directive, "#fields:"):
		return FormatW3C, nil
	case strings.HasPrefix(text, "ElfFile\x00"):
		return FormatEVTX, nil
	case strings.Contains(text, "\x00"):
		return "", errors.New("the file is neither text nor EVTX; convert it, or set format on the dataset")
	case strings.HasPrefix(text, "{"):
		return FormatJSON, nil
	case strings.HasPrefix(text, "["):
		// An array of objects, rather than a log line such as [Mon Jan 1 ...
		if rest := strings.TrimLeft(text[1:], " \t\r\n"); rest == "" || strings.ContainsAny(rest[:1], `{["]`) {
			return FormatJSON, nil
		}
	}
	return FormatText, nil
}
