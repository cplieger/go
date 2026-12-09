// Package ssetest is the test seam between the sse hub and its clients: an
// httptest server for a hub, a frame reader for the wire, and an in-process
// recorder Serve streams into.
package ssetest

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cplieger/go/sse/v3"
	"github.com/cplieger/go/sse/v3/internal/eventstream"
)

// Serve starts an httptest server whose every request is h.Serve under grant
// with opts and returns its URL. The server closes at test cleanup; the caller
// still owns the hub and shuts it down.
func Serve(t testing.TB, h *sse.Hub, grant sse.Scope, opts ...sse.ServeOption) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.Serve(w, r, grant, opts...)
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv.URL
}

// RetryEvent is the Event of the Frame that reports a retry: field, with the
// milliseconds in Data. It carries the reserved "sse:" prefix, which Publish
// refuses, so it cannot be mistaken for an event a hub published.
const RetryEvent = "sse:retry"

// Frame is one dispatched event: the id: field, the event: name and the data:
// lines joined by LF. A retry: field of ASCII digits is reported as a Frame
// with Event RetryEvent and the milliseconds in Data.
type Frame struct {
	ID    string
	Event string
	Data  string
}

// ReadFrames parses the WHATWG event-stream grammar from r and returns the
// first n dispatched frames, or every frame up to EOF when n <= 0. It uses
// the parser behind sse.Reader, with its bound and refusals: a block above
// sse.MaxFrameBytes is sse.ErrFrameTooLarge, a line that is not valid UTF-8
// sse.ErrInvalidUTF8, and EOF inside a block io.ErrUnexpectedEOF. The parser
// and any bytes it read past frame n are discarded on return, so read
// successive batches off one live stream through a FrameReader instead.
func ReadFrames(r io.Reader, n int) ([]Frame, error) {
	return NewFrameReader(r).Read(n)
}

// FrameReader parses dispatched frames off one event stream across successive
// reads. It owns the parser for the whole stream, which is what makes the
// second read correct: the parser reads in chunks, so the bytes of frame n+1
// routinely arrive in the same read as frame n, and a reader created per call
// would discard them along with itself. Not safe for concurrent use.
type FrameReader struct {
	p       *eventstream.Parser
	pending *Frame
}

// NewFrameReader returns a FrameReader over r.
func NewFrameReader(r io.Reader) *FrameReader {
	return &FrameReader{p: eventstream.New(r)}
}

// Read returns the next n dispatched frames, or every remaining frame up to
// EOF when n <= 0, and reports io.ErrUnexpectedEOF when the stream ended
// before n frames dispatched. A block holding a retry: field of ASCII digits
// yields the RetryEvent frame, then its data frame if it has one. Errors
// latch.
func (fr *FrameReader) Read(n int) ([]Frame, error) {
	var frames []Frame
	for n <= 0 || len(frames) < n {
		f, err := fr.next()
		if errors.Is(err, io.EOF) {
			if n > 0 {
				return frames, io.ErrUnexpectedEOF
			}
			return frames, nil
		}
		if err != nil {
			return frames, err
		}
		frames = append(frames, f)
	}
	return frames, nil
}

func (fr *FrameReader) next() (Frame, error) {
	if f := fr.pending; f != nil {
		fr.pending = nil
		return *f, nil
	}
	b, err := fr.p.Next()
	if err != nil {
		return Frame{}, err
	}
	data := Frame{ID: b.ID, Event: b.Event, Data: string(b.Data)}
	if b.Retry == "" {
		return data, nil
	}
	if b.HasData {
		fr.pending = &data
	}
	return Frame{Event: RetryEvent, Data: b.Retry}, nil
}

// Recorder is an httptest.ResponseRecorder whose deadline setters accept a
// deadline and enforce none: it holds the stream in memory, with no peer that
// could stop reading, so Serve and sse.NewWriter run on it as on a live
// connection.
type Recorder struct {
	*httptest.ResponseRecorder
}

// NewRecorder returns a Recorder over a fresh httptest.ResponseRecorder.
func NewRecorder() *Recorder {
	return &Recorder{ResponseRecorder: httptest.NewRecorder()}
}

// SetWriteDeadline accepts the deadline and enforces nothing.
func (*Recorder) SetWriteDeadline(time.Time) error { return nil }

// SetReadDeadline accepts the deadline and enforces nothing.
func (*Recorder) SetReadDeadline(time.Time) error { return nil }

// Frames parses every block written and closed so far; a block not yet closed is left out, not
// reported as io.ErrUnexpectedEOF, since the stream may still be writing it.
func (r *Recorder) Frames() ([]Frame, error) {
	frames, err := ReadFrames(bytes.NewReader(r.Body.Bytes()), 0)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return frames, nil
	}
	return frames, err
}
