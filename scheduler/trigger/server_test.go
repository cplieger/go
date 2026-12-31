package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// startTestServer wires a queue + fake executor + server on a temp socket.
// run receives each job and owns Start/Finish; everything tears down via
// t.Cleanup (listener close, queue close, executor drain, handler wait).
func startTestServer(t *testing.T, run func(*Job[testPayload])) string {
	t.Helper()
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](16)
	execDone := startExecutor(q, run)

	srv := &Server[testPayload]{Queue: q}
	serveDone := serveBackground(srv, ln)

	t.Cleanup(func() {
		_ = ln.Close()
		q.Close()
		<-execDone
		<-serveDone
	})
	return sock
}

// runOK is the trivial executor: every job starts and finishes clean.
func runOK(j *Job[testPayload]) {
	j.Start()
	j.Finish(Result{OK: true, Duration: time.Millisecond})
}

// rawRequest dials the socket, sends one raw request line, and returns the
// decoder over the event stream.
func rawRequest(t *testing.T, sock string, payload any) *json.Decoder {
	t.Helper()
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := json.NewEncoder(conn).Encode(payload); err != nil {
		t.Fatalf("send request: %v", err)
	}
	return json.NewDecoder(conn)
}

// nextEvent decodes one event with a test deadline.
func nextEvent(t *testing.T, dec *json.Decoder) Event {
	t.Helper()
	var ev Event
	done := make(chan error, 1)
	go func() { done <- dec.Decode(&ev) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("decode event: %v", err)
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
		return Event{}
	}
}

// TestServer_EventSequenceForCleanRun pins the wire contract: queued →
// started → done{ok:true}, in that order, one done exactly.
func TestServer_EventSequenceForCleanRun(t *testing.T) {
	sock := startTestServer(t, runOK)
	dec := rawRequest(t, sock, testPayload{Repos: []string{"owner/repo"}})

	if ev := nextEvent(t, dec); ev.Kind != EventQueued {
		t.Fatalf("first event = %q, want %q", ev.Kind, EventQueued)
	}
	if ev := nextEvent(t, dec); ev.Kind != EventStarted {
		t.Fatalf("second event = %q, want %q", ev.Kind, EventStarted)
	}
	ev := nextEvent(t, dec)
	if ev.Kind != EventDone || !ev.OK {
		t.Fatalf("final event = %+v, want done ok=true", ev)
	}
}

// TestServer_PayloadReplaysExactlyToTheExecutor is the broker's core
// regression test: the request's payload reaches the executor's job
// unchanged — the arguments a queued trigger submitted are the arguments its
// run gets (the property the old cross-process designs kept losing).
func TestServer_PayloadReplaysExactlyToTheExecutor(t *testing.T) {
	var mu sync.Mutex
	var seen []testPayload
	sock := startTestServer(t, func(j *Job[testPayload]) {
		mu.Lock()
		seen = append(seen, j.Payload)
		mu.Unlock()
		if j.Trigger != External {
			t.Errorf("socket job trigger = %q, want %q", j.Trigger, External)
		}
		runOK(j)
	})

	dec := rawRequest(t, sock, testPayload{Repos: []string{"owner/repo", "cplieger/ci"}})
	for {
		if ev := nextEvent(t, dec); ev.Kind == EventDone {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || len(seen[0].Repos) != 2 || seen[0].Repos[0] != "owner/repo" {
		t.Errorf("executor saw payloads %+v, want the request's exact repos", seen)
	}
}

// TestServer_FailedRunReportsNotOK pins the exit-code half of the trigger
// contract at the wire level, including the reason passthrough.
func TestServer_FailedRunReportsNotOK(t *testing.T) {
	sock := startTestServer(t, func(j *Job[testPayload]) {
		j.Start()
		j.Finish(Result{OK: false, Reason: "job exploded", Duration: time.Millisecond})
	})
	dec := rawRequest(t, sock, testPayload{})
	for {
		ev := nextEvent(t, dec)
		if ev.Kind != EventDone {
			continue
		}
		if ev.OK {
			t.Error("done ok=true for a failing run, want false")
		}
		if ev.Reason != "job exploded" || ev.Refusal != "" {
			t.Errorf("reason = %q, refusal %q, want the outcome's reason on the wire and no refusal", ev.Reason, ev.Refusal)
		}
		return
	}
}

// A daemon that is stopping says so by name, with nothing of the queue's error but
// its fixed words.
func TestServer_RejectsWhenStopping(t *testing.T) {
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](1)
	q.Close()
	srv := &Server[testPayload]{Queue: q, Logger: slog.New(slog.DiscardHandler)}
	serveDone := serveBackground(srv, ln)
	t.Cleanup(func() { _ = ln.Close(); <-serveDone })
	want := Event{Kind: EventDone, Refusal: RefusalShuttingDown, Reason: ErrClosed.Error()}
	if ev := nextEvent(t, rawRequest(t, sock, testPayload{})); ev != want {
		t.Errorf("event = %+v, want %+v", ev, want)
	}
}

// TestServer_RejectsWhenQueueFull pins honest backpressure: a full queue
// answers immediately with done{ok:false, reason} instead of queueing
// unboundedly or blocking the trigger, and the rejection reaches the
// OnRejected hook with the decoded payload.
func TestServer_RejectsWhenQueueFull(t *testing.T) {
	ln, sock := listenTestSocket(t)

	// No executor: jobs sit in the queue. Capacity 1, pre-filled.
	q := NewQueue[testPayload](1)
	if err := q.Submit(NewJob(External, testPayload{})); err != nil {
		t.Fatalf("pre-fill submit: %v", err)
	}
	var mu sync.Mutex
	var rejected []error
	srv := &Server[testPayload]{Queue: q, OnRejected: func(_ testPayload, err error) {
		mu.Lock()
		rejected = append(rejected, err)
		mu.Unlock()
	}}
	serveDone := serveBackground(srv, ln)
	t.Cleanup(func() { _ = ln.Close(); <-serveDone })

	dec := rawRequest(t, sock, testPayload{})
	ev := nextEvent(t, dec)
	if ev.Kind != EventDone || ev.OK {
		t.Fatalf("event = %+v, want immediate done ok=false", ev)
	}
	if ev.Refusal != RefusalQueueFull || ev.Reason != ErrFull.Error() {
		t.Errorf("refusal %q, reason %q, want the full queue in both", ev.Refusal, ev.Reason)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(rejected) != 1 || !errors.Is(rejected[0], ErrFull) {
		t.Errorf("OnRejected saw %v, want exactly one ErrFull", rejected)
	}
}

// TestServer_RejectionWarningNamesNoQueueError pins the library's own
// rejection warning: a Submit error's text belongs to the queue, so the line
// carries a fixed reason the server classified.
func TestServer_RejectionWarningNamesNoQueueError(t *testing.T) {
	ln, sock := listenTestSocket(t)

	// No executor and no OnRejected hook: the full queue's refusal reaches
	// the library's own warning.
	q := NewQueue[testPayload](1)
	if err := q.Submit(NewJob(External, testPayload{})); err != nil {
		t.Fatalf("pre-fill submit: %v", err)
	}
	h := newRecordHandler()
	srv := &Server[testPayload]{Queue: q, Logger: slog.New(h)}
	serveDone := serveBackground(srv, ln)
	t.Cleanup(func() { _ = ln.Close(); <-serveDone })

	dec := rawRequest(t, sock, testPayload{})
	if ev := nextEvent(t, dec); ev.Kind != EventDone || ev.OK {
		t.Fatalf("event = %+v, want immediate done ok=false", ev)
	}

	warned := 0
	for _, r := range h.snapshot() {
		if r.Level != slog.LevelWarn || !strings.Contains(r.Message, "trigger.request.rejected") {
			continue
		}
		warned++
		line := r.Message
		r.Attrs(func(a slog.Attr) bool {
			line += " " + a.Key + "=" + a.Value.String()
			return true
		})
		if strings.Contains(line, ErrFull.Error()) {
			t.Errorf("WARN line %q, must not render the Submit error's own text", line)
		}
		if !strings.Contains(line, "reason=queue full") {
			t.Errorf("WARN line %q, want the fixed reason=queue full", line)
		}
	}
	if warned != 1 {
		t.Errorf("%d rejection warnings, want 1", warned)
	}
}

// TestServer_UndecodableRequestAnswersDone pins the protocol's failure mode
// for a malformed client: an explicit done with a reason, never a hang.
func TestServer_UndecodableRequestAnswersDone(t *testing.T) {
	sock := startTestServer(t, runOK)
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Write([]byte("this is not json\n")); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	dec := json.NewDecoder(conn)
	ev := nextEvent(t, dec)
	if ev.Kind != EventDone || ev.OK {
		t.Fatalf("event = %+v, want done ok=false for an undecodable request", ev)
	}
}

// decoderPanicValue is what the payload type's UnmarshalJSON panics with: a
// field of the client's own request, which neither a line nor an event may
// render.
const decoderPanicValue = "tok3n-abc123"

// panicPayload is a payload type whose decode panics, the shape an app's own
// UnmarshalJSON takes when it refuses a field by panicking.
type panicPayload struct {
	Repos []string `json:"repos,omitempty"`
}

func (*panicPayload) UnmarshalJSON([]byte) error { panic(decoderPanicValue) }

// TestServerHandlesADecoderPanic pins the handler against a payload type that
// panics with request data while decoding: the client gets exactly one done
// event with the fixed reason, the warning holds no part of the panic value,
// and Serve returns instead of the panic leaving the handler goroutine and
// killing the daemon. Not parallel: captures the process-global slog default.
func TestServerHandlesADecoderPanic(t *testing.T) {
	rec := captureLogs(t)
	ln, sock := listenTestSocket(t)
	srv := &Server[panicPayload]{Queue: NewQueue[panicPayload](1)}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(t.Context(), ln) }()

	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := json.NewEncoder(conn).Encode(panicPayload{Repos: []string{"owner/one"}}); err != nil {
		t.Fatalf("send request: %v", err)
	}

	dec := json.NewDecoder(conn)
	if ev := nextEvent(t, dec); ev.Kind != EventDone || ev.OK || ev.Refusal != RefusalUndecodable || ev.Reason != "undecodable request" {
		t.Errorf("event = %+v, want done ok=false with reason %q", ev, "undecodable request")
	}
	var extra Event
	if err := dec.Decode(&extra); err == nil {
		t.Errorf("second event %+v, want exactly one", extra)
	}

	var warns []slog.Record
	for _, r := range rec.snapshot() {
		if r.Level == slog.LevelWarn {
			warns = append(warns, r)
		}
	}
	const want = "trigger.request.rejected"
	if len(warns) != 1 || warns[0].Message != want {
		t.Fatalf("WARN lines = %v, want exactly one %q", warns, want)
	}
	var reason string
	warns[0].Attrs(func(a slog.Attr) bool {
		if a.Key == "reason" {
			reason = a.Value.String()
		}
		if strings.Contains(a.Value.String(), decoderPanicValue) {
			t.Errorf("warning attribute %s=%s, must not render the decoder's panic value", a.Key, a.Value)
		}
		return true
	})
	if reason != "undecodable" {
		t.Errorf("the warning's reason = %q, want undecodable", reason)
	}

	_ = ln.Close()
	select {
	case err := <-served:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("Serve after a decoder panic = %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after a decoder panic")
	}
}

// TestServer_HooksReceiveAcceptedPayload pins the acceptance hook: the app's
// own "trigger.run.queued" line gets the decoded payload.
func TestServer_HooksReceiveAcceptedPayload(t *testing.T) {
	accepted := make(chan testPayload, 1)
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](16)
	execDone := startExecutor(q, runOK)
	srv := &Server[testPayload]{Queue: q, OnAccepted: func(p testPayload) { accepted <- p }}
	serveDone := serveBackground(srv, ln)
	t.Cleanup(func() { _ = ln.Close(); q.Close(); <-execDone; <-serveDone })

	dec := rawRequest(t, sock, testPayload{Repos: []string{"owner/hooked"}})
	for {
		if ev := nextEvent(t, dec); ev.Kind == EventDone {
			break
		}
	}
	select {
	case p := <-accepted:
		if len(p.Repos) != 1 || p.Repos[0] != "owner/hooked" {
			t.Errorf("OnAccepted payload = %+v, want the request's repos", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnAccepted never ran for an accepted request")
	}
}

// TestServer_ShutdownCancelsQueuedRequestWithExplicitResult pins the
// shutdown contract on the wire: a request queued behind an in-flight run
// receives done{ok:false, reason} when the daemon stops — the trigger
// reports a failed job instead of hanging or being silently dropped — while
// the in-flight run drains with its real outcome.
func TestServer_ShutdownCancelsQueuedRequestWithExplicitResult(t *testing.T) {
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](16)

	entered := make(chan struct{})
	proceed := make(chan struct{})
	shutdown := make(chan struct{})
	execDone := startExecutor(q, func(j *Job[testPayload]) {
		select {
		case <-shutdown:
			// Admission stopped: cancel instead of run (the app executor's
			// shutdown policy, emulated).
			j.Finish(Result{OK: false, Reason: "cancelled: scheduler shutting down"})
		default:
			j.Start()
			close(entered)
			<-proceed
			j.Finish(Result{OK: true, Duration: time.Millisecond})
		}
	})

	srv := &Server[testPayload]{Queue: q}
	serveDone := serveBackground(srv, ln)

	// Occupy the executor, then queue a second request over the wire.
	decA := rawRequest(t, sock, testPayload{})
	<-entered
	decB := rawRequest(t, sock, testPayload{Repos: []string{"owner/queued"}})
	if ev := nextEvent(t, decB); ev.Kind != EventQueued {
		t.Fatalf("B's first event = %q, want queued", ev.Kind)
	}

	// Daemon shutdown while A runs and B waits.
	close(shutdown)
	_ = ln.Close()
	q.Close()
	close(proceed) // A completes its run

	// A: full drain — its run finished with its real (clean) outcome.
	for {
		ev := nextEvent(t, decA)
		if ev.Kind != EventDone {
			continue
		}
		if !ev.OK {
			t.Error("in-flight run reported ok=false at shutdown, want true (drained, not abandoned)")
		}
		break
	}
	// B: explicit cancellation.
	for {
		ev := nextEvent(t, decB)
		if ev.Kind != EventDone {
			continue
		}
		if ev.OK {
			t.Error("queued request reported ok=true at shutdown, want cancelled")
		}
		if !strings.Contains(ev.Reason, "shutting down") {
			t.Errorf("cancellation reason = %q, want a shutting-down explanation", ev.Reason)
		}
		break
	}

	<-execDone
	<-serveDone
}

// TestServer_DepartedClientDoesNotBlockRunOrShutdown pins writeEvent's
// best-effort contract: a client that disconnects right after submitting
// forfeits only its own visibility — the run still executes, and the handler
// goroutine still terminates so shutdown never hangs on a dead connection.
func TestServer_DepartedClientDoesNotBlockRunOrShutdown(t *testing.T) {
	ran := make(chan struct{})
	proceed := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(proceed) }) }) // never leave the run held on an early exit
	sock := startTestServer(t, func(j *Job[testPayload]) {
		close(ran)
		<-proceed // hold job completion until the client has definitely departed
		j.Start()
		j.Finish(Result{OK: true})
	})

	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := json.NewEncoder(conn).Encode(testPayload{Repos: []string{"owner/gone"}}); err != nil {
		t.Fatalf("send request: %v", err)
	}
	_ = conn.Close() // depart before any event arrives
	// Only now let the run complete: the done write is guaranteed to hit the
	// closed connection, exercising writeEvent's error branch.
	release.Do(func() { close(proceed) })

	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not execute after the client departed")
	}
	// startTestServer's cleanup does <-serveDone; reaching the end of the
	// test without a hang is the shutdown half of the assertion.
}

// acceptResult is one scripted Accept outcome for fakeListener.
type acceptResult struct {
	conn net.Conn
	err  error
}

// fakeListener scripts Accept outcomes; a closed channel yields net.ErrClosed
// (the shutdown signal serve exits on).
type fakeListener struct {
	results chan acceptResult
}

func (l *fakeListener) Accept() (net.Conn, error) {
	r, ok := <-l.results
	if !ok {
		return nil, net.ErrClosed
	}
	return r.conn, r.err
}
func (*fakeListener) Close() error   { return nil }
func (*fakeListener) Addr() net.Addr { return &net.UnixAddr{Name: "fake", Net: "unix"} }

// TestServe_ContinuesAfterTransientAcceptError pins the accept loop's
// degradation contract: a transient Accept error (fd exhaustion) is logged
// and retried — the connection accepted AFTER the error is still served — and
// net.ErrClosed still terminates the loop. A regression that treats every
// error as fatal would strand the daemon's trigger socket after one blip.
// Not parallel: captures the process-global slog default.
func TestServe_ContinuesAfterTransientAcceptError(t *testing.T) {
	rec := captureLogs(t)

	serverConn, clientConn := net.Pipe()
	ln := &fakeListener{results: make(chan acceptResult, 2)}
	ln.results <- acceptResult{err: errors.New("accept tcp: too many open files")}
	ln.results <- acceptResult{conn: serverConn}
	close(ln.results) // third Accept: net.ErrClosed -> serve returns

	// No executor and a pre-filled capacity-1 queue: the request accepted
	// after the transient error is answered immediately with done{queue full}.
	q := NewQueue[testPayload](1)
	if err := q.Submit(NewJob(External, testPayload{})); err != nil {
		t.Fatalf("pre-fill submit: %v", err)
	}
	srv := &Server[testPayload]{Queue: q}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); srv.serve(ln) }()

	_ = clientConn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(clientConn).Encode(testPayload{}); err != nil {
		t.Fatalf("send request: %v (serve stopped accepting after the transient error)", err)
	}
	var ev Event
	if err := json.NewDecoder(clientConn).Decode(&ev); err != nil {
		t.Fatalf("decode event after transient accept error: %v (serve did not keep accepting)", err)
	}
	if ev.Kind != EventDone || ev.OK {
		t.Errorf("event = %+v, want done ok=false (queue full) from the post-error connection", ev)
	}
	_ = clientConn.Close()

	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return on net.ErrClosed")
	}
	warns := 0
	for _, r := range rec.snapshot() {
		if r.Level == slog.LevelWarn && strings.Contains(r.Message, "trigger.socket.accept_failed") {
			warns++
		}
	}
	if warns != 1 {
		t.Errorf("accept-failure warnings = %d, want 1 (the transient error must be logged)", warns)
	}
	<-serveDone
}

// TestRelayEvents_FastRunEmitsStartedBeforeDone pins the documented wire
// order (queued -> started -> done) for a run so fast that the started signal
// and the result are BOTH ready when relayEvents wakes: the done branch must
// drain the pending started event first, never emit done alone. Iterated
// because the select choice between two ready channels is randomized.
func TestRelayEvents_FastRunEmitsStartedBeforeDone(t *testing.T) {
	t.Parallel()
	for i := range 20 {
		j := NewJob(External, testPayload{})
		j.Start()
		j.Finish(Result{OK: true, Duration: 42 * time.Millisecond})

		server, client := net.Pipe()
		relayDone := make(chan struct{})
		go func() {
			defer close(relayDone)
			defer func() { _ = server.Close() }()
			relayEvents(slog.Default(), server, j)
		}()

		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		dec := json.NewDecoder(client)
		var first, second Event
		if err := dec.Decode(&first); err != nil {
			t.Fatalf("iteration %d: decode first event: %v", i, err)
		}
		if err := dec.Decode(&second); err != nil {
			t.Fatalf("iteration %d: decode second event: %v", i, err)
		}
		_ = client.Close()
		<-relayDone

		if first.Kind != EventStarted {
			t.Fatalf("iteration %d: first event = %q, want %q (a run that started must report started before done, even when both signals are ready in one select round)", i, first.Kind, EventStarted)
		}
		if second.Kind != EventDone || !second.OK {
			t.Fatalf("iteration %d: second event = %+v, want done ok=true", i, second)
		}
	}
}

// TestRelayEvents_DepartedClientLogsEachFailedWrite pins the observable half
// of the best-effort event write: a status line that cannot reach a departed
// client is reported at debug level, so an operator reading the daemon log can
// tell a lost event stream from a run that never happened. Not parallel: it
// captures the process-global slog default.
func TestRelayEvents_DepartedClientLogsEachFailedWrite(t *testing.T) {
	rec := captureLogs(t)

	j := NewJob(External, testPayload{})
	j.Start()
	j.Finish(Result{OK: true, Duration: time.Millisecond})

	server, client := net.Pipe()
	_ = client.Close() // depart before any event can be written
	relayEvents(slog.Default(), server, j)
	_ = server.Close()

	failed := 0
	for _, r := range rec.snapshot() {
		if r.Level == slog.LevelDebug && r.Message == "trigger.event.write_failed" {
			failed++
		}
	}
	if failed != 2 {
		t.Errorf("event-write failure logs = %d, want 2 (started and done both hit the departed client)", failed)
	}
}

// waitForDebug polls the captured records until one at DEBUG contains want.
// A deadline-bounded poll rather than a sleep-to-wait: the connection is
// served on the server's own goroutine, so the record is the only thing the
// test can synchronize on, and a miss fails closed naming what it did see.
func waitForDebug(t *testing.T, rec recordHandler, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var seen []string
		for _, r := range rec.snapshot() {
			if r.Level == slog.LevelDebug && strings.Contains(r.Message, want) {
				return
			}
			seen = append(seen, r.Level.String()+" "+r.Message)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no DEBUG record containing %q within 5s; records = %v", want, seen)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestServer_ConnectionThatSendsNoRequestIsNotWarnedAbout pins the level a
// connection carrying no request gets. A second start's liveness probe
// (ownersock.Listen dials a contested path) connects and closes without
// writing, so warning about it would put a WARN in a healthy daemon's log each
// time a second owner is correctly refused. Nothing was asked for and nothing
// was lost, so the record is DEBUG and the app's hooks never see it.
// Not parallel: captureLogs swaps the process-wide slog default.
func TestServer_ConnectionThatSendsNoRequestIsNotWarnedAbout(t *testing.T) {
	rec := captureLogs(t)
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](16)
	execDone := startExecutor(q, runOK)
	var mu sync.Mutex
	var accepted, rejected int
	srv := &Server[testPayload]{
		Queue:      q,
		OnAccepted: func(testPayload) { mu.Lock(); accepted++; mu.Unlock() },
		OnRejected: func(testPayload, error) { mu.Lock(); rejected++; mu.Unlock() },
	}
	serveDone := serveBackground(srv, ln)
	t.Cleanup(func() { _ = ln.Close(); q.Close(); <-execDone; <-serveDone })

	probe, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = probe.Close()
	waitForDebug(t, rec, "trigger.connection.unused")

	for _, r := range rec.snapshot() {
		if r.Level >= slog.LevelWarn {
			t.Errorf("probe logged %v msg=%q, want nothing above DEBUG for a connection that sent no request", r.Level, r.Message)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if accepted != 0 || rejected != 0 {
		t.Errorf("hooks saw accepted=%d rejected=%d, want 0/0: a probe is not a request", accepted, rejected)
	}
}

// TestServer_LostRequestBytesStayWarned is the other half: every decode failure
// that DID consume request bytes keeps its warning and its done{ok:false}, so
// the silence above cannot widen into a lost trigger. A truncated write is a
// frame that fails to decode, unlike the probe's empty stream, and it
// half-closes so the client can still read its answer.
// Not parallel: captureLogs swaps the process-wide slog default.
func TestServer_LostRequestBytesStayWarned(t *testing.T) {
	for _, tc := range []struct {
		name string
		send string
	}{
		{name: "malformed", send: "this is not json\n"},
		{name: "truncated mid-value", send: `{"repos":["cplieger/hom`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := captureLogs(t)
			sock := startTestServer(t, runOK)
			conn, err := net.DialTimeout("unix", sock, time.Second)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if _, err := conn.Write([]byte(tc.send)); err != nil {
				t.Fatalf("write %s request: %v", tc.name, err)
			}
			// Half-close: the request is over (so the decode can conclude)
			// while the client can still read its rejection.
			if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
				t.Fatalf("half-close: %v", err)
			}

			if ev := nextEvent(t, json.NewDecoder(conn)); ev.Kind != EventDone || ev.OK {
				t.Errorf("event = %+v, want done ok=false for a %s request", ev, tc.name)
			}
			warned := false
			for _, r := range rec.snapshot() {
				if r.Level == slog.LevelWarn && r.Message == "trigger.request.rejected" {
					r.Attrs(func(a slog.Attr) bool {
						warned = warned || a.Key == "reason" && a.Value.String() == "undecodable"
						return true
					})
				}
			}
			if !warned {
				t.Errorf("no WARN with reason=undecodable for a %s request; records = %v", tc.name, rec.snapshot())
			}
		})
	}
}

// serveBackground runs srv.Serve until ln is closed and returns the channel
// its result arrives on: receiving from it is the wait for every handler.
func serveBackground[P any](srv *Server[P], ln net.Listener) <-chan error {
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), ln) }()
	return done
}

// TestServe_ReturnsAfterContextAndRoutesLogs pins Serve's two exits and the
// Logger field: ending ctx closes the listener and Serve returns nil once the
// handlers are done, a listener closed first returns net.ErrClosed, and the
// server's own lines go to Logger.
func TestServe_ReturnsAfterContextAndRoutesLogs(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	l := slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](4)
	ctx, cancel := context.WithCancel(t.Context())
	srv := &Server[testPayload]{Queue: q, Logger: l}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()

	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, _ = conn.Write([]byte("not json\n"))
	_ = conn.Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := buf.String()
		mu.Unlock()
		if strings.Contains(got, "trigger.request.rejected") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Logger got %q, want the undecodable-request line", got)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	q.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve after ctx ended = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after ctx ended")
	}

	ln2, _ := listenTestSocket(t)
	srv2 := &Server[testPayload]{Queue: NewQueue[testPayload](1)}
	done2 := make(chan error, 1)
	go func() { done2 <- srv2.Serve(t.Context(), ln2) }()
	_ = ln2.Close()
	if err := <-done2; !errors.Is(err, net.ErrClosed) {
		t.Errorf("Serve after the listener closed first = %v, want net.ErrClosed", err)
	}
}

type lockedWriter struct {
	w  *strings.Builder
	mu *sync.Mutex
}

func (lw *lockedWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.w.Write(p)
}

// TestServe_WaitsForAnInFlightRunsFinalEvent pins why Serve has no separate
// Wait: after ctx ends and the queue closes, Serve does not return while a
// run it accepted is still going, and the client reads that run's done event
// before Serve returns.
func TestServe_WaitsForAnInFlightRunsFinalEvent(t *testing.T) {
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](4)
	release := make(chan struct{})
	execDone := startExecutor(q, func(j *Job[testPayload]) {
		j.Start()
		<-release
		j.Finish(Result{OK: true, Duration: time.Millisecond})
	})
	ctx, cancel := context.WithCancel(t.Context())
	srv := &Server[testPayload]{Queue: q}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()

	dec := rawRequest(t, sock, testPayload{})
	if ev := nextEvent(t, dec); ev.Kind != EventQueued {
		t.Fatalf("first event = %q, want %q", ev.Kind, EventQueued)
	}
	if ev := nextEvent(t, dec); ev.Kind != EventStarted {
		t.Fatalf("second event = %q, want %q", ev.Kind, EventStarted)
	}

	cancel()
	q.Close()
	select {
	case err := <-served:
		t.Fatalf("Serve returned %v while an accepted run was still in flight", err)
	case <-time.After(200 * time.Millisecond):
	}

	gotDone := make(chan Event, 1)
	go func() {
		var ev Event
		if dec.Decode(&ev) == nil {
			gotDone <- ev
		}
		close(gotDone)
	}()
	close(release)
	ev, ok := <-gotDone
	if !ok || ev.Kind != EventDone || !ev.OK {
		t.Fatalf("final event = %+v (read %v), want an OK done event", ev, ok)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve after ctx ended = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the run finished")
	}
	<-execDone
}

// TestServe_ListenerClosedFirstStaysAnErrorDuringTheDrain pins that Serve reads
// the context before it waits for its handlers: when the listener closes first
// and ctx ends only while a run is still draining, Serve still reports the
// listener closing, not a clean shutdown.
func TestServe_ListenerClosedFirstStaysAnErrorDuringTheDrain(t *testing.T) {
	ln, sock := listenTestSocket(t)
	q := NewQueue[testPayload](4)
	release := make(chan struct{})
	execDone := startExecutor(q, func(j *Job[testPayload]) {
		j.Start()
		<-release
		j.Finish(Result{OK: true})
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := &Server[testPayload]{Queue: q}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()

	dec := rawRequest(t, sock, testPayload{})
	nextEvent(t, dec) // queued
	nextEvent(t, dec) // started
	_ = ln.Close()
	time.Sleep(100 * time.Millisecond) // the accept loop sees the close first
	cancel()
	q.Close()
	close(release)
	select {
	case err := <-served:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("Serve with the listener closed before ctx ended = %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
	<-execDone
}

// socketLeakElem is the element of a socket path an operator can make a
// credential. A *net.OpError renders the whole path, so no line this package
// writes about a socket failure may hold it.
const socketLeakElem = "tok3n-abc123.sock"

// failingListener answers one accept failure naming the socket, then reports
// itself closed so serve returns.
type failingListener struct {
	addr  string
	calls int
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.calls++
	if l.calls == 1 {
		return nil, &net.OpError{
			Op:   "accept",
			Net:  "unix",
			Addr: &net.UnixAddr{Name: l.addr, Net: "unix"},
			Err:  syscall.EMFILE,
		}
	}
	return nil, net.ErrClosed
}

func (*failingListener) Close() error { return nil }

func (l *failingListener) Addr() net.Addr { return &net.UnixAddr{Name: l.addr, Net: "unix"} }

// A failed accept and a failed event write log the operating system's reason
// and never the socket path their *net.OpError carries.
func TestSocketFailures_LogTheReasonAndNoPath(t *testing.T) {
	t.Run("accept", func(t *testing.T) {
		var buf strings.Builder
		var mu sync.Mutex
		l := slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
		srv := &Server[testPayload]{Queue: NewQueue[testPayload](1), Logger: l}
		srv.serve(&failingListener{addr: filepath.Join(t.TempDir(), socketLeakElem)})
		mu.Lock()
		got := buf.String()
		mu.Unlock()
		if !strings.Contains(got, "trigger.socket.accept_failed") {
			t.Fatalf("log = %q, want the accept-failure line", got)
		}
		if want := syscall.EMFILE.Error(); !strings.Contains(got, want) {
			t.Errorf("log = %q, want the reason %q", got, want)
		}
		if strings.Contains(got, socketLeakElem) {
			t.Errorf("log = %q, want it free of the socket path", got)
		}
	})
	t.Run("event_write", func(t *testing.T) {
		var buf strings.Builder
		var mu sync.Mutex
		l := slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
		sock := filepath.Join(t.TempDir(), socketLeakElem)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		client, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })
		served, err := ln.Accept()
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
		if closeErr := served.Close(); closeErr != nil {
			t.Fatalf("closing the peer: %v", closeErr)
		}
		writeEvent(l, client, Event{Kind: EventDone})
		mu.Lock()
		got := buf.String()
		mu.Unlock()
		if !strings.Contains(got, "msg=trigger.event.write_failed ") {
			t.Fatalf("log = %q, want the event-write-failure line", got)
		}
		if want := syscall.EPIPE.Error(); !strings.Contains(got, want) {
			t.Errorf("log = %q, want the reason %q", got, want)
		}
		if strings.Contains(got, socketLeakElem) {
			t.Errorf("log = %q, want it free of the socket path", got)
		}
	})
}

// TestAcceptFailureLogsAnUnknownErrnoAsGosText pins the accept warning's reason
// for an errno Go does not name. Not parallel: captures the process-global slog
// default.
func TestAcceptFailureLogsAnUnknownErrnoAsGosText(t *testing.T) {
	rec := captureLogs(t)

	ln := &fakeListener{results: make(chan acceptResult, 1)}
	ln.results <- acceptResult{err: syscall.Errno(7654321)}
	close(ln.results) // second Accept: net.ErrClosed -> serve returns

	srv := &Server[testPayload]{Queue: NewQueue[testPayload](1)}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); srv.serve(ln) }()
	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return on net.ErrClosed")
	}

	var warns []slog.Record
	for _, r := range rec.snapshot() {
		if r.Level == slog.LevelWarn && strings.Contains(r.Message, "trigger.socket.accept_failed") {
			warns = append(warns, r)
		}
	}
	if len(warns) != 1 {
		t.Fatalf("accept-failure warnings = %d, want 1", len(warns))
	}
	var reason string
	warns[0].Attrs(func(a slog.Attr) bool {
		if a.Key == "reason" {
			reason = a.Value.String()
		}
		return true
	})
	if want := "errno 7654321"; reason != want {
		t.Errorf("accept warning reason = %q, want %q", reason, want)
	}
}

// TestReadFrame pins the request frame: the bytes through the first newline,
// or to the end of a stream with none, at most maxRequestBytes with the
// newline, and errNoRequest for an empty stream.
func TestReadFrame(t *testing.T) {
	t.Parallel()
	body := func(n int) string { return strings.Repeat("a", n) }
	for _, tc := range []struct {
		err  error
		name string
		in   string
		want string
	}{
		{name: "empty stream", err: errNoRequest},
		{name: "one line", in: "{}\n", want: "{}\n"},
		{name: "no newline before the end", in: "{}", want: "{}"},
		{name: "bytes after the newline", in: "{}\n{}\n", want: "{}\n"},
		{name: "a line at the cap", in: body(maxRequestBytes-1) + "\n", want: body(maxRequestBytes-1) + "\n"},
		{name: "a line past the cap", in: body(maxRequestBytes) + "\n", err: errRequestTooLarge},
		{name: "the cap with no newline", in: body(maxRequestBytes), want: body(maxRequestBytes)},
		{name: "past the cap with no newline", in: body(maxRequestBytes + 1), err: errRequestTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := readFrame(strings.NewReader(tc.in))
			if !errors.Is(err, tc.err) || (tc.err == nil && err != nil) {
				t.Errorf("readFrame err = %v, want %v", err, tc.err)
			}
			if string(got) != tc.want {
				t.Errorf("readFrame = %d bytes, want %d", len(got), len(tc.want))
			}
		})
	}
}

// TestServer_RefusesAnUndecodableLine pins the decode of a frame: a line
// with anything but white space after its first value, or with invalid
// UTF-8, is refused as undecodable, before anything is queued.
func TestServer_RefusesAnUndecodableLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, send string }{
		{name: "stray text", send: `{"repos":["a"]} junk` + "\n"},
		{name: "a second value", send: "{} {}\n"},
		{name: "invalid UTF-8", send: "{\"repos\":[\"a\xffb\"]}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sock := startTestServer(t, runOK)
			conn, err := net.DialTimeout("unix", sock, time.Second)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if _, err := conn.Write([]byte(tc.send)); err != nil {
				t.Fatalf("write request: %v", err)
			}
			if ev := nextEvent(t, json.NewDecoder(conn)); ev.Kind != EventDone || ev.OK || ev.Refusal != RefusalUndecodable || ev.Reason != "undecodable request" {
				t.Errorf("first event = %+v, want done ok=false with reason %q", ev, "undecodable request")
			}
		})
	}
}

// TestServer_AcceptsARequestEndedByTheStream pins the other frame end: a
// client that sends its value with no newline and closes its write side is
// still queued.
func TestServer_AcceptsARequestEndedByTheStream(t *testing.T) {
	t.Parallel()
	sock := startTestServer(t, runOK)
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Write([]byte("{}")); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatalf("half-close: %v", err)
	}
	if ev := nextEvent(t, json.NewDecoder(conn)); ev.Kind != EventQueued {
		t.Errorf("first event = %+v, want queued", ev)
	}
}

// TestServer_CapsTheRequestLineWithItsNewline pins the cap at the socket: a
// request line of exactly 8 MiB with its newline is queued, and one a byte
// longer is refused as undecodable.
func TestServer_CapsTheRequestLineWithItsNewline(t *testing.T) {
	t.Parallel()
	const documentedCap = 8 << 20
	// line is a valid request of n bytes, its newline included.
	line := func(n int) []byte {
		const shell = `{"repos":[""]}` + "\n"
		return []byte(`{"repos":["` + strings.Repeat("a", n-len(shell)) + `"]}` + "\n")
	}
	for _, tc := range []struct {
		name   string
		n      int
		queued bool
	}{
		{name: "at the cap", n: documentedCap, queued: true},
		{name: "a byte over", n: documentedCap + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sock := startTestServer(t, runOK)
			conn, err := net.DialTimeout("unix", sock, time.Second)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if _, err := conn.Write(line(tc.n)); err != nil {
				t.Fatalf("write request: %v", err)
			}
			ev := nextEvent(t, json.NewDecoder(conn))
			switch {
			case tc.queued && ev.Kind != EventQueued:
				t.Errorf("first event = %+v, want queued", ev)
			case !tc.queued && (ev.Kind != EventDone || ev.OK || ev.Refusal != RefusalUndecodable || ev.Reason != "undecodable request"):
				t.Errorf("first event = %+v, want done ok=false with reason %q", ev, "undecodable request")
			}
		})
	}
}

// eofPayload is a payload type whose decode fails with a wrapped io.EOF, as
// a nested decoder given an empty value can.
type eofPayload struct{}

func (*eofPayload) UnmarshalJSON([]byte) error { return fmt.Errorf("nested: %w", io.EOF) }

// TestServer_RefusesADecoderEOF pins that only a connection that sent nothing
// goes unanswered: a payload decode that fails with io.EOF is refused as
// undecodable.
func TestServer_RefusesADecoderEOF(t *testing.T) {
	t.Parallel()
	ln, sock := listenTestSocket(t)
	served := serveBackground(&Server[eofPayload]{Queue: NewQueue[eofPayload](1)}, ln)
	t.Cleanup(func() {
		_ = ln.Close()
		<-served
	})
	dec := rawRequest(t, sock, struct{}{})
	if ev := nextEvent(t, dec); ev.Kind != EventDone || ev.OK || ev.Refusal != RefusalUndecodable || ev.Reason != "undecodable request" {
		t.Errorf("first event = %+v, want done ok=false with reason %q", ev, "undecodable request")
	}
}
