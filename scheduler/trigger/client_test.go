package trigger

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/ownersock"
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
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Fatalf("Submit() error %v is not an *Error", err)
	}
	if oe, ok := errors.AsType[*net.OpError](err); !ok {
		t.Errorf("Submit() error %v, want the *net.OpError cause reachable", err)
	} else if oe.Addr != nil || oe.Source != nil {
		t.Errorf("Submit() error's *net.OpError carries Addr %v, Source %v, want neither", oe.Addr, oe.Source)
	}
	if !errors.Is(err, syscall.ENOENT) {
		t.Errorf("Submit() error %v, want the ENOENT cause kept", err)
	}
}

// TestSubmit_DialsTheCallersOwnDaemon pins the server check: Submit dials
// through ownersock.Dial with the caller's effective uid and a deadline at
// most dialTimeout away, and a server Dial refuses gets no payload and
// answers ErrUnreachable carrying ownersock's code, its hint in the text.
func TestSubmit_DialsTheCallersOwnDaemon(t *testing.T) {
	const sock, hint = "/run/app/trigger.sock", "the socket's server could not be shown to run as the user the caller named"
	var (
		gotPath     string
		gotUID      int
		deadline    time.Time
		hasDeadline bool
	)
	old := dial
	dial = func(ctx context.Context, path string, uid int) (net.Conn, error) {
		gotPath, gotUID = path, uid
		deadline, hasDeadline = ctx.Deadline()
		return nil, &ownersock.Error{Code: ownersock.CodePeerRefused, Hint: hint}
	}
	t.Cleanup(func() { dial = old })
	start := time.Now()
	_, err := Submit(t.Context(), sock, testPayload{Repos: []string{"owner/repo"}}, nil)
	end := time.Now()
	if gotPath != sock || gotUID != os.Geteuid() {
		t.Errorf("dialled (%q, %d), want (%q, %d)", gotPath, gotUID, sock, os.Geteuid())
	}
	const bound = 5 * time.Second // the documented dial bound
	if !hasDeadline || deadline.Before(start.Add(bound)) || deadline.After(end.Add(bound)) {
		t.Errorf("dial deadline %v after the call (set %v), want %v after the dial", deadline.Sub(start), hasDeadline, bound)
	}
	if !errors.Is(err, ErrUnreachable) {
		t.Errorf("Submit() error = %v, want ErrUnreachable", err)
	}
	if oe, ok := errors.AsType[*ownersock.Error](err); !ok || oe.Code != ownersock.CodePeerRefused {
		t.Errorf("Submit() error %v, want ownersock's %s reachable", err, ownersock.CodePeerRefused)
	}
	if want := "dial: " + hint; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("Submit() error %q, want it to end in %q", err, want)
	}
}

// TestError_hintOnlyForARefusedDial pins where ownersock's hint shows: only
// for a server the dial refused, before the operating system's reason, and
// never for another operation whose cause happens to wrap an ownersock error.
func TestError_hintOnlyForARefusedDial(t *testing.T) {
	const hint = "the socket's server could not be shown to run as the user the caller named"
	refused := &ownersock.Error{Code: ownersock.CodePeerRefused, Hint: hint}
	for _, tc := range []struct {
		name  string
		class error
		op    string
		cause error
		want  string
	}{
		{"refused dial", ErrUnreachable, opDial, refused, "cannot reach the scheduler daemon: dial: " + hint},
		{
			"refused dial with an errno", ErrUnreachable, opDial, fmt.Errorf("%w: %w", refused, syscall.EINVAL),
			"cannot reach the scheduler daemon: dial: " + hint + ": " + syscall.EINVAL.Error(),
		},
		{
			"unavailable dial", ErrUnreachable, opDial, fmt.Errorf("%w: %w", &ownersock.Error{Code: ownersock.CodeUnavailable, Hint: "x"}, syscall.ENOENT),
			"cannot reach the scheduler daemon: dial: " + syscall.ENOENT.Error(),
		},
		{
			"a send whose cause wraps one", ErrSend, "write request", fmt.Errorf("encode: %w", refused),
			"cannot send trigger request: write request: " + noOSReason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &Error{Class: tc.class, Op: tc.op, cause: holdCause(tc.cause)}
			if got := err.Error(); got != tc.want {
				t.Errorf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAwaitDone_StreamHandling pins what the client does with a stream that
// ends before the done event: the daemon died or was stopped mid-run, so
// awaitDone returns ErrConnectionLost and the trigger reports a failed job
// instead of a false success, as an *Error.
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
			_, err := awaitDone(t.Context(), json.NewDecoder(strings.NewReader(tt.stream)), nil)
			if !errors.Is(err, ErrConnectionLost) {
				t.Errorf("awaitDone(%q) error = %v, want %v", tt.stream, err, ErrConnectionLost)
			}
			if _, ok := errors.AsType[*Error](err); !ok {
				t.Fatalf("awaitDone(%q) error %v is not an *Error", tt.stream, err)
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

	final, err := awaitDone(t.Context(), json.NewDecoder(strings.NewReader(stream)), nil)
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
// read deadline, so without ctx a caller could not stop waiting on a daemon
// gone quiet. The subcommand shape this serves is signal.NotifyContext, where
// an operator's Ctrl-C must unwind rather than kill the process with the
// connection half-open. The server here starts the job and never finishes it,
// so only cancellation returns Submit.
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
// SEND arm, the harder half: cancellation reaches an in-flight write by
// closing the connection, so the write fails with net.ErrClosed and its chain
// carries no context error; only consulting ctx.Err() identifies it. The
// listener reads one byte, so Submit is inside its write, then no more, so a
// payload larger than the socket send buffer keeps it blocked there when the
// cancellation lands.
func TestSubmit_CancelledSendReportsTheCancellation(t *testing.T) {
	ln, sock := listenTestSocket(t)

	writing := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Read(make([]byte, 1))
		close(writing)
		<-release // read no more: the rest of the write fills the buffer and blocks
		_ = conn.Close()
	}()

	// ~2 MB, well past any unix-socket send buffer.
	big := testPayload{Repos: make([]string, 200_000)}
	for i := range big.Repos {
		big.Repos[i] = "owner/repo"
	}

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-writing // Submit is inside its write, so the cancellation lands there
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
// message says: the cause behind Unwrap, so no rendering of the struct
// reaches it. The cause is a raw DialContext failure whose *net.OpError
// carries the address the caller passed. ownersock.Dial drops that address
// before Submit sees it, so this fixture pins the holder on its own.
func TestErrorRendersNoPath(t *testing.T) {
	t.Parallel()
	const sock = "/run/scheduler/tok3n-abc123/trigger.sock"
	_, dialErr := (&net.Dialer{}).DialContext(t.Context(), "unix", sock)
	if dialErr == nil {
		t.Fatalf("dial %q succeeded, want the failure Submit classifies", sock)
	}
	err := classify(t.Context(), ErrUnreachable, "dial", dialErr)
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

// A daemon that takes the request and says nothing keeps a client for ten
// seconds, and one that has said anything keeps it for as long as the run takes.
func TestSubmit_waitsForTheFirstEventAlone(t *testing.T) {
	old := dial
	t.Cleanup(func() { dial = old })
	for name, tc := range map[string]struct {
		events []string // each sent nine seconds, then an hour, after the last
		want   time.Duration
		ok     bool
	}{
		"nothing":            {nil, 10 * time.Second, false},
		"queued, then done":  {[]string{`{"event":"queued"}`, `{"event":"done","ok":true}`}, time.Hour + 9*time.Second, true},
		"an event of later":  {[]string{`{"event":"later"}`, `{"event":"done","ok":true}`}, time.Hour + 9*time.Second, true},
		"refused right away": {[]string{`{"event":"done","ok":true}`}, 9 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, daemon := net.Pipe()
				dial = func(context.Context, string, int) (net.Conn, error) { return client, nil }
				go func() {
					_, _ = bufio.NewReader(daemon).ReadString('\n')
					wait := 9 * time.Second
					for _, ev := range tc.events {
						time.Sleep(wait)
						_, _ = io.WriteString(daemon, ev+"\n")
						wait = time.Hour
					}
				}()
				start := time.Now()
				ev, err := Submit(t.Context(), "/run/x.sock", testPayload{}, nil)
				if got := time.Since(start); got != tc.want {
					t.Errorf("Submit returned after %v, want %v", got, tc.want)
				}
				if tc.ok {
					if err != nil || !ev.OK {
						t.Errorf("Submit = %+v, %v; want the done event", ev, err)
					}
				} else if !errors.Is(err, ErrConnectionLost) || !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Errorf("err = %v, want ErrConnectionLost for a deadline", err)
				}
				_ = daemon.Close()
			})
		})
	}
}
