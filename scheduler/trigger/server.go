package trigger

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/core/slogx"
)

// --- Trigger socket server ---
//
// The daemon listens on an in-container unix socket; each connection is one
// run request (see protocol.go). The socket replaces cross-process /tmp
// coordination (flock lattices, rerun flags, drain latches): mutual exclusion
// is the executor's single goroutine, shutdown reaches waiting clients as
// explicit cancellation results, and completion is an ordinary result
// delivery.

const (
	// requestReadTimeout bounds how long a connected client may take to send
	// its request line, so a silent connection cannot hold a handler
	// goroutine (and shutdown) hostage.
	requestReadTimeout = 30 * time.Second
	// eventWriteTimeout bounds each status write, so a dead client cannot
	// block a handler.
	eventWriteTimeout = 10 * time.Second
	// maxRequestBytes caps one request frame, its newline included. A
	// forwarded environment is the largest known payload, and 8 MiB leaves
	// headroom for one encoded as JSON; a larger frame is a bug or abuse and
	// is refused as undecodable.
	maxRequestBytes = 8 << 20
)

// The frame errors only route a request: errNoRequest to a quiet close, as
// for ownersock.Listen's liveness probe, since no request was lost, and the
// others to the undecodable rejection.
var (
	errNoRequest       = errors.New("trigger: connection closed without a request")
	errRequestTooLarge = errors.New("trigger: request frame over the cap")
	errNotUTF8         = errors.New("trigger: request frame not valid UTF-8")
)

// Server accepts run requests and bridges them onto the queue.
//
// The zero value is not usable; set Queue. The hooks are optional: they exist
// so the app can log acceptance and rejection in its own vocabulary and with
// its own payload attributes (the library never logs payload contents — a
// forwarded environment can carry secrets).
type Server[P any] struct {
	// Queue receives every decoded request as an External job.
	Queue *Queue[P]
	// OnAccepted, when non-nil, runs after a request is queued (the app's
	// "trigger.run.queued" line).
	OnAccepted func(payload P)
	// OnRejected, when non-nil, runs after a submission is rejected with
	// ErrFull or ErrClosed (the app's rejection warning). Undecodable
	// requests never reach it; the library logs those without the payload.
	OnRejected func(payload P, err error)
	// Logger receives the server's own lines (accept failures, undecodable
	// requests, and the queue lines when OnAccepted or OnRejected is nil).
	// Nil means slog.Default at the time of each line.
	Logger *slog.Logger

	// handlers tracks the per-connection goroutines so Serve can wait for
	// every accepted request to receive its final event. Bounded once the
	// executor finishes every submitted job, and a not-yet-submitted
	// connection by requestReadTimeout.
	handlers sync.WaitGroup
}

// Serve accepts run requests on ln until ctx is done, then closes ln and waits
// until that is done and every connection it accepted has ended; it blocks, so start it in its own goroutine.
// It trusts every connection ln accepts: bind ln with ownersock.Listen, which
// admits only the server's own user. A connection ends after its job's final
// event, written best-effort, or at the request read timeout. Only the executor
// finishes jobs, so close the queue and let Execute return before waiting on
// Serve. Serve returns nil when ctx ended, and an error matching net.ErrClosed
// when it finds ln closed while ctx goes on. Call Serve once per Server.
func (s *Server[P]) Serve(ctx context.Context, ln net.Listener) error {
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		_ = ln.Close()
	})
	s.serve(ln)
	// Read before the drain: a ctx ending during it keeps a closed ln an error.
	ctxEnded := ctx.Err() != nil
	s.handlers.Wait()
	if !stop() {
		<-closed // Accept ends before a Close that has more to do, such as removing a file
	}
	if ctxEnded {
		return nil
	}
	return fmt.Errorf("trigger: listener closed before the context ended: %w", net.ErrClosed)
}

// log returns the server's logger, or slog.Default when none was set.
func (s *Server[P]) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// socketReason is what a socket failure logs: the operating system's reason
// where it has one, the deadline this package set, or a fixed phrase. The
// *net.OpError around the cause renders the socket path, so it never reaches
// a line.
func socketReason(err error) string {
	if reason := slogx.Reason(err); reason != "" {
		return reason
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return "deadline exceeded"
	}
	return noOSReason
}

const noOSReason = "no operating system reason"

// refusal is what a refused submission sends and logs, both from fixed text: an
// error's own goes neither over the socket nor into the log.
func refusal(err error) (ev Event, logged string) {
	ev = Event{Kind: EventDone, Reason: ErrFull.Error(), Refusal: RefusalQueueFull}
	if !errors.Is(err, ErrFull) { // Submit knows ErrClosed alone beside it
		ev.Reason, ev.Refusal = ErrClosed.Error(), RefusalShuttingDown
		return ev, "shutting down"
	}
	return ev, "queue full"
}

// serve accepts connections until the listener is closed.
func (s *Server[P]) serve(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.log().Warn("trigger.socket.accept_failed", "reason", socketReason(err))
			// Pace a persistent error, such as fd exhaustion, to one warning a second.
			time.Sleep(time.Second)
			continue
		}
		s.handlers.Go(func() {
			defer func() { _ = conn.Close() }()
			s.handle(conn)
		})
	}
}

// readFrame reads one request frame off r: the bytes up to and including the
// first newline, or to the end of the stream when the client sent no
// newline. A frame larger than maxRequestBytes, its newline included,
// answers errRequestTooLarge, and a stream that ends before its first byte
// answers errNoRequest. Bytes after the newline are ignored.
func readFrame(r io.Reader) ([]byte, error) {
	frame, err := bufio.NewReader(io.LimitReader(r, maxRequestBytes+1)).ReadBytes('\n')
	switch {
	case len(frame) > maxRequestBytes:
		return nil, errRequestTooLarge
	case !errors.Is(err, io.EOF):
		return frame, err
	case len(frame) == 0:
		return nil, errNoRequest
	}
	return frame, nil
}

// decodeRequest reads one request frame off conn and decodes it as exactly
// one JSON value in valid UTF-8, so a frame with anything but white space
// after the value is refused. returned is false when the payload type's
// UnmarshalJSON panicked. Whether the decode returned chooses the path,
// never the recovered value, which may hold the client's own request data
// and so reaches neither a log line nor the wire.
func decodeRequest[P any](conn net.Conn) (payload P, returned bool, err error) {
	frame, err := readFrame(conn)
	if err != nil {
		return payload, true, err
	}
	if !utf8.Valid(frame) {
		return payload, true, errNotUTF8
	}
	defer func() { _ = recover() }()
	err = json.Unmarshal(frame, &payload)
	return payload, true, err
}

// handle serves one connection: decode the request, submit it, stream events.
func (s *Server[P]) handle(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(requestReadTimeout))
	payload, returned, err := decodeRequest[P](conn)
	if !returned || err != nil {
		if errors.Is(err, errNoRequest) {
			s.log().Debug("trigger.connection.unused")
			return
		}
		s.log().Warn("trigger.request.rejected", "reason", "undecodable")
		writeEvent(s.log(), conn, Event{Kind: EventDone, Reason: "undecodable request", Refusal: RefusalUndecodable})
		return
	}
	j := NewJob(External, payload)
	if err := s.Queue.Submit(j); err != nil {
		ev, reason := refusal(err)
		if s.OnRejected != nil {
			s.OnRejected(payload, err)
		} else {
			s.log().Warn("trigger.request.rejected", "reason", reason)
		}
		writeEvent(s.log(), conn, ev)
		return
	}
	if s.OnAccepted != nil {
		s.OnAccepted(payload)
	} else {
		s.log().Info("trigger.run.queued")
	}
	writeEvent(s.log(), conn, Event{Kind: EventQueued})

	relayEvents(s.log(), conn, j)
}

// relayEvents streams the job's lifecycle to the client: a started event if
// the run begins (a job cancelled before starting delivers its result without
// ever starting, so it waits on both), then exactly one final done event.
func relayEvents[P any](l *slog.Logger, conn net.Conn, j *Job[P]) {
	started := j.Started()
	for {
		select {
		case <-started:
			writeEvent(l, conn, Event{Kind: EventStarted})
			started = nil // block this case from now on; wait for the result
		case out := <-j.Result():
			if started != nil {
				// Both can be ready in one round: send started first, so a
				// run that started keeps the order queued, started, done.
				select {
				case <-started:
					writeEvent(l, conn, Event{Kind: EventStarted})
				default:
				}
			}
			writeEvent(l, conn, Event{
				Kind:       EventDone,
				OK:         out.OK,
				DurationMs: out.Duration.Milliseconds(),
				Reason:     out.Reason,
			})
			return
		}
	}
}

// writeEvent sends one status line, best-effort: a departed client only
// forfeits its own visibility (the run itself is daemon-owned and its result
// delivery never blocks on the connection).
func writeEvent(l *slog.Logger, conn net.Conn, ev Event) {
	_ = conn.SetWriteDeadline(time.Now().Add(eventWriteTimeout))
	if err := json.NewEncoder(conn).Encode(ev); err != nil {
		l.Debug("trigger.event.write_failed", "event", ev.Kind, "reason", socketReason(err))
	}
}
