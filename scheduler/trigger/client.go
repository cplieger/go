package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"time"
)

// --- The trigger client ---
//
// A thin synchronous client for the daemon's trigger socket: it forwards one
// request and blocks until the daemon reports the run's result. The consuming
// app's subcommand maps the returned final event (and sentinel errors) to its
// own exit code and lifecycle log lines; the transport, the event ordering,
// and the failure taxonomy live here.

// dialTimeout bounds the connection attempt: the daemon is PID 1 in the same
// container, so anything slower than instant means it is not accepting.
const dialTimeout = 5 * time.Second

// Submit failure classes, distinguishable with errors.Is so the app can log
// each in its own vocabulary.
var (
	// ErrUnreachable wraps a failed dial: no daemon is accepting on the
	// socket (container down, or an exec user the socket's private directory
	// keeps out).
	ErrUnreachable = errors.New("cannot reach the scheduler daemon")
	// ErrSend wraps a failed request write.
	ErrSend = errors.New("cannot send trigger request")
	// ErrConnectionLost wraps an event stream that ended before the final
	// done event: the daemon died or was stopped mid-run.
	ErrConnectionLost = errors.New("connection lost before the run completed")
)

// Submit performs one triggered run via the daemon at socketPath: it sends
// payload as the request line, relays each intermediate lifecycle event to
// onEvent (nil skips relaying; unknown kinds are ignored for forward
// compatibility), and returns the final done event. A non-nil error is an
// *Error wrapping ErrUnreachable, ErrSend or ErrConnectionLost, or is ctx's
// own error; the Event is meaningful only when the error is nil. Triggered
// runs are synchronous by contract, so Submit blocks for the whole queue-wait
// plus execution, sets no read deadline, and leaves ctx to bound the wait.
func Submit[P any](ctx context.Context, socketPath string, payload P, onEvent func(Event)) (Event, error) {
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return Event{}, classify(ctx, ErrUnreachable, "dial", socketPath, err)
	}
	defer func() { _ = conn.Close() }()

	// A context has no way to interrupt a blocking socket read, so closing the
	// connection is what unblocks awaitDone. Without this, ctx would bound the
	// dial only — and the dial is the one part of Submit that is already
	// bounded, by dialTimeout.
	stopOnCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopOnCancel()

	if err := json.NewEncoder(conn).Encode(payload); err != nil {
		return Event{}, classify(ctx, ErrSend, "write request", socketPath, err)
	}
	return awaitDone(ctx, socketPath, json.NewDecoder(conn), onEvent)
}

// Error is a Submit failure under its transport class. Its message holds the
// class, the fixed operation and the operating system's reason, never the
// socket path the *net.OpError cause renders, so it is safe to log as is.
type Error struct {
	Class error   // ErrUnreachable, ErrSend or ErrConnectionLost
	cause *cause  // the cause, behind Unwrap, so no rendering of this struct carries it
	path  *string // behind Path(), so no rendering of this struct carries it
	Op    string  // the fixed operation: "dial", "write request" or "read event"
}

// cause holds a failed operation's cause behind a pointer. fmt renders an
// interface field's contents, so a cause kept in the error struct itself
// reaches %#v on the pointer, %+v on the dereferenced value and a slog
// handler given either; behind this holder each renders an address.
type cause struct{ err error }

// holdCause puts err behind a cause, nil for a nil err.
func holdCause(err error) *cause {
	if err == nil {
		return nil
	}
	return &cause{err: err}
}

// causeOf is the error c holds, nil for a nil c.
func causeOf(c *cause) error {
	if c == nil {
		return nil
	}
	return c.err
}

// Path returns the socket path the failed operation used, "" for a failure
// that names none. The path is the caller's own text and must not be logged.
func (e *Error) Path() string {
	if e.path == nil {
		return ""
	}
	return *e.path
}

func (e *Error) Error() string {
	if e.Class == nil {
		return "trigger: no failure recorded"
	}
	return e.Class.Error() + ": " + e.Op + ": " + socketReason(causeOf(e.cause))
}

// Unwrap returns the class and the cause, so errors.Is matches the class and
// the cause's sentinels, and errors.As reaches the *net.OpError.
func (e *Error) Unwrap() []error {
	out := make([]error, 0, 2)
	if e.Class != nil {
		out = append(out, e.Class)
	}
	if err := causeOf(e.cause); err != nil {
		out = append(out, err)
	}
	return out
}

// classify returns ctx's own error when the caller cancelled, and otherwise
// wraps cause in an *Error under its transport class, so a caller can tell "I
// gave up" from "the daemon died mid-run". Neither arm is fixable at the call
// site: a cancelled DialContext error satisfies errors.Is for context.Canceled
// AND for its wrapping class, so a caller testing the transport sentinel first
// misreads a Ctrl-C as an unreachable daemon; a cancelled write fails with
// net.ErrClosed and carries no context error at all. A genuine failure landing
// in the same instant as a cancellation is reported as the cancellation.
func classify(ctx context.Context, class error, op, path string, cause error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return &Error{Op: op, path: &path, Class: class, cause: holdCause(cause)}
}

// awaitDone consumes the daemon's event stream until the final done event.
func awaitDone(ctx context.Context, socketPath string, dec *json.Decoder, onEvent func(Event)) (Event, error) {
	for {
		var ev Event
		if err := dec.Decode(&ev); err != nil {
			// Cancellation reaches this read by closing the connection, so the
			// decode error is only ever the symptom; classify reports the cause.
			return Event{}, classify(ctx, ErrConnectionLost, "read event", socketPath, err)
		}
		switch ev.Kind {
		case EventQueued, EventStarted:
			if onEvent != nil {
				onEvent(ev)
			}
		case EventDone:
			return ev, nil
		default:
			slog.Debug("ignoring unknown event")
		}
	}
}
