package sse

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/httpserver/v3"
)

// ErrConfig is wrapped by every construction-time refusal New returns; the
// message names the offending option or pair.
var ErrConfig = errors.New("sse: incoherent configuration")

const (
	defaultKeepalive      = 15 * time.Second
	defaultReconnectDelay = 1500 * time.Millisecond
	defaultReplayMaxBytes = 64 * MaxFrameBytes
	writeTimeoutBeats     = 2
	replyMaxCeiling       = 256
	clientBufferFloor     = 256
	resetWriteTimeout     = 250 * time.Millisecond

	// The client's watchdog window plus its longest wait: the longest a wake-less
	// reconnect can take to present its cursor, and so the floor for a TTL.
	watchdogBeats     = 3
	watchdogFloor     = 15 * time.Second
	clientBackoffBase = 500 * time.Millisecond
	clientBackoffCap  = 30 * time.Second
)

type config struct {
	logger          *slog.Logger
	now             func() time.Time
	onAdmit         func(err error)
	presence        func(PresenceEvent)
	errs            ErrorResponder
	keepaliveEvent  string
	epoch           string
	build           string
	keepalive       time.Duration
	ttl             time.Duration
	lifetime        time.Duration
	writeTimeout    time.Duration
	reconnectDelay  time.Duration
	ringSize        int
	clientBuffer    int
	maxClients      int
	replyMax        int
	maxBytes        int
	clientBufferSet bool
	replyMaxSet     bool
	writeTimeoutSet bool
}

func defaultConfig() config {
	return config{
		errs:           httpserver.WriteError,
		now:            time.Now,
		keepaliveEvent: defaultKeepaliveEvent,
		keepalive:      defaultKeepalive,
		reconnectDelay: defaultReconnectDelay,
		maxBytes:       defaultReplayMaxBytes,
	}
}

// Option configures a Hub at construction. An option refuses its own value on
// the spot; rules that compare two options run after every option has been
// applied, so option order never changes the verdict.
type Option func(*config) error

// WithReplay sets each audience's ring capacity in events (default 0, no
// replay). A non-zero capacity requires WithReplayTTL. Negative is refused.
// The hub holds one audience, and so up to one ring, per distinct grant with
// a connection or used within one replay lifetime: WithReplayTTL when replay
// is on, otherwise the client's reconnect window.
func WithReplay(n int) Option {
	return func(c *config) error {
		if n < 0 {
			return fmt.Errorf("%w: WithReplay is negative", ErrConfig)
		}
		c.ringSize = n
		return nil
	}
}

// WithReplayTTL sets the maximum age of a ring entry, and the time an
// audience with no connection is kept (no default; required when WithReplay
// is non-zero). Refused at or below zero, and refused below
// max(3 × keepalive, 15s) + max(30s, WithReconnectDelay + 500ms), the window a
// client needs to reconnect after a half-open stream.
func WithReplayTTL(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return fmt.Errorf("%w: WithReplayTTL is not positive", ErrConfig)
		}
		c.ttl = d
		return nil
	}
}

// WithReplayMaxBytes caps the sum of encoded frame bytes each audience's ring
// holds (default 64 × MaxFrameBytes); the oldest entries are evicted when an
// append would exceed it. A frame's Data is shared by every ring holding it.
// Refused below MaxFrameBytes.
func WithReplayMaxBytes(n int) Option {
	return func(c *config) error {
		if n < MaxFrameBytes {
			return fmt.Errorf("%w: WithReplayMaxBytes is below MaxFrameBytes (%d)", ErrConfig, MaxFrameBytes)
		}
		c.maxBytes = n
		return nil
	}
}

// WithReplyMaxEvents caps the replay one connection may receive (default
// min(ring capacity, 256)); a resume needing more is gap_budget. Refused when
// negative or above the ring capacity.
func WithReplyMaxEvents(n int) Option {
	return func(c *config) error {
		if n < 0 {
			return fmt.Errorf("%w: WithReplyMaxEvents is negative", ErrConfig)
		}
		c.replyMax = n
		c.replyMaxSet = true
		return nil
	}
}

// WithClientBuffer sets the per-client channel capacity (default
// max(ring capacity, 256)). A client that falls this many frames behind is
// reset as slow. Refused at or below zero.
func WithClientBuffer(n int) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: WithClientBuffer is not positive", ErrConfig)
		}
		c.clientBuffer = n
		c.clientBufferSet = true
		return nil
	}
}

// WithMaxClients caps each audience's concurrent connections; Serve answers
// 503 sse_unavailable to a connection whose audience is at the cap. Zero or
// negative means unlimited. Another audience's connections never count.
func WithMaxClients(n int) Option {
	return func(c *config) error {
		c.maxClients = max(n, 0)
		return nil
	}
}

// WithKeepalive sets the keepalive interval (default 15s), announced to the
// client as hello.keepalive_ms. Refused below one millisecond.
func WithKeepalive(d time.Duration) Option {
	return func(c *config) error {
		if d < time.Millisecond {
			return fmt.Errorf("%w: WithKeepalive is below 1ms", ErrConfig)
		}
		c.keepalive = d
		return nil
	}
}

// WithKeepaliveEvent names the keepalive frame's event (default
// "sse:keepalive"). The empty string selects the comment form ": keepalive",
// invisible to EventSource consumers. "message", which a browser gives a frame
// with no name, is refused, and so is any other name than these two holding the
// "sse:" prefix, a CR or LF, or invalid UTF-8.
func WithKeepaliveEvent(name string) Option {
	return func(c *config) error {
		if name == "message" {
			return fmt.Errorf("%w: WithKeepaliveEvent is message, the name of a frame that has none", ErrConfig)
		}
		if name != defaultKeepaliveEvent {
			if err := checkEventName(name, ""); err != nil {
				return fmt.Errorf("%w: WithKeepaliveEvent: %w", ErrConfig, err)
			}
		}
		c.keepaliveEvent = name
		return nil
	}
}

// WithBuild sets the server build the hello announces as build, so a client
// can tell it reconnected to another deployment before it reads anything. The
// empty string, the default, leaves the field out. A string that is not valid
// UTF-8 is refused, since JSON would deliver it altered.
func WithBuild(id string) Option {
	return func(c *config) error {
		if !utf8.ValidString(id) {
			return fmt.Errorf("%w: WithBuild id is not valid UTF-8", ErrConfig)
		}
		c.build = id
		return nil
	}
}

// WithReconnectDelay sets the stream's retry: field (default 1500ms), the
// wait a client observes before reconnecting. Refused below one millisecond,
// since 0 on the wire means reconnect at once.
func WithReconnectDelay(d time.Duration) Option {
	return func(c *config) error {
		if d < time.Millisecond {
			return fmt.Errorf("%w: WithReconnectDelay is below 1ms", ErrConfig)
		}
		c.reconnectDelay = d
		return nil
	}
}

// WithWriteTimeout bounds every write to a client (default 2 × keepalive).
// Refused at or below the keepalive interval.
func WithWriteTimeout(d time.Duration) Option {
	return func(c *config) error {
		c.writeTimeout = d
		c.writeTimeoutSet = true
		return nil
	}
}

// WithLogger sets the logger for connection and eviction diagnostics. The
// default, which nil restores, is slog.Default() at the moment of each line,
// so a later slog.SetDefault reaches the hub.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		c.logger = l
		return nil
	}
}

// WithPresence installs the one hook that receives every PresenceEvent (nil
// removes it). It runs on the arriving or departing stream's own goroutine,
// after the hello flush or after the client is unregistered, never under the
// hub lock, so a slow hook delays only that stream. A panic in it is recovered
// and logged at Error. It must not call Shutdown, which waits for it.
func WithPresence(fn func(PresenceEvent)) Option {
	return func(c *config) error {
		c.presence = fn
		return nil
	}
}

// replayTTLFloor is the longest a client can be away: its watchdog window, then
// its longest wait, the backoff cap or the retry it was given with the random
// part above it.
func replayTTLFloor(keepalive, reconnectDelay time.Duration) time.Duration {
	return max(watchdogBeats*keepalive, watchdogFloor) + max(clientBackoffCap, reconnectDelay+clientBackoffBase)
}

// validate applies the cross-field rules and derives the defaults that depend
// on another option, after every option has run.
func validate(c *config) error {
	if c.ringSize > 0 && c.ttl == 0 {
		return fmt.Errorf("%w: WithReplay requires WithReplayTTL", ErrConfig)
	}
	if floor := replayTTLFloor(c.keepalive, c.reconnectDelay); c.ttl != 0 && c.ttl < floor {
		return fmt.Errorf("%w: WithReplayTTL is below the longest a client can be away at WithKeepalive and WithReconnectDelay", ErrConfig)
	}
	if !c.writeTimeoutSet {
		c.writeTimeout = writeTimeoutBeats * c.keepalive
	} else if c.writeTimeout <= c.keepalive {
		return fmt.Errorf("%w: WithWriteTimeout must exceed WithKeepalive", ErrConfig)
	}
	if !c.replyMaxSet {
		c.replyMax = min(c.ringSize, replyMaxCeiling)
	} else if c.replyMax > c.ringSize {
		return fmt.Errorf("%w: WithReplyMaxEvents exceeds WithReplay", ErrConfig)
	}
	if !c.clientBufferSet {
		c.clientBuffer = max(c.ringSize, clientBufferFloor)
	}
	c.lifetime = replayTTLFloor(c.keepalive, c.reconnectDelay)
	if c.ringSize > 0 {
		c.lifetime = c.ttl
	}
	return checkHelloSize(c)
}

// checkHelloSize refuses a configuration whose hello could exceed
// MaxFrameBytes, which the client enforces on every frame: the build and the
// keepalive name are the hello's only unbounded fields. It encodes the widest
// hello, a scoped connection with both offsets at their largest.
func checkHelloSize(c *config) error {
	widest := Hello{
		Epoch:          strings.Repeat("f", max(len(c.epoch), epochLen)),
		Conn:           strings.Repeat("A", base64.RawURLEncoding.EncodedLen(connBytes)),
		Verdict:        VerdictCursorInvalid, // the longest verdict
		KeepaliveEvent: c.keepaliveEvent,
		Build:          c.build,
		Floor:          math.MaxUint64,
		Head:           math.MaxUint64,
		Wire:           Wire,
		KeepaliveMS:    int(c.keepalive.Milliseconds()),
	}
	data, _ := json.Marshal(widest) // a Hello holds only strings, numbers and a bool, which always encode
	if size := frameSize(len(helloEvent), [][]byte{data}, 0); size > MaxFrameBytes {
		return fmt.Errorf("%w: the hello with WithBuild and WithKeepaliveEvent as set can reach above MaxFrameBytes (%d)", ErrConfig, MaxFrameBytes)
	}
	return nil
}
