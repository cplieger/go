package sse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ErrStreamingUnsupported is wrapped by NewWriter's refusal of a
// ResponseWriter with no http.Flusher, or no working write or read deadline,
// reachable through its Unwrap chain.
var ErrStreamingUnsupported = errors.New("sse: response writer cannot flush or bound its writes")

// Writer writes frames to one event stream: the one NewWriter starts, or the
// one Serve hands its WithOnConnect hook. Frames it writes carry no id. It is
// valid only while its handler (or the hook) runs, and not safe for
// concurrent use: one handler-owned loop writes every frame.
type Writer struct {
	w          http.ResponseWriter
	rc         *http.ResponseController
	ctx        context.Context
	onAdmit    func(err error)
	keepalive  string
	timeout    time.Duration
	lastOffset uint64 // the last frame or mark offset written, for position marks
	failed     bool
}

// NewWriter starts an event stream on w for the request r, with no hub: it
// sets Content-Type text/event-stream, Cache-Control no-cache, no-transform
// and X-Accel-Buffering no, sets both the write and the read deadline to
// writeTimeout from now, writes the 200 and flushes it, and only then clears
// the read deadline, so an HTTP/1 request body Go consumes before the first
// response byte is read under the same bound as the flush.
//
// Before it commits anything it returns an error wrapping
// ErrStreamingUnsupported when no http.Flusher, or no working write or read
// deadline, is reachable through w's Unwrap chain, one wrapping ErrConfig for
// a writeTimeout at or below zero, and context.Cause of r's context once that
// context is done; in each case w saw no header and no WriteHeader. Any
// other error is a transport failure after the 200 was committed: the
// handler writes nothing more and returns. The stream lives as long as r's
// context: once it is done, Event writes nothing.
func NewWriter(w http.ResponseWriter, r *http.Request, writeTimeout time.Duration) (*Writer, error) {
	if writeTimeout <= 0 {
		return nil, fmt.Errorf("%w: NewWriter writeTimeout is not positive", ErrConfig)
	}
	ctx := r.Context()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	rc, err := boundStream(w, writeTimeout)
	if err != nil {
		return nil, err
	}
	writeStreamHeaders(w)
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return nil, err
	}
	if err := clearDeadlines(rc); err != nil {
		return nil, err
	}
	return &Writer{w: w, rc: rc, ctx: ctx, timeout: writeTimeout}, nil
}

// boundStream refuses a writer that cannot flush or bound its writes, and
// arms both deadlines for the first flush: on HTTP/1 that flush first reads
// any unread request body, under the read deadline.
func boundStream(w http.ResponseWriter, timeout time.Duration) (*http.ResponseController, error) {
	if !canFlush(w) {
		return nil, fmt.Errorf("%w: no http.Flusher", ErrStreamingUnsupported)
	}
	rc := http.NewResponseController(w)
	at := time.Now().Add(timeout)
	if err := rc.SetWriteDeadline(at); err != nil {
		return nil, fmt.Errorf("%w: write deadline: %w", ErrStreamingUnsupported, err)
	}
	if err := rc.SetReadDeadline(at); err != nil {
		return nil, fmt.Errorf("%w: read deadline: %w", ErrStreamingUnsupported, err)
	}
	return rc, nil
}

// clearDeadlines clears both deadlines once the first flush returned; a read
// deadline left armed would end a healthy stream.
func clearDeadlines(rc *http.ResponseController) error {
	if err := rc.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	return rc.SetWriteDeadline(time.Time{})
}

// canFlush reports whether w or something in its Unwrap chain implements
// http.Flusher, the discovery http.ResponseController performs, without
// writing anything so the refusal can still be a JSON 500.
func canFlush(w http.ResponseWriter) bool {
	for {
		switch t := w.(type) {
		case http.Flusher:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return false
		}
	}
}

// Event writes one frame as its own bounded write and flush; name may be
// empty. It returns ErrEventName, ErrFrameTooLarge or ErrInvalidUTF8 exactly
// as Publish does (the size check has no id line here), context.Cause of the
// request's context once that context is done, writing nothing, and the
// deadline error when the peer stopped reading.
func (sw *Writer) Event(name string, data []byte) error {
	if err := checkEventName(name, sw.keepalive); err != nil {
		return err
	}
	if err := checkData(data); err != nil {
		return err
	}
	lines := splitDataLines(data)
	if size := frameSize(len(name), lines, 0); size > MaxFrameBytes {
		return tooLarge(size)
	}
	return sw.writeAndFlush(sw.timeout, func(w io.Writer) error {
		return writeFrame(w, "", name, lines)
	})
}

// admit is a frame's one authorization point: nil while the request's
// context is live, its cause once it is done.
func (sw *Writer) admit() error {
	err := context.Cause(sw.ctx)
	if sw.onAdmit != nil {
		sw.onAdmit(err)
	}
	return err
}

// admitNext admits a later frame of one write; its refusal ends the write,
// and the frames admitted before it are still flushed.
func (sw *Writer) admitNext() error {
	if err := sw.admit(); err != nil {
		return notAdmittedError{cause: err}
	}
	return nil
}

// ended reports whether the request's context is done, admitting nothing.
func (sw *Writer) ended() bool {
	return sw.ctx.Err() != nil
}

// notAdmittedError is a write callback's stop at a frame admitNext refused.
type notAdmittedError struct{ cause error }

func (e notAdmittedError) Error() string { return e.cause.Error() }
func (e notAdmittedError) Unwrap() error { return e.cause }

// writeAndFlush is the one path every byte to the client takes: admission,
// a deadline, the write, a flush, then the deadline cleared. The clear is
// load-bearing: a deadline left armed across an idle gap kills a healthy
// stream, and on HTTP/2 no later write can revive it. A write failure marks
// the Writer failed, which is how Serve tells a hook's write error from the
// hook's own error; a refused admission returns the context's cause.
func (sw *Writer) writeAndFlush(timeout time.Duration, write func(w io.Writer) error) error {
	if err := sw.admit(); err != nil {
		return err
	}
	err := sw.writeAndFlushOnce(timeout, write)
	if refused, ok := errors.AsType[notAdmittedError](err); ok {
		return refused.cause
	}
	sw.failed = err != nil
	return err
}

func (sw *Writer) writeAndFlushOnce(timeout time.Duration, write func(w io.Writer) error) error {
	if err := sw.rc.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	err := write(sw.w)
	if _, refused := errors.AsType[notAdmittedError](err); err != nil && !refused {
		return err
	}
	if ferr := sw.rc.Flush(); ferr != nil {
		return ferr
	}
	if cerr := sw.rc.SetWriteDeadline(time.Time{}); cerr != nil {
		return cerr
	}
	return err
}
