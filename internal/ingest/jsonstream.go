package ingest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/kawijayaa/striem/internal/value"
)

// jsonStream splits JSON input into records: an array of objects, one
// object per line, or objects written one after another. A record may span
// lines. It tracks brackets and strings only; consume checks the rest.
//
// A record whose brackets or strings do not match has no certain end. In
// line-based input reading resumes at the next line that can start a
// record; a damaged array has no such place and always fails.
type jsonStream struct {
	in    *importer
	buf   []byte // unconsumed input
	start int    // where the current record starts in buf
	pos   int    // the next byte to scan
	state streamState
	// after is the state that follows a skipped line.
	after streamState

	begun, array, closed bool
	separated            bool // no comma is due before the next element

	stack    []byte // the closing brackets due
	previous byte   // the last structural character, or 'v' in a scalar
	inString bool
	escaped  bool

	line, startLine     int
	indent, startIndent int
}

type streamState uint8

const (
	streamIdle   streamState = iota // between records
	streamRecord                    // in an object, array or string
	streamToken                     // in another scalar of an array
	streamSkip                      // discarding the rest of a line
	streamSeek                      // after damage: at the start of a line
)

func decodeJSON(input io.Reader, in *importer) error {
	reader := bufio.NewReaderSize(input, 1<<16)
	if prefix, _ := reader.Peek(3); bytes.Equal(prefix, []byte{0xEF, 0xBB, 0xBF}) {
		reader.Discard(3)
	}
	s := &jsonStream{in: in, line: 1, separated: true}
	for {
		fragment, readErr := reader.ReadSlice('\n')
		if s.start > 0 {
			s.buf = s.buf[:copy(s.buf, s.buf[s.start:])]
			s.pos -= s.start
			s.start = 0
		}
		s.buf = append(s.buf, fragment...)
		if err := s.scan(); err != nil {
			return err
		}
		switch {
		case readErr == nil || errors.Is(readErr, bufio.ErrBufferFull):
		case errors.Is(readErr, io.EOF):
			return s.finish()
		default:
			return fmt.Errorf("read record %d: %w", s.in.records+1, readErr)
		}
	}
}

// finish handles the end of input.
func (s *jsonStream) finish() error {
	for s.state == streamRecord {
		if err := s.broken("the file ends inside this record"); err != nil {
			return err
		}
		if err := s.scan(); err != nil {
			return err
		}
	}
	if s.array && !s.closed {
		return s.arrayDamage(s.line, "the file ends inside the array")
	}
	return nil
}

func (s *jsonStream) arrayDamage(line int, reason string) error {
	return fmt.Errorf("JSON array damaged at record %d (line %d): %s; repair the file, or convert it to one object per line", s.in.records+1, line, reason)
}

func (s *jsonStream) scan() error {
	for s.pos < len(s.buf) {
		var err error
		switch s.state {
		case streamIdle:
			err = s.idle(s.buf[s.pos])
		case streamRecord:
			err = s.record()
		case streamToken:
			switch s.buf[s.pos] {
			case ',', ']', ' ', '\t', '\r', '\n':
				err = s.complete()
			default:
				s.pos++
			}
		case streamSkip:
			if n := bytes.IndexByte(s.buf[s.pos:], '\n'); n < 0 {
				s.pos = len(s.buf)
			} else {
				s.pos += n + 1
				s.newline()
				s.state = s.after
			}
		case streamSeek:
			err = s.seek(s.buf[s.pos])
		}
		if err != nil {
			return err
		}
	}
	if s.state != streamRecord && s.state != streamToken {
		s.start = s.pos
	} else if len(s.buf)-s.start > MaxRecordSize {
		if err := s.broken(fmt.Sprintf("it exceeds the %d MiB limit", MaxRecordSize>>20)); err != nil {
			return err
		}
		return s.scan() // the lines after the one it starts on
	}
	return nil
}

func (s *jsonStream) newline() {
	s.line++
	s.indent = 0
}

func (s *jsonStream) idle(c byte) error {
	switch {
	case c == '\n':
		s.newline()
		s.pos++
		return nil
	case c == ' ' || c == '\t' || c == '\r':
		s.indent++
		s.pos++
		return nil
	case !s.begun && c == '[':
		s.begun, s.array = true, true
		s.pos++
		return nil
	case s.closed:
		return fmt.Errorf("unexpected data after the JSON array on line %d (use one array, or one JSON object per line)", s.line)
	}
	s.begun = true
	if s.array {
		switch {
		case c == ']' && (!s.separated || s.in.records == 0):
			s.closed = true
			s.pos++
			return nil
		case c == ',' && !s.separated:
			s.separated = true
			s.pos++
			return nil
		case !s.separated || c == ',' || c == ']':
			return s.arrayDamage(s.line, "a comma is missing or misplaced")
		}
	}
	s.begin()
	switch {
	case c == '{', s.array && (c == '[' || c == '"'):
		s.state = streamRecord
	case s.array:
		s.state = streamToken
	default:
		s.in.records++
		s.state, s.after = streamSkip, streamIdle
		return s.in.invalid(s.startLine, 1, errNotObject)
	}
	return nil
}

func (s *jsonStream) begin() {
	s.start, s.startLine, s.startIndent = s.pos, s.line, s.indent
	s.stack, s.previous = s.stack[:0], ','
	s.inString, s.escaped = false, false
}

// record scans within a record until it ends or the input does.
func (s *jsonStream) record() error {
	buf := s.buf
	for i := s.pos; i < len(buf); i++ {
		c := buf[i]
		if s.inString {
			switch {
			case s.escaped:
				s.escaped = false
			case c == '\\':
				s.escaped = true
			case c == '"':
				s.inString = false
				if len(s.stack) == 0 {
					s.pos = i + 1
					return s.complete()
				}
			}
			if c == '\n' {
				if !s.array {
					return s.broken("a string is not closed on its line")
				}
				s.newline()
			}
			continue
		}
		switch c {
		case ' ', '\t', '\r':
		case '\n':
			s.newline()
		case '{', '[', '"':
			switch s.previous {
			case ':', ',', '{', '[':
			default:
				return s.broken("a comma or closing bracket is missing")
			}
			s.previous = c
			if c == '"' {
				s.inString = true
				continue
			}
			if len(s.stack) > value.MaxDepth {
				return s.broken("it is nested too deeply")
			}
			s.stack = append(s.stack, c+2) // '}' or ']'
		case '}', ']':
			if len(s.stack) == 0 || s.stack[len(s.stack)-1] != c {
				return s.broken(fmt.Sprintf("unexpected %q", c))
			}
			s.stack = s.stack[:len(s.stack)-1]
			s.previous = c
			if len(s.stack) == 0 {
				s.pos = i + 1
				return s.complete()
			}
		case ':', ',':
			s.previous = c
		default:
			s.previous = 'v'
		}
	}
	s.pos = len(buf)
	return nil
}

// complete passes on the record that ends at pos.
func (s *jsonStream) complete() error {
	raw := s.buf[s.start:s.pos]
	s.start = s.pos
	s.state, s.separated = streamIdle, false
	return s.in.record(raw, s.startLine)
}

// broken handles a record that has no certain end: it is dropped, and
// scanning resumes on the line after the one it starts on.
func (s *jsonStream) broken(reason string) error {
	if s.array {
		return s.arrayDamage(s.startLine, reason)
	}
	s.in.records++
	if err := s.in.invalid(s.startLine, 1, errors.New(reason)); err != nil {
		return err
	}
	s.line, s.indent = s.startLine, 0
	s.pos, s.state, s.after = s.start, streamSkip, streamSeek
	return nil
}

// seek looks for the next record after a broken one: an object that starts
// a line and is not indented further than the broken one was. Deeper lines
// are the rest of the broken record.
func (s *jsonStream) seek(c byte) error {
	switch {
	case c == '\n':
		s.newline()
		s.pos++
	case c == ' ' || c == '\t' || c == '\r':
		s.indent++
		s.pos++
	case c == '{' && s.indent <= s.startIndent:
		s.state = streamIdle
	default:
		s.state = streamSkip
		if s.indent <= s.startIndent && c != '}' && c != ']' {
			s.in.records++
			return s.in.invalid(s.line, 1, errNotObject)
		}
	}
	return nil
}
