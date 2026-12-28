package sse

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestNew_refusalMatrix(t *testing.T) {
	tests := []struct {
		name    string
		opts    []Option
		wantErr bool
	}{
		{name: "SubMillisecondKeepalive", opts: []Option{WithKeepalive(500 * time.Microsecond)}, wantErr: true},
		{name: "ZeroClientBuffer", opts: []Option{WithClientBuffer(0)}, wantErr: true},
		{name: "WriteTimeoutEqualsKeepalive", opts: []Option{WithKeepalive(time.Second), WithWriteTimeout(time.Second)}, wantErr: true},
		{name: "WriteTimeoutOneMillisecondAbove", opts: []Option{WithKeepalive(time.Second), WithWriteTimeout(time.Second + time.Millisecond)}},
		{name: "ReplyCapAboveRing", opts: []Option{WithReplay(16), WithReplayTTL(replayTTL), WithReplyMaxEvents(17)}, wantErr: true},
		{name: "ReplyCapEqualsRing", opts: []Option{WithReplay(16), WithReplayTTL(replayTTL), WithReplyMaxEvents(16)}},
		{name: "NegativeReplyCap", opts: []Option{WithReplyMaxEvents(-1)}, wantErr: true},
		{name: "RingWithoutTTL", opts: []Option{WithReplay(16)}, wantErr: true},
		{name: "ZeroTTL", opts: []Option{WithReplayTTL(0)}, wantErr: true},
		{name: "TTLBelowALongRetry", opts: []Option{WithReconnectDelay(30 * time.Second), WithKeepalive(time.Second), WithReplayTTL(45 * time.Second)}, wantErr: true},
		{name: "TTLOfALongRetry", opts: []Option{WithReplayTTL(45*time.Second + 500*time.Millisecond), WithKeepalive(time.Second), WithReconnectDelay(30 * time.Second)}},
		{name: "LineFeedKeepaliveName", opts: []Option{WithKeepaliveEvent("beat\nid: 9")}, wantErr: true},
		{name: "CarriageReturnKeepaliveName", opts: []Option{WithKeepaliveEvent("beat\rid: 9")}, wantErr: true},
		{name: "MessageKeepaliveName", opts: []Option{WithKeepaliveEvent("message")}, wantErr: true},
		{name: "HelloKeepaliveName", opts: []Option{WithKeepaliveEvent("sse:hello")}, wantErr: true},
		{name: "InvalidUTF8KeepaliveName", opts: []Option{WithKeepaliveEvent("beat\xff")}, wantErr: true},
		{name: "EmptyKeepaliveName", opts: []Option{WithKeepaliveEvent("")}},
		{name: "InvalidUTF8Build", opts: []Option{WithBuild("v1\xff")}, wantErr: true},
		{name: "EmptyBuild", opts: []Option{WithBuild("")}},
		{name: "BuildOverflowsHello", opts: []Option{WithBuild(strings.Repeat("b", MaxFrameBytes))}, wantErr: true},
		{name: "BuildWithinHello", opts: []Option{WithBuild(strings.Repeat("b", MaxFrameBytes-1024))}},
		{name: "KeepaliveNameOverflowsHello", opts: []Option{WithKeepaliveEvent(strings.Repeat("k", MaxFrameBytes))}, wantErr: true},
		{name: "NegativeRing", opts: []Option{WithReplay(-1)}, wantErr: true},
		{name: "ByteCapBelowOneFrame", opts: []Option{WithReplayMaxBytes(MaxFrameBytes - 1)}, wantErr: true},
		{name: "ByteCapOfOneFrame", opts: []Option{WithReplayMaxBytes(MaxFrameBytes)}},
		{name: "ZeroReconnectDelay", opts: []Option{WithReconnectDelay(0)}, wantErr: true},
		{name: "NegativeMaxClientsClamps", opts: []Option{WithMaxClients(-4)}},
		{name: "NilOptionSkipped", opts: []Option{nil}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, err := New(tt.opts...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("New(%s) error = %v, want error %v", tt.name, err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrConfig) {
				t.Errorf("New(%s) error = %v, want it to wrap ErrConfig", tt.name, err)
			}
			if err == nil && h == nil {
				t.Errorf("New(%s) = nil hub with nil error", tt.name)
			}
		})
	}
}

// TestNew_refusalsCarryNoOperand holds every configuration refusal to fixed
// text. The numbers are the caller's own, New's error is text an application
// may log, and MustNew turns it into a panic value, so a refusal names the
// option and the rule and never the value passed.
func TestNew_refusalsCarryNoOperand(t *testing.T) {
	const pfx = "sse: incoherent configuration: "
	frameCap := strconv.Itoa(MaxFrameBytes)
	for _, tc := range []struct {
		name string
		opts []Option
		want string
	}{
		{"negativeRing", []Option{WithReplay(-4242)}, "WithReplay is negative"},
		{"ringWithoutTTL", []Option{WithReplay(4242)}, "WithReplay requires WithReplayTTL"},
		{"negativeTTL", []Option{WithReplayTTL(-4242 * time.Millisecond)}, "WithReplayTTL is not positive"},
		{"ttlBelowFloor", []Option{WithReplay(8), WithReplayTTL(4242 * time.Microsecond)}, "WithReplayTTL is below the longest a client can be away at WithKeepalive and WithReconnectDelay"},
		{"byteCapBelowOneFrame", []Option{WithReplayMaxBytes(4242)}, "WithReplayMaxBytes is below MaxFrameBytes (" + frameCap + ")"},
		{"negativeReplyCap", []Option{WithReplyMaxEvents(-4242)}, "WithReplyMaxEvents is negative"},
		{"replyCapAboveRing", []Option{WithReplay(8), WithReplayTTL(replayTTL), WithReplyMaxEvents(4242)}, "WithReplyMaxEvents exceeds WithReplay"},
		{"zeroClientBuffer", []Option{WithClientBuffer(-4242)}, "WithClientBuffer is not positive"},
		{"subMillisecondKeepalive", []Option{WithKeepalive(4242 * time.Nanosecond)}, "WithKeepalive is below 1ms"},
		{"writeTimeoutBelowKeepalive", []Option{WithKeepalive(4242 * time.Millisecond), WithWriteTimeout(4242 * time.Microsecond)}, "WithWriteTimeout must exceed WithKeepalive"},
		{"subMillisecondReconnectDelay", []Option{WithReconnectDelay(4242 * time.Nanosecond)}, "WithReconnectDelay is below 1ms"},
		{"buildOverflowsHello", []Option{WithBuild(strings.Repeat("b", MaxFrameBytes))}, "the hello with WithBuild and WithKeepaliveEvent as set can reach above MaxFrameBytes (" + frameCap + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.opts...)
			if err == nil || !errors.Is(err, ErrConfig) {
				t.Fatalf("New = %v, want a refusal wrapping ErrConfig", err)
			}
			if got := err.Error(); got != pfx+tc.want {
				t.Errorf("New error = %q, want %q", got, pfx+tc.want)
			}
		})
	}
}

func TestNew_crossFieldRulesInBothOrders(t *testing.T) {
	tests := []struct {
		name    string
		a, b    Option
		wantErr bool
	}{
		{name: "WriteTimeoutAboveKeepalive", a: WithWriteTimeout(20 * time.Second), b: WithKeepalive(15 * time.Second)},
		{name: "ReplyCapAboveRing", a: WithReplyMaxEvents(512), b: WithReplay(256), wantErr: true},
		{name: "RingWithTTL", a: WithReplay(256), b: WithReplayTTL(replayTTL)},
		{name: "TTLBelowFloorForKeepalive", a: WithReplayTTL(50 * time.Second), b: WithKeepalive(10 * time.Second), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A ring without a TTL is refused for its own reason, so the cap case
			// carries one to isolate the rule under test.
			extra := []Option{}
			if tt.name == "ReplyCapAboveRing" {
				extra = append(extra, WithReplayTTL(replayTTL))
			}
			_, errAB := New(append([]Option{tt.a, tt.b}, extra...)...)
			_, errBA := New(append([]Option{tt.b, tt.a}, extra...)...)
			if (errAB != nil) != tt.wantErr {
				t.Errorf("New(a, b) error = %v, want error %v", errAB, tt.wantErr)
			}
			if (errBA != nil) != tt.wantErr {
				t.Errorf("New(b, a) error = %v, want error %v", errBA, tt.wantErr)
			}
		})
	}
}

// TestNew_largestAcceptedBuildServesHelloWithinFrameCap serves the longest
// build New accepts on a scoped connection, whose hello also carries conn, and
// requires both that served hello and the widest hello Serve can write
// (cursor_invalid, both offsets at MaxOffset) to fit the frame cap the client
// enforces.
func TestNew_largestAcceptedBuildServesHelloWithinFrameCap(t *testing.T) {
	refused := sort.Search(MaxFrameBytes+1, func(n int) bool {
		_, err := New(WithBuild(strings.Repeat("b", n)))
		return err != nil
	})
	if refused == 0 {
		t.Fatal("New(WithBuild(\"\")) refused")
	}
	var body []byte
	var h *Hub
	synctest.Test(t, func(t *testing.T) {
		h = mustNew(t, WithBuild(strings.Repeat("b", refused-1)), WithLogger(slog.New(slog.DiscardHandler)))
		body = serveLive(t, h, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/events", http.NoBody), WithRequestScope("p")).Body.Bytes()
	})
	start := bytes.Index(body, []byte("event: sse:hello\n"))
	if start < 0 {
		t.Fatalf("no hello in %d-byte handshake", len(body))
	}
	end := bytes.Index(body[start:], []byte("\n\n"))
	if end < 0 {
		t.Fatal("hello frame has no terminating blank line")
	}
	if !bytes.Contains(body[start:start+end], []byte(`"conn":"`)) {
		t.Error("hello on a scoped connection carries no conn")
	}
	if size := end + 2; size > MaxFrameBytes {
		t.Errorf("served fresh hello with a %d-byte build is %d bytes, above MaxFrameBytes (%d)", refused-1, size, MaxFrameBytes)
	}
	widest, err := json.Marshal(Hello{
		Epoch:          h.Position(All()).Epoch,
		Conn:           strings.Repeat("A", 22),
		Verdict:        VerdictCursorInvalid,
		KeepaliveEvent: h.cfg.keepaliveEvent,
		Build:          h.cfg.build,
		Floor:          MaxOffset,
		Head:           MaxOffset,
		Wire:           Wire,
		KeepaliveMS:    int(h.cfg.keepalive.Milliseconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if size := frameSize(len(helloEvent), [][]byte{widest}, 0); size > MaxFrameBytes {
		t.Errorf("widest hello with a %d-byte build is %d bytes, above MaxFrameBytes (%d)", refused-1, size, MaxFrameBytes)
	}
}

func TestNew_noOptionsIsConstructible(t *testing.T) {
	h := mustNew(t)
	if got := h.cfg.clientBuffer; got != 256 {
		t.Errorf("New() clientBuffer = %d, want 256", got)
	}
	if got := h.cfg.ringSize; got != 0 {
		t.Errorf("New() ringSize = %d, want 0", got)
	}
	if got := h.cfg.replyMax; got != 0 {
		t.Errorf("New() replyMax = %d, want 0", got)
	}
	if epoch := h.Position(All()).Epoch; !isEpoch(epoch) {
		t.Errorf("New() audience epoch = %q, want 16 lowercase hex characters", epoch)
	}
}

func TestNew_ttlFloorAtBothArms(t *testing.T) {
	tests := []struct {
		name      string
		keepalive time.Duration
		ttl       time.Duration
		wantErr   bool
	}{
		{name: "Default15sKeepaliveBelow", keepalive: 15 * time.Second, ttl: 75*time.Second - time.Millisecond, wantErr: true},
		{name: "Default15sKeepaliveAt", keepalive: 15 * time.Second, ttl: 75 * time.Second},
		{name: "OneSecondKeepaliveBelow", keepalive: time.Second, ttl: 45*time.Second - time.Millisecond, wantErr: true},
		{name: "OneSecondKeepaliveAt", keepalive: time.Second, ttl: 45 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(WithReplay(8), WithKeepalive(tt.keepalive), WithReplayTTL(tt.ttl))
			if (err != nil) != tt.wantErr {
				t.Errorf("New(WithKeepalive(%v), WithReplayTTL(%v)) error = %v, want error %v", tt.keepalive, tt.ttl, err, tt.wantErr)
			}
		})
	}
}

func TestNew_derivedDefaults(t *testing.T) {
	tests := []struct {
		name             string
		opts             []Option
		wantWriteTimeout time.Duration
		wantReplyMax     int
		wantBuffer       int
	}{
		{name: "Defaults", wantWriteTimeout: 30 * time.Second, wantReplyMax: 0, wantBuffer: 256},
		{name: "SmallRing", opts: []Option{WithReplay(16), WithReplayTTL(replayTTL)}, wantWriteTimeout: 30 * time.Second, wantReplyMax: 16, wantBuffer: 256},
		{name: "LargeRing", opts: []Option{WithReplay(1024), WithReplayTTL(replayTTL)}, wantWriteTimeout: 30 * time.Second, wantReplyMax: 256, wantBuffer: 1024},
		{name: "KeepaliveDrivesWriteTimeout", opts: []Option{WithKeepalive(5 * time.Second)}, wantWriteTimeout: 10 * time.Second, wantReplyMax: 0, wantBuffer: 256},
		{name: "ExplicitBufferWins", opts: []Option{WithClientBuffer(32), WithReplay(1024), WithReplayTTL(replayTTL)}, wantWriteTimeout: 30 * time.Second, wantReplyMax: 256, wantBuffer: 32},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := mustNew(t, tt.opts...)
			if got := h.cfg.writeTimeout; got != tt.wantWriteTimeout {
				t.Errorf("New(%s) writeTimeout = %v, want %v", tt.name, got, tt.wantWriteTimeout)
			}
			if got := h.cfg.replyMax; got != tt.wantReplyMax {
				t.Errorf("New(%s) replyMax = %d, want %d", tt.name, got, tt.wantReplyMax)
			}
			if got := h.cfg.clientBuffer; got != tt.wantBuffer {
				t.Errorf("New(%s) clientBuffer = %d, want %d", tt.name, got, tt.wantBuffer)
			}
		})
	}
}

// TestMustNew_panicsWithTheConfigError pins that the panic value is the error
// itself, so a recover can match ErrConfig with errors.Is.
func TestMustNew_panicsWithTheConfigError(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("MustNew(WithReplay(-1)) did not panic")
		}
		if err, ok := r.(error); !ok || !errors.Is(err, ErrConfig) {
			t.Errorf("MustNew panic = %v (%T), want an error wrapping ErrConfig", r, r)
		}
	}()
	MustNew(WithReplay(-1))
}

// TestWithLogger_defaultIsTheOneSetWhenALineIsWritten swaps the process default
// after New, as an app does that builds its hub before its logging.
func TestWithLogger_defaultIsTheOneSetWhenALineIsWritten(t *testing.T) {
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	own, ownLogged := captureLog()
	for _, tt := range []struct {
		name string
		opts []Option
		own  bool
	}{
		{name: "NoOption"},
		{name: "NilAfterOwn", opts: []Option{WithLogger(own), WithLogger(nil)}},
		{name: "Own", opts: []Option{WithLogger(own)}, own: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := mustNew(t, tt.opts...)
			later, laterLogged := captureLog()
			slog.SetDefault(later)
			if _, err := h.subscribe(grantReq(All()), Cursor{}, false); err != nil {
				t.Fatal(err)
			}
			const line = "sse: client connected"
			if got := strings.Contains(laterLogged.String(), line); got == tt.own {
				t.Errorf("the default set after New has the line: %v, want %v", got, !tt.own)
			}
			if got := strings.Contains(ownLogged.String(), line); got != tt.own {
				t.Errorf("the hub's own logger has the line: %v, want %v", got, tt.own)
			}
		})
	}
}
