package sse

import (
	"io"

	"github.com/cplieger/go/sse/v3/internal/eventstream"
)

// Frame is one dispatched event. ID is this frame's id: field ("" when it
// carried none), Event its event: name ("" when none, which a browser
// dispatches as "message"), Data its data: lines joined by LF, the caller's
// own slice.
type Frame struct {
	ID    string
	Event string
	Data  []byte
}

// Reader reads dispatched frames off one event stream under the WHATWG
// grammar, holding at most MaxFrameBytes of one block plus a fixed 64 KiB
// read buffer. Every error latches.
type Reader struct {
	p *eventstream.Parser
}

// NewReader reads an event stream from r. Not safe for concurrent use; to
// stop a blocked Next, close r (an http.Response.Body).
func NewReader(r io.Reader) *Reader {
	return &Reader{p: eventstream.New(r)}
}

// Next returns the next dispatched frame. A block of more than MaxFrameBytes
// is ErrFrameTooLarge as soon as it passes the bound, a line that is not
// valid UTF-8 is ErrInvalidUTF8, EOF inside a block is io.ErrUnexpectedEOF,
// EOF at a block boundary is io.EOF, and an error from the reader is that
// error. A retry: field and a block with no data: line dispatch nothing.
func (rd *Reader) Next() (Frame, error) {
	for {
		b, err := rd.p.Next()
		if err != nil {
			return Frame{}, err
		}
		if b.HasData {
			return Frame{ID: b.ID, Event: b.Event, Data: b.Data}, nil
		}
	}
}
