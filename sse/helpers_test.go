package sse

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const testEpoch = "3f9a1c0e7b2d4a58"

// withEpoch pins the epoch through the unexported seam.
func withEpoch(epoch string) Option {
	return func(c *config) error {
		c.epoch = epoch
		return nil
	}
}

// withNow pins the ring's clock through the unexported seam.
func withNow(now func() time.Time) Option {
	return func(c *config) error {
		c.now = now
		return nil
	}
}

// mustNew is New for a test's own fixture with its All() audience created,
// so frames published before the first connection reach its ring; a refusal
// is a setup failure.
func mustNew(t testing.TB, opts ...Option) *Hub {
	t.Helper()
	h := bareHub(t, opts...)
	h.Position(All())
	return h
}

// bareHub is New with no audience.
func bareHub(t testing.TB, opts ...Option) *Hub {
	t.Helper()
	h, err := New(opts...)
	if err != nil {
		t.Fatalf("Setup: New: %v", err)
	}
	return h
}

// logBuffer is a bytes.Buffer safe to read while stream goroutines still log.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog returns a Debug-level text logger writing into the returned buffer.
func captureLog() (*slog.Logger, *logBuffer) {
	buf := &logBuffer{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// captureJSON is captureLog with a JSON line for each record, for recordsOf.
func captureJSON() (*slog.Logger, *logBuffer) {
	buf := &logBuffer{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// recordsOf is the fields of each record in log whose message is exactly name.
func recordsOf(t *testing.T, log *logBuffer, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(log.String()) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("the log line %q is no JSON: %v", line, err)
		}
		if r["msg"] == name {
			out = append(out, r)
		}
	}
	return out
}

// replayTTL is a TTL above the floor at every keepalive the tests use.
const replayTTL = 10 * time.Minute

// dataOfFrameSize returns Data such that an unnamed frame with an id of the
// given digit count encodes to exactly size bytes; Publish sizes a frame at
// digits(MaxOffset).
func dataOfFrameSize(size, offsetDigits int) []byte {
	return bytes.Repeat([]byte{'x'}, size-frameSize(0, [][]byte{nil}, 0)-idLineBytes(offsetDigits))
}

// mustDigestHandler builds h's digest handler for a test, failing it on a
// configuration error.
func mustDigestHandler(t testing.TB, h *Hub, resolve Resolver, opts ...DigestOption) http.Handler {
	t.Helper()
	handler, err := h.DigestHandler(allGrant, resolve, opts...)
	if err != nil {
		t.Fatalf("DigestHandler: %v", err)
	}
	return handler
}

// allGrant is a DigestHandler grant function for a hub whose every principal
// reads every topic.
func allGrant(*http.Request) Scope { return All() }

// grantReq is the subscription a Serve call under grant asks for.
func grantReq(grant Scope) subRequest {
	return subRequest{grant: grant, scope: grant}
}

// leave ends what subscribe began, as Serve does.
func leave(h *Hub, c *client) {
	h.unsubscribe(c)
	h.leave()
}

// liveRecorder is a ResponseRecorder whose deadline setters accept and
// enforce nothing, the shape of ssetest.Recorder, which these internal tests
// cannot import.
type liveRecorder struct{ *httptest.ResponseRecorder }

func newLiveRecorder() *liveRecorder {
	return &liveRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func (*liveRecorder) SetWriteDeadline(time.Time) error { return nil }
func (*liveRecorder) SetReadDeadline(time.Time) error  { return nil }

// serveLive serves r on h into a liveRecorder inside the caller's synctest
// bubble, cancels the request once the stream is idle, and returns the
// recorder after Serve returned.
func serveLive(t *testing.T, h *Hub, r *http.Request, opts ...ServeOption) *liveRecorder {
	t.Helper()
	rec := newLiveRecorder()
	ctx, cancel := context.WithCancel(r.Context())
	served := make(chan struct{})
	go func() {
		defer close(served)
		h.Serve(rec, r.WithContext(ctx), All(), opts...)
	}()
	synctest.Wait()
	cancel()
	<-served
	return rec
}
