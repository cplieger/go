package sse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// withAdmitHook observes every admission through the unexported seam.
func withAdmitHook(fn func(err error)) Option {
	return func(c *config) error {
		c.onAdmit = fn
		return nil
	}
}

// probeEntry is one step of a stream as the probe saw it, in order.
type probeEntry struct {
	kind string // "admit", "write", "flush" or "cancel"
	err  error
	data string
}

// streamProbe is a ResponseWriter that logs admissions, Writes, Flushes and
// the test's cancel in one order. A Write is delivered to the client only by
// a Flush that succeeds. It can block the first Write blockWrite matches
// until release is closed, and the first Flush blockFlush matches until its
// write deadline, which it then reports, as a socket whose peer stopped
// reading does.
type streamProbe struct {
	mu         sync.Mutex
	header     http.Header
	headers    int
	log        []probeEntry
	pending    bytes.Buffer
	delivered  bytes.Buffer
	deadline   time.Time
	blockWrite func(p []byte) bool
	blockFlush func(pending []byte) bool
	// blockedArmed is the deadline the blocked Flush saw: positive when one
	// was armed in the future, so a zero deadline cannot pass as a timeout.
	blockedArmed time.Duration
	// fail answers errPeerGone to every Write it matches, cancelling the
	// request's context first when cancelOnFail is set, as net/http does.
	fail         func(p []byte) bool
	cancelOnFail bool
	release      chan struct{}
	cancel       context.CancelFunc
	// afterAdmit runs after the n-th admission (from 0) that answered nil.
	afterAdmit func(n int)
	admitted   int
}

func newStreamProbe() *streamProbe {
	return &streamProbe{header: http.Header{}, release: make(chan struct{})}
}

func (p *streamProbe) Header() http.Header { return p.header }

func (p *streamProbe) WriteHeader(int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.headers++
}

func (p *streamProbe) Write(b []byte) (int, error) {
	p.mu.Lock()
	block := p.blockWrite != nil && p.blockWrite(b)
	if block {
		p.blockWrite = nil
	}
	p.mu.Unlock()
	if block {
		<-p.release
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, probeEntry{kind: "write", data: string(b)})
	if p.fail != nil && p.fail(b) {
		if p.cancelOnFail {
			p.cancel()
			p.log = append(p.log, probeEntry{kind: "cancel"})
		}
		return 0, errPeerGone
	}
	return p.pending.Write(b)
}

var errPeerGone = errors.New("write: broken pipe")

func (p *streamProbe) Flush() { _ = p.FlushError() }

func (p *streamProbe) FlushError() error {
	p.mu.Lock()
	block := p.blockFlush != nil && p.blockFlush(p.pending.Bytes())
	if block {
		p.blockFlush = nil
	}
	deadline := p.deadline
	if block && !deadline.IsZero() {
		p.blockedArmed = time.Until(deadline)
	}
	p.mu.Unlock()
	if block {
		time.Sleep(time.Until(deadline))
		return os.ErrDeadlineExceeded
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, probeEntry{kind: "flush"})
	p.delivered.Write(p.pending.Bytes())
	p.pending.Reset()
	return nil
}

func (p *streamProbe) SetWriteDeadline(t time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deadline = t
	return nil
}

func (*streamProbe) SetReadDeadline(time.Time) error { return nil }

// admit is the hub's admission hook.
func (p *streamProbe) admit(err error) {
	p.mu.Lock()
	p.log = append(p.log, probeEntry{kind: "admit", err: err})
	n, after := p.admitted, p.afterAdmit
	if err == nil {
		p.admitted++
	}
	p.mu.Unlock()
	if err == nil && after != nil {
		after(n)
	}
}

// cancelNow cancels the request's context and logs the instant.
func (p *streamProbe) cancelNow() {
	p.cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, probeEntry{kind: "cancel"})
}

// blocks is what the client holds, one string per block, terminator dropped.
func (p *streamProbe) blocks() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := strings.TrimSuffix(p.delivered.String(), "\n\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n\n")
}

func (p *streamProbe) entries() []probeEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log)
}

// wrote reports whether any Write carried sub.
func (p *streamProbe) wrote(sub string) bool {
	return slices.ContainsFunc(p.entries(), func(e probeEntry) bool {
		return e.kind == "write" && strings.Contains(e.data, sub)
	})
}

// checkAdmissions is the admission oracle: it fails on a frame admitted after
// the cancel, and on a Write whose bytes belong to no frame admitted before it
// (every frame is one Write).
func checkAdmissions(t *testing.T, log []probeEntry) {
	t.Helper()
	admitted, writes, cancelled := 0, 0, false
	for _, e := range log {
		switch e.kind {
		case "cancel":
			cancelled = true
		case "admit":
			if e.err == nil {
				if cancelled {
					t.Errorf("a frame was admitted after the cancel (admission %d)", admitted)
				}
				admitted++
			}
		case "write":
			if writes >= admitted {
				t.Errorf("Write %d (%q) belongs to no frame admitted before it", writes, e.data)
			}
			writes++
		}
	}
}

// writesAfterCancel are the Writes that began after the cancel.
func writesAfterCancel(log []probeEntry) []string {
	var out []string
	cancelled := false
	for _, e := range log {
		switch {
		case e.kind == "cancel":
			cancelled = true
		case e.kind == "write" && cancelled:
			out = append(out, e.data)
		}
	}
	return out
}

// departure is the one disconnected event's cause, failing the test when
// there is not exactly one connected and one disconnected event.
func (l *presenceLog) departure(t *testing.T) PresenceCause {
	t.Helper()
	evs := l.all()
	if len(evs) != 2 || evs[0].Kind != PresenceConnected || evs[1].Kind != PresenceDisconnected {
		t.Fatalf("presence = %+v, want one connected then one disconnected", evs)
	}
	return evs[1].Cause
}

// recheck is one Serve under a cancellable context into a probe, inside the
// caller's synctest bubble.
type recheck struct {
	h        *Hub
	p        *streamProbe
	presence *presenceLog
	served   chan struct{}
}

func newRecheck(t *testing.T, opts ...Option) *recheck {
	t.Helper()
	rc := &recheck{p: newStreamProbe(), presence: &presenceLog{}, served: make(chan struct{})}
	base := []Option{withEpoch(testEpoch), WithPresence(rc.presence.record), withAdmitHook(rc.p.admit)}
	rc.h = mustNew(t, append(base, opts...)...)
	return rc
}

// serve starts Serve under grant with hdr's request headers.
func (rc *recheck) serve(t *testing.T, grant Scope, hdr http.Header, opts ...ServeOption) {
	ctx, cancel := context.WithCancel(t.Context())
	rc.p.cancel = cancel
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", nil)
	for k, v := range hdr {
		r.Header[http.CanonicalHeaderKey(k)] = v
	}
	go func() {
		defer close(rc.served)
		rc.h.Serve(rc.p, r, grant, opts...)
	}()
}

// cancelAndRelease cancels the context, then unblocks the blocked Write and
// waits for Serve to return.
func (rc *recheck) cancelAndRelease() {
	rc.p.cancelNow()
	close(rc.p.release)
	<-rc.served
}

func blockOn(sub string) func(p []byte) bool {
	return func(p []byte) bool { return bytes.Contains(p, []byte(sub)) }
}

func dataBlock(data string) string { return "data: " + data }

// blockData strips each block to its data: lines, so the replay and live
// frames compare without their ids.
func blockData(blocks []string) []string {
	out := make([]string, len(blocks))
	for i, b := range blocks {
		var lines []string
		for line := range strings.SplitSeq(b, "\n") {
			if strings.HasPrefix(line, "data: ") || strings.HasPrefix(line, "retry: ") {
				lines = append(lines, line)
			}
		}
		out[i] = strings.Join(lines, "\n")
	}
	return out
}

func isHello(block string) bool { return strings.Contains(block, "event: "+helloEvent) }

// Frames queued behind a write blocked in the drain when the context is
// cancelled are never admitted.
func TestRecheck_queuedFramesBehindABlockedDrainWriteAreDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		rc.p.blockWrite = blockOn(dataBlock("one"))
		rc.serve(t, All(), nil)
		synctest.Wait()
		publishOn(t, rc.h, "", "one")
		synctest.Wait()
		publishOn(t, rc.h, "", "two")
		publishOn(t, rc.h, "", "three")
		rc.cancelAndRelease()

		got := rc.p.blocks()
		if len(got) != 3 || !isHello(got[1]) || blockData(got)[2] != dataBlock("one") {
			t.Errorf("client holds %q, want the retry field, the hello and the first frame", got)
		}
		checkAdmissions(t, rc.p.entries())
		if cause := rc.presence.departure(t); cause != PresenceClosed {
			t.Errorf("cause = %q, want %q", cause, PresenceClosed)
		}
	})
}

// dueAtCancel runs fn's setup against a stream blocked in the Write of a
// first frame, then cancels and releases it, as often as it takes for the
// stream's select to see both its due case and the cancel ready together.
func dueAtCancel(t *testing.T, opts []Option, grant Scope, hdr http.Header, serveOpts []ServeOption, due func(rc *recheck), check func(t *testing.T, rc *recheck)) {
	t.Helper()
	for i := range 16 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rc := newRecheck(t, opts...)
				rc.p.blockWrite = blockOn(dataBlock("one"))
				rc.serve(t, grant, hdr, serveOpts...)
				synctest.Wait()
				publishOn(t, rc.h, "a", "one")
				synctest.Wait()
				due(rc)
				synctest.Wait()
				rc.cancelAndRelease()
				checkAdmissions(t, rc.p.entries())
				check(t, rc)
				if cause := rc.presence.departure(t); cause != PresenceClosed {
					t.Errorf("cause = %q, want %q", cause, PresenceClosed)
				}
			})
		})
	}
}

// A keepalive due on an idle stream at the cancel is not written.
func TestRecheck_keepaliveDueAtTheCancelIsNotWritten(t *testing.T) {
	const keepalive = 10 * time.Second
	dueAtCancel(t, []Option{WithKeepalive(keepalive)}, All(), nil, nil,
		func(*recheck) { time.Sleep(keepalive) },
		func(t *testing.T, rc *recheck) {
			if rc.p.wrote("event: " + defaultKeepaliveEvent) {
				t.Error("a keepalive was written after the cancel")
			}
		})
}

// A position mark due at the cancel is not written.
func TestRecheck_markDueAtTheCancelIsNotWritten(t *testing.T) {
	dueAtCancel(t, []Option{WithKeepalive(time.Hour)}, Topics("a", "b"), http.Header{scopeHeader: {`["a"]`}},
		[]ServeOption{WithRequestScope("p")},
		func(rc *recheck) {
			publishOn(t, rc.h, "b", "elsewhere")
			time.Sleep(2 * scopeMarkInterval)
		},
		func(t *testing.T, rc *recheck) {
			for _, e := range rc.p.entries() {
				if e.kind == "write" && !strings.Contains(e.data, "data:") && !strings.HasPrefix(e.data, "retry:") {
					t.Errorf("a position mark was written: %q", e.data)
				}
			}
		})
}

// Shutdown signalled at the cancel writes no sse:reset.
func TestRecheck_shutdownAtTheCancelWritesNoReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		rc.p.blockWrite = blockOn(dataBlock("one"))
		rc.serve(t, All(), nil)
		synctest.Wait()
		publishOn(t, rc.h, "", "one")
		synctest.Wait()
		shut := make(chan error, 1)
		go func() { shut <- rc.h.Shutdown(t.Context()) }()
		synctest.Wait()
		rc.cancelAndRelease()
		if err := <-shut; err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if rc.p.wrote(resetEvent) {
			t.Error("sse:reset was written after the cancel")
		}
		checkAdmissions(t, rc.p.entries())
		if cause := rc.presence.departure(t); cause != PresenceClosed {
			t.Errorf("cause = %q, want %q", cause, PresenceClosed)
		}
	})
}

// A connect hook's Event after the cancel writes nothing, and the
// departure is closed whatever the hook returns.
func TestRecheck_hookEventAfterTheCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		var hookErr error
		rc.serve(t, All(), nil, WithOnConnect(func(w *Writer, _ Hello) error {
			rc.p.cancelNow()
			hookErr = w.Event("state", []byte("late"))
			return hookErr
		}))
		<-rc.served
		if !errors.Is(hookErr, context.Canceled) {
			t.Errorf("Event = %v, want context.Canceled", hookErr)
		}
		if rc.p.wrote("late") {
			t.Error("the hook's frame was written after the cancel")
		}
		checkAdmissions(t, rc.p.entries())
		if cause := rc.presence.departure(t); cause != PresenceClosed {
			t.Errorf("cause = %q, want %q", cause, PresenceClosed)
		}
	})
}

// A hook that retries a failed Event after the cancel and returns the
// refusal departs closed: the error it returned is the refusal's.
func TestRecheck_hookReturningARefusedRetryIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		rc.p.fail = blockOn("first")
		rc.serve(t, All(), nil, WithOnConnect(func(w *Writer, _ Hello) error {
			if err := w.Event("state", []byte("first")); err == nil {
				t.Error("the probe's failing Write answered nil")
			}
			rc.p.cancelNow()
			return w.Event("state", []byte("retry"))
		}))
		<-rc.served
		if cause := rc.presence.departure(t); cause != PresenceClosed {
			t.Errorf("cause = %q, want %q", cause, PresenceClosed)
		}
	})
}

// A drain whose later frame is refused keeps the refusal as its end when
// the admitted frames' flush then fails.
func TestRecheck_refusalBeforeAFailedFlushIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		const one = 3 // after the retry field, the hello and "zero"
		rc.p.blockWrite = blockOn(dataBlock("zero"))
		rc.p.blockFlush = blockOn(dataBlock("one"))
		rc.p.afterAdmit = func(n int) {
			if n == one {
				rc.p.cancelNow()
			}
		}
		rc.serve(t, All(), nil)
		synctest.Wait()
		publishOn(t, rc.h, "", "zero")
		synctest.Wait()
		publishOn(t, rc.h, "", "one")
		publishOn(t, rc.h, "", "two")
		close(rc.p.release)
		<-rc.served
		if rc.p.wrote(dataBlock("two")) {
			t.Error("the frame behind the cancel was written")
		}
		checkAdmissions(t, rc.p.entries())
		if cause := rc.presence.departure(t); cause != PresenceClosed {
			t.Errorf("cause = %q, want %q", cause, PresenceClosed)
		}
	})
}

// Serve on a context already done writes nothing and subscribes nothing.
func TestRecheck_serveOnADoneContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		audiences := audienceCount(rc.h)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", nil)
		rc.h.Serve(rc.p, r, Topics("fresh"))

		if rc.p.headers != 0 || len(rc.p.entries()) != 0 || len(rc.p.header) != 0 {
			t.Errorf("writer saw %d WriteHeader, log %+v, header %v; want nothing", rc.p.headers, rc.p.entries(), rc.p.header)
		}
		if n := rc.h.ClientCount(); n != 0 {
			t.Errorf("ClientCount = %d, want 0", n)
		}
		if n := audienceCount(rc.h); n != audiences {
			t.Errorf("audiences = %d, want %d: the grant was subscribed", n, audiences)
		}
		if evs := rc.presence.all(); len(evs) != 0 {
			t.Errorf("presence = %+v, want none", evs)
		}
	})
}

// A replay is admitted frame by frame.
func TestRecheck_replayIsAdmittedFrameByFrame(t *testing.T) {
	run := func(t *testing.T, block string, slow bool) *recheck {
		rc := newRecheck(t, WithReplay(8), WithReplayTTL(replayTTL), WithClientBuffer(1))
		for _, d := range []string{"zero", "one", "two", "three"} {
			publishOn(t, rc.h, "", d)
		}
		rc.p.blockWrite = blockOn(block)
		rc.serve(t, All(), lastEventID(Cursor{Epoch: testEpoch, Offset: 1}.String()))
		synctest.Wait()
		if slow {
			publishOn(t, rc.h, "", "four")
			publishOn(t, rc.h, "", "five")
		}
		rc.cancelAndRelease()
		checkAdmissions(t, rc.p.entries())
		if evs := rc.presence.all(); len(evs) != 0 {
			t.Errorf("presence = %+v, want none: the handshake did not finish", evs)
		}
		return rc
	}
	t.Run("blocked in the first replay frame", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rc := run(t, dataBlock("one"), false)
			got := rc.p.blocks()
			if len(got) != 3 || !isHello(got[1]) || blockData(got)[2] != dataBlock("one") {
				t.Errorf("client holds %q, want the retry field, the hello and the first replay frame", got)
			}
			if rc.p.wrote(dataBlock("two")) {
				t.Error("the second replay frame's Write began")
			}
		})
	})
	t.Run("blocked in the retry field", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rc := run(t, "retry:", false)
			if got := rc.p.blocks(); len(got) != 1 || !strings.HasPrefix(got[0], "retry:") {
				t.Errorf("client holds %q, want the retry field only", got)
			}
			if rc.p.wrote(helloEvent) {
				t.Error("the hello followed the cancel")
			}
		})
	})
	t.Run("reset as slow while blocked, then cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rc := run(t, dataBlock("one"), true)
			if rc.p.wrote(resetEvent) {
				t.Error("sse:reset was written after the cancel")
			}
		})
	})
}

// A frame queued while a keepalive's Write is blocked, then cancelled,
// is never admitted.
func TestRecheck_frameQueuedBehindABlockedKeepalive(t *testing.T) {
	const keepalive = 10 * time.Second
	for i := range 16 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rc := newRecheck(t, WithKeepalive(keepalive))
				rc.p.blockWrite = blockOn("event: " + defaultKeepaliveEvent)
				rc.serve(t, All(), nil)
				time.Sleep(keepalive)
				synctest.Wait()
				publishOn(t, rc.h, "", "queued")
				rc.cancelAndRelease()
				if rc.p.wrote("queued") {
					t.Error("the queued frame was written")
				}
				checkAdmissions(t, rc.p.entries())
				if cause := rc.presence.departure(t); cause != PresenceClosed {
					t.Errorf("cause = %q, want %q", cause, PresenceClosed)
				}
			})
		})
	}
}

// A cancel right after a frame's admission lets that frame finish and
// admits nothing behind it.
func TestRecheck_cancelAfterAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rc := newRecheck(t)
		const firstLive = 2 // after the retry field and the hello
		rc.p.afterAdmit = func(n int) {
			if n == firstLive {
				publishOn(t, rc.h, "", "two")
				rc.p.cancelNow()
			}
		}
		rc.serve(t, All(), nil)
		synctest.Wait()
		publishOn(t, rc.h, "", "one")
		<-rc.served

		got := rc.p.blocks()
		if len(got) != 3 || blockData(got)[2] != dataBlock("one") {
			t.Errorf("client holds %q, want the handshake and the admitted frame", got)
		}
		if rc.p.wrote(dataBlock("two")) {
			t.Error("the frame queued behind the admitted one was written")
		}
		checkAdmissions(t, rc.p.entries())
		if cause := rc.presence.departure(t); cause != PresenceClosed {
			t.Errorf("cause = %q, want %q", cause, PresenceClosed)
		}
	})
}

// A flush blocked at the cancel ends the stream within the write
// timeout, and nothing behind it is admitted; the admitted frame's failed
// flush makes the departure dead.
func TestRecheck_blockedFlushEndsWithinTheWriteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const writeTimeout = 20 * time.Second
		rc := newRecheck(t, WithKeepalive(10*time.Second), WithWriteTimeout(writeTimeout))
		rc.p.blockFlush = func(pending []byte) bool { return bytes.Contains(pending, []byte(dataBlock("one"))) }
		rc.serve(t, All(), nil)
		synctest.Wait()
		publishOn(t, rc.h, "", "one")
		synctest.Wait()
		start := time.Now()
		publishOn(t, rc.h, "", "two")
		rc.p.cancelNow()
		<-rc.served
		if d := time.Since(start); d > writeTimeout+time.Second {
			t.Errorf("Serve returned %v after the cancel, want within %v", d, writeTimeout+time.Second)
		}
		if armed := rc.p.blockedArmed; armed <= 0 || armed > writeTimeout {
			t.Errorf("the blocked flush ran under a deadline %v ahead, want one armed within %v", armed, writeTimeout)
		}
		log := rc.p.entries()
		if w := writesAfterCancel(log); len(w) != 0 {
			t.Errorf("Writes began after the cancel: %q", w)
		}
		checkAdmissions(t, log)
		if evs := rc.presence.all(); len(evs) != 2 || evs[1].Cause != PresenceDead || evs[1].Write != PresenceWriteFrame {
			t.Errorf("presence = %+v, want a dead departure on the frame write", evs)
		}
	})
}

// A write admitted while the context was live that fails is dead, or the
// reset's cause with write=reset, whether or not the failure then cancels the
// request's context, and no sse:reset Write begins after a cancel.
func TestRecheck_failedLiveWriteIsNotClosed(t *testing.T) {
	everyWrite := func([]byte) bool { return true }
	for _, cancelOnFail := range []bool{false, true} {
		t.Run(fmt.Sprintf("frame write fails, cancel %v", cancelOnFail), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rc := newRecheck(t)
				rc.p.fail, rc.p.cancelOnFail = blockOn(dataBlock("one")), cancelOnFail
				rc.serve(t, All(), nil)
				synctest.Wait()
				publishOn(t, rc.h, "", "one")
				<-rc.served
				checkAdmissions(t, rc.p.entries())
				evs := rc.presence.all()
				if len(evs) != 2 || evs[1].Cause != PresenceDead || evs[1].Write != PresenceWriteFrame {
					t.Errorf("presence = %+v, want a dead departure on the frame write", evs)
				}
			})
		})
		t.Run(fmt.Sprintf("shutdown while blocked, then the writes fail, cancel %v", cancelOnFail), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rc := newRecheck(t)
				rc.p.blockWrite = blockOn(dataBlock("one"))
				rc.serve(t, All(), nil)
				synctest.Wait()
				rc.p.mu.Lock()
				rc.p.fail, rc.p.cancelOnFail = everyWrite, cancelOnFail
				rc.p.mu.Unlock()
				publishOn(t, rc.h, "", "one")
				synctest.Wait()
				shut := make(chan error, 1)
				go func() { shut <- rc.h.Shutdown(t.Context()) }()
				synctest.Wait()
				close(rc.p.release)
				<-rc.served
				if err := <-shut; err != nil {
					t.Fatalf("Shutdown: %v", err)
				}
				log := rc.p.entries()
				checkAdmissions(t, log)
				if w := writesAfterCancel(log); len(w) != 0 {
					t.Errorf("Writes began after the cancel: %q", w)
				}
				evs := rc.presence.all()
				if len(evs) != 2 || evs[1].Cause != PresenceShutdown || evs[1].Write != PresenceWriteReset {
					t.Errorf("presence = %+v, want a shutdown departure whose reset write failed", evs)
				}
			})
		})
	}
}
