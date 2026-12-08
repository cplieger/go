package trigger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSubmit_FinalEventOverRealSocket pins the synchronous trigger contract
// end-to-end (the surface every `run`/`sync`/`scan` subcommand maps to its
// exit code): a clean run returns done ok=true, a failing run done ok=false,
// and the intermediate lifecycle reaches onEvent in wire order.
func TestSubmit_FinalEventOverRealSocket(t *testing.T) {
	tests := []struct {
		name   string
		out    Result
		wantOK bool
	}{
		{"clean run reports ok", Result{OK: true, Duration: time.Millisecond}, true},
		{"failed run reports not ok", Result{OK: false, Reason: "job failed"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sock := startTestServer(t, func(j *Job[testPayload]) {
				j.Start()
				j.Finish(tt.out)
			})
			var kinds []EventKind
			final, err := Submit(t.Context(), sock, testPayload{Repos: []string{"owner/repo"}}, func(ev Event) {
				kinds = append(kinds, ev.Kind)
			})
			if err != nil {
				t.Fatalf("Submit() error = %v, want nil", err)
			}
			if final.Kind != EventDone || final.OK != tt.wantOK {
				t.Errorf("final event = %+v, want done ok=%v", final, tt.wantOK)
			}
			if want := []EventKind{EventQueued, EventStarted}; len(kinds) != 2 || kinds[0] != want[0] || kinds[1] != want[1] {
				t.Errorf("onEvent saw %v, want %v", kinds, want)
			}
		})
	}
}

// TestSubmit_DaemonUnreachable pins the no-daemon failure mode: an immediate
// ErrUnreachable (the trigger reports a failed job), never a hang.
func TestSubmit_DaemonUnreachable(t *testing.T) {
	t.Parallel()
	sock := testSocketPath(t)
	_, err := Submit(t.Context(), sock, struct{}{}, nil)
	if !errors.Is(err, ErrUnreachable) {
		t.Errorf("Submit() error = %v, want ErrUnreachable", err)
	}
	if err != nil && strings.Contains(err.Error(), sock) {
		t.Errorf("Submit() error = %q, must not render the socket path", err)
	}
	te, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("Submit() error %v is not an *Error", err)
	}
	if te.Path() != sock {
		t.Errorf("Error.Path() = %q, want %q", te.Path(), sock)
	}
	if _, ok := errors.AsType[*net.OpError](err); !ok {
		t.Errorf("Submit() error %v, want the *net.OpError cause reachable", err)
	}
	if !errors.Is(err, syscall.ENOENT) {
		t.Errorf("Submit() error %v, want the ENOENT cause kept", err)
	}
}

// TestAwaitDone_StreamHandling pins what the client does with a stream that
// ends before the done event: the daemon died or was stopped mid-run, so
// awaitDone returns ErrConnectionLost and the trigger reports a failed job
// instead of a false success. It also pins the read-event arm's diagnostic,
// the arm the dial arm's TestSubmit_DaemonUnreachable does not reach: the
// socket is reachable through Error.Path() and no part of the message
// renders it.
func TestAwaitDone_StreamHandling(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		stream string
	}{
		{
			name:   "stream truncated before done errors",
			stream: `{"event":"queued"}` + "\n" + `{"event":"started"}` + "\n",
		},
		{
			name:   "immediate EOF errors",
			stream: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sock := testSocketPath(t)
			_, err := awaitDone(t.Context(), sock, json.NewDecoder(strings.NewReader(tt.stream)), nil)
			if !errors.Is(err, ErrConnectionLost) {
				t.Errorf("awaitDone(%q) error = %v, want %v", tt.stream, err, ErrConnectionLost)
			}
			if err != nil && strings.Contains(err.Error(), sock) {
				t.Errorf("awaitDone(%q) error = %q, must not render the socket path", tt.stream, err)
			}
			te, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("awaitDone(%q) error %v is not an *Error", tt.stream, err)
			}
			if te.Path() != sock {
				t.Errorf("awaitDone(%q) Error.Path() = %q, want %q", tt.stream, te.Path(), sock)
			}
		})
	}
}

// TestAwaitDone_UnknownEventIsNotLogged pins the client's forward
// compatibility and what it may say about it: an event kind it does not know
// is ignored, never fatal, and the daemon chose that string, so no line
// renders it.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestAwaitDone_UnknownEventIsNotLogged(t *testing.T) {
	rec := captureLogs(t)
	const marker = "tenant42-marker"
	stream := `{"event":"queued"}` + "\n" + `{"event":"` + marker + `"}` + "\n" + `{"event":"done","ok":true}` + "\n"

	final, err := awaitDone(t.Context(), "", json.NewDecoder(strings.NewReader(stream)), nil)
	if err != nil {
		t.Fatalf("awaitDone(%q) error = %v, want nil", stream, err)
	}
	if !final.OK {
		t.Errorf("awaitDone(%q) ok = false, want true: an unknown event is ignored, not fatal", stream)
	}

	debugs := 0
	for _, r := range rec.snapshot() {
		if r.Level == slog.LevelDebug {
			debugs++
		}
		if strings.Contains(r.Message, marker) {
			t.Errorf("log record %q renders the event kind the daemon sent", r.Message)
		}
		r.Attrs(func(a slog.Attr) bool {
			if strings.Contains(a.Value.String(), marker) {
				t.Errorf("log record %q carries %s=%s, which renders the event kind the daemon sent", r.Message, a.Key, a.Value)
			}
			return true
		})
	}
	if debugs == 0 {
		t.Error("no DEBUG record, want one reporting the ignored event")
	}
}

// TestSubmit_ReasonAndDurationReachTheClient pins the passthrough of the
// outcome's annotations: an OK result can carry a reason (an app-defined
// skip tolerance) and the duration lands in milliseconds.
func TestSubmit_ReasonAndDurationReachTheClient(t *testing.T) {
	sock := startTestServer(t, func(j *Job[testPayload]) {
		j.Start()
		j.Finish(Result{OK: true, Reason: "skipped: lock held by another container", Duration: 1500 * time.Millisecond})
	})
	final, err := Submit(t.Context(), sock, testPayload{}, nil)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if !final.OK || final.Reason == "" || final.DurationMs != 1500 {
		t.Errorf("final = %+v, want ok with reason and duration_ms=1500", final)
	}
}

// TestSubmit_CancellationAbortsTheWait pins the capability the context
// parameter exists for: a triggered run is synchronous by contract and has no
// read deadline, so before ctx a caller had no way to stop waiting on a daemon
// that had accepted the job and gone quiet. The subcommand shape this serves is
// signal.NotifyContext, where an operator's Ctrl-C must unwind rather than kill
// the process with the connection half-open.
//
// The server here starts the job and never finishes it, so the only way Submit
// returns is cancellation.
func TestSubmit_CancellationAbortsTheWait(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	sock := startTestServer(t, func(j *Job[testPayload]) {
		j.Start()
		close(started)
		<-release // never finish the job; the client must give up on its own
		j.Finish(Result{OK: false, Reason: "abandoned"})
	})
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()

	_, err := Submit(ctx, sock, testPayload{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Submit() error = %v, want context.Canceled", err)
	}
	// The cancellation must not be reported as a lost connection: the caller
	// distinguishes "I gave up" from "the daemon died mid-run".
	if errors.Is(err, ErrConnectionLost) {
		t.Errorf("Submit() error = %v, want context.Canceled and NOT ErrConnectionLost", err)
	}
}

// TestSubmit_CancelledDialReportsTheCancellation pins the doc's cancellation
// clause on the DIAL arm. A cancelled DialContext error satisfies errors.Is for
// context.Canceled AND for whatever class it is wrapped in, so before the fix
// this arm returned an error matching both sentinels at once — and a caller
// testing the transport sentinel first, the order this package documents them
// in, diagnosed an operator's Ctrl-C as an unreachable daemon. The daemon here
// is up and listening, so ErrUnreachable would be false as well as unhelpful.
func TestSubmit_CancelledDialReportsTheCancellation(t *testing.T) {
	sock := startTestServer(t, runOK)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := Submit(ctx, sock, testPayload{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Submit() error = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrUnreachable) {
		t.Errorf("Submit() error = %v, want context.Canceled and NOT ErrUnreachable "+
			"(the daemon is listening; the caller cancelled)", err)
	}
}

// TestSubmit_CancelledSendReportsTheCancellation pins the same clause on the
// SEND arm, which is the harder half: cancellation reaches an in-flight write
// by closing the connection, so the write fails with net.ErrClosed and its
// chain carries no context error at all. No errors.Is test over the documented
// taxonomy could identify it, and unlike the dial arm no reordering in the
// caller reaches it — only consulting ctx.Err() does.
//
// The listener accepts and never reads, so a payload larger than the socket
// send buffer leaves Submit blocked inside Encode when the cancellation lands.
func TestSubmit_CancelledSendReportsTheCancellation(t *testing.T) {
	ln, sock := listenTestSocket(t)

	accepted := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		close(accepted)
		<-release // never read: the client's write must fill the buffer and block
		_ = conn.Close()
	}()

	// ~2 MB, well past any unix-socket send buffer.
	big := testPayload{Repos: make([]string, 200_000)}
	for i := range big.Repos {
		big.Repos[i] = "owner/repo"
	}

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-accepted // the dial has returned, so a cancellation now lands on the write
		cancel()
	}()

	_, err := Submit(ctx, sock, big, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Submit() error = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrSend) {
		t.Errorf("Submit() error = %v, want context.Canceled and NOT ErrSend "+
			"(the send failed because the caller cancelled)", err)
	}
}

// TestErrorRendersNoPath pins where the socket path sits, not only what the
// message says: the operand behind Path() and the cause behind Unwrap, so no
// rendering of the struct reaches either. The cause is a real DialContext
// failure, the one Submit classifies, whose *net.OpError carries the address.
func TestErrorRendersNoPath(t *testing.T) {
	t.Parallel()
	const sock = "/run/scheduler/tok3n-abc123/trigger.sock"
	_, dialErr := (&net.Dialer{}).DialContext(t.Context(), "unix", sock)
	if dialErr == nil {
		t.Fatalf("dial %q succeeded, want the failure Submit classifies", sock)
	}
	err := classify(t.Context(), ErrUnreachable, "dial", sock, dialErr)
	te, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("classify answered %v, want an *Error", err)
	}

	if got := fmt.Sprintf("%#v", te); strings.Contains(got, sock) {
		t.Errorf("%%#v of the error = %s, must not render the socket path", got)
	}
	if got := fmt.Sprintf("%+v", *te); strings.Contains(got, sock) {
		t.Errorf("%%+v of the dereferenced error = %s, must not render the socket path", got)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Error("submit failed", "err", *te)
	if strings.Contains(buf.String(), sock) {
		t.Errorf("log record %s, must not render the socket path", buf.String())
	}
	if te.Path() != sock {
		t.Errorf("Error.Path() = %q, want %q", te.Path(), sock)
	}
	if oe, ok := errors.AsType[*net.OpError](err); !ok || oe != dialErr {
		t.Errorf("errors.As to *net.OpError = (%v, %v), want the dial failure classify was given", oe, ok)
	}
}

// TestZeroErrorRenders pins the zero *Error: it names its own emptiness
// instead of dereferencing a nil class, and unwraps to nothing.
func TestZeroErrorRenders(t *testing.T) {
	e := &Error{}
	if got, want := e.Error(), "trigger: no failure recorded"; got != want {
		t.Errorf("(&Error{}).Error() = %q, want %q", got, want)
	}
	if got := e.Unwrap(); len(got) != 0 {
		t.Errorf("(&Error{}).Unwrap() = %v, want no children", got)
	}
}
