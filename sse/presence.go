package sse

import (
	"context"
	"log/slog"
	"time"

	"github.com/cplieger/go/core/slogx"
)

// PresenceCause says why a client left, on a disconnected PresenceEvent.
type PresenceCause string

// The causes a disconnected event carries. Closed is the request context's
// end ending the stream; dead is a write admitted while it was live that
// failed; evicted and shutdown are the two sse:reset reasons; hook_failed is
// the application ending its own connection from its WithOnConnect hook.
const (
	PresenceClosed     PresenceCause = "closed"
	PresenceDead       PresenceCause = "dead"
	PresenceEvicted    PresenceCause = "evicted"
	PresenceShutdown   PresenceCause = "shutdown"
	PresenceHookFailed PresenceCause = "hook_failed"
)

// PresenceKind says whether a PresenceEvent is an arrival or a departure.
type PresenceKind string

// The two kinds a PresenceEvent carries.
const (
	PresenceConnected    PresenceKind = "connected"
	PresenceDisconnected PresenceKind = "disconnected"
)

// PresenceEvent is one arrival or departure as WithPresence reports it. A
// connected event is delivered once per Serve that flushed its hello, and
// exactly one disconnected event follows it; a Serve that failed before the
// hello produces neither. Dead means a write or flush failed with the socket
// still open, which the kernel may take minutes to notice: it is observability
// of socket death, not a liveness bound.
type PresenceEvent struct {
	At   time.Time
	Kind PresenceKind
	// Verdict is the hello's verdict on connected; empty on disconnected.
	Verdict Verdict
	// Cause is set on disconnected; empty on connected.
	Cause PresenceCause
	// Write names the failed write: PresenceWriteKeepalive, PresenceWriteFrame
	// or PresenceWriteHook on a dead event, PresenceWriteReset on an evicted or
	// shutdown event whose reset write failed; empty otherwise.
	Write PresenceWrite
	// Epoch is the connection's audience's epoch.
	Epoch string
	// Tag is the WithClientTag value, or "" when none was passed or it failed
	// the grammar. A presence table folds clients by it.
	Tag string
	// ClientID is process-unique and minted at subscribe, so two connects from
	// one browser are two clients.
	ClientID uint64
	// TopicCount is the number of topics the connect-time scope names, and
	// Scoped is false when it receives everything; neither follows a later
	// ScopeHandler request.
	TopicCount int
	Scoped     bool
}

// PresenceWrite names the write that failed when a stream ended dead, or the
// reset write that failed when it was evicted or shut down.
type PresenceWrite string

// The writes a disconnected PresenceEvent can name.
const (
	PresenceWriteKeepalive PresenceWrite = "keepalive"
	PresenceWriteFrame     PresenceWrite = "frame"
	PresenceWriteHook      PresenceWrite = "hook"
	PresenceWriteReset     PresenceWrite = "reset"
)

// departure is a stream goroutine's account of why it returned.
type departure struct {
	cause PresenceCause
	write PresenceWrite
}

// presence delivers ev to the hook on the calling goroutine, never under the
// hub lock; a panicking hook is recovered and logged, and the stream's own
// exit is unaffected.
func (h *Hub) presence(ev *PresenceEvent) {
	fn := h.cfg.presence
	if fn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			attrs := []slog.Attr{
				slog.String("detail", "The presence hook panicked, so what it does for this event may be missing, and the stream is not affected: the stack names the place."),
				slog.Any("kind", ev.Kind), slog.Any("cause", ev.Cause), slog.Any("write", ev.Write), slog.Any("verdict", ev.Verdict),
				slog.Any("epoch", ev.Epoch), slog.Any("client_id", ev.ClientID),
			}
			h.log().LogAttrs(context.Background(), slog.LevelError, "sse.presence.panicked", append(attrs, slogx.PanicAttrs(r)...)...)
		}
	}()
	fn(*ev)
}

func (h *Hub) presenceEvent(c *client, kind PresenceKind) PresenceEvent {
	return PresenceEvent{
		At:         h.cfg.now(),
		Kind:       kind,
		Epoch:      c.aud.epoch,
		Tag:        c.tag,
		ClientID:   c.id,
		TopicCount: c.topicCount,
		Scoped:     c.scoped,
	}
}

// resetDeparture names the reset reason as the cause; the reset write's own
// failure is the Write field, never a second cause.
func resetDeparture(c *client, resetErr error) departure {
	d := departure{cause: PresenceEvicted}
	if c.reason == reasonShutdown {
		d.cause = PresenceShutdown
	}
	if resetErr != nil {
		d.write = PresenceWriteReset
	}
	return d
}
