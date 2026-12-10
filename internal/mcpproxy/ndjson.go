package mcpproxy

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// MaxLineBytes is the largest newline-delimited JSON line the proxy will read or
// write by default. A longer line is a protocol error rather than something
// to buffer. [WithMaxLineBytes] overrides it for one [Encoder] or [Decoder].
const MaxLineBytes = 8 << 20

// readBufferSize is the buffered reader a [Decoder] starts with. It grows no
// further: a line longer than the buffer is assembled by reading it in
// pieces, up to the decoder's line cap.
const readBufferSize = 64 << 10

// ErrLineTooLong is returned for a JSON line longer than the line cap, by
// [Decoder.Decode] and [Decoder.ReadLine] when reading one and by
// [Encoder.Encode] when asked to write one.
var ErrLineTooLong = errors.New("proto: JSON line exceeds the maximum line length")

// FramingOption configures the newline-delimited JSON framing of an
// [Encoder], a [Decoder] or a [ControlConn].
type FramingOption func(*framing)

type framing struct {
	maxLine int
}

func newFraming(opts []FramingOption) framing {
	f := framing{maxLine: MaxLineBytes}

	for _, opt := range opts {
		opt(&f)
	}

	return f
}

// WithMaxLineBytes caps one JSON line at n bytes, not counting the
// terminating newline. It defaults to [MaxLineBytes]; a non-positive n
// removes the cap.
func WithMaxLineBytes(n int) FramingOption {
	return func(f *framing) {
		f.maxLine = n
	}
}

// Encoder writes newline-delimited JSON. It is safe for concurrent use, so
// several goroutines can write to one stream without interleaving lines.
type Encoder struct {
	mu      sync.Mutex
	w       io.Writer
	maxLine int
}

// NewEncoder returns an encoder writing to w.
func NewEncoder(w io.Writer, opts ...FramingOption) *Encoder {
	return &Encoder{w: w, maxLine: newFraming(opts).maxLine}
}

// Encode marshals v and writes it as one line. A message that would exceed
// the line cap is rejected with [ErrLineTooLong] rather than written, so the
// peer never has to fail on it.
func (e *Encoder) Encode(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal message: %w", err)
	}

	if e.maxLine > 0 && len(data) > e.maxLine {
		return fmt.Errorf("%w: %d bytes, cap is %d", ErrLineTooLong, len(data), e.maxLine)
	}

	data = append(data, '\n')

	e.mu.Lock()
	defer e.mu.Unlock()

	if _, err := e.w.Write(data); err != nil {
		return fmt.Errorf("write message: %w", err)
	}

	return nil
}

// Decoder reads newline-delimited JSON. It is not safe for concurrent use;
// one goroutine owns the read side of a stream.
type Decoder struct {
	r       *bufio.Reader
	maxLine int
}

// NewDecoder returns a decoder reading from r.
func NewDecoder(r io.Reader, opts ...FramingOption) *Decoder {
	return &Decoder{
		r:       bufio.NewReaderSize(r, readBufferSize),
		maxLine: newFraming(opts).maxLine,
	}
}

// Read reads raw bytes from the same buffered stream the decoder frames
// lines from. It is how a caller switches from lines to opaque bytes without
// losing what the decoder has already buffered, which is what the daemon
// does when it bridges a stream to a local Unix socket.
func (d *Decoder) Read(p []byte) (int, error) {
	// Deliberately unwrapped: io.Copy compares the read error against
	// io.EOF by identity, so a wrapped one would read as a failure.
	return d.r.Read(p)
}

// ReadLine returns the next non-empty line without its terminator. It
// returns io.EOF at the end of the stream.
func (d *Decoder) ReadLine() ([]byte, error) {
	for {
		line, err := d.readLine()
		if err != nil {
			return nil, err
		}

		if len(line) > 0 {
			return line, nil
		}
	}
}

func (d *Decoder) tooLong(n int) bool {
	return d.maxLine > 0 && n > d.maxLine
}

func (d *Decoder) readLine() ([]byte, error) {
	var full []byte

	for {
		chunk, err := d.r.ReadSlice('\n')

		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			if d.tooLong(len(full) + len(chunk)) {
				return nil, ErrLineTooLong
			}

			full = append(full, chunk...)

			continue
		case errors.Is(err, io.EOF):
			full = append(full, chunk...)

			if len(full) == 0 {
				return nil, io.EOF
			}
		case err != nil:
			return nil, fmt.Errorf("read line: %w", err)
		default:
			full = append(full, chunk...)
		}

		if d.tooLong(len(full)) {
			return nil, ErrLineTooLong
		}

		return trimLine(full), nil
	}
}

func trimLine(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}

	return b
}

// Decode reads the next line and unmarshals it into v.
func (d *Decoder) Decode(v any) error {
	line, err := d.ReadLine()
	if err != nil {
		return err
	}

	if err := json.Unmarshal(line, v); err != nil {
		return fmt.Errorf("unmarshal message: %w", err)
	}

	return nil
}
