package sse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

// ServeOption configures one Serve call.
type ServeOption func(*serveConfig)

type serveConfig struct {
	owner        any
	onConnect    func(w *Writer, h Hello) error
	tag          string
	requestScope bool
}

// WithRequestScope lets the client narrow the connection's scope within the
// grant Serve was given: the SSE-Topics header (absent is the whole grant;
// outside the grammar is 400 sse_scope) sets it at connect, and ScopeHandler
// replaces it, each intersected with the grant, so the connection hears
// broadcasts plus the topics both name. The hello's Conn names the
// connection; owner, typically the principal, is what ScopeHandler's
// authorize receives.
func WithRequestScope(owner any) ServeOption {
	return func(c *serveConfig) {
		c.requestScope, c.owner = true, owner
	}
}

// WithOnConnect installs a hook that runs after the retry: field, the hello and
// the replay have been flushed, before live delivery. It receives the Hello
// the client received and writes initial-state frames through the Writer; an
// error ends the connection. The hook runs on the stream goroutine, holds no
// hub lock, and may call Publish and Position. Keep it short: a hook that
// runs past the client's hello timeout loses the tab to a reconnect.
func WithOnConnect(fn func(w *Writer, h Hello) error) ServeOption {
	return func(c *serveConfig) { c.onConnect = fn }
}

// WithClientTag attaches an application-chosen presence key to the connection.
// The empty string means no tag, so a handler may pass the SSE-Client header
// through unconditionally; any other tag outside [A-Za-z0-9_-]{1,64} is
// treated as absent with one Warn naming its length and the class of failure,
// never the bytes.
func WithClientTag(tag string) ServeOption {
	return func(c *serveConfig) { c.tag = tag }
}

// Serve streams to one request whose principal may read grant (the zero
// Scope is broadcasts only), or under WithRequestScope the client's scope
// intersected with it, until the peer leaves, r's context ends, the client
// is reset as slow, a write fails, or the hub shuts down. r's context is the
// lifetime: no frame is admitted once it is done, so run Serve under one that
// ends with the principal's credential and view. It answers 503
// sse_unavailable at the audience's client cap or after Shutdown, 500
// streaming_unsupported with no reachable flusher or deadlines, and 400 sse_scope.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, grant Scope, opts ...ServeOption) {
	if r.Context().Err() != nil {
		return
	}
	var sc serveConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&sc)
		}
	}
	tag := h.clientTag(&sc)
	raw := r.Header.Get("Last-Event-ID")
	present := raw != ""
	var cur Cursor
	if present {
		c, err := ParseCursor(raw)
		if err != nil {
			h.log().Debug("sse.cursor.rejected", "detail", "The Last-Event-ID of a client is no cursor of this package, so no event is replayed to it: if the stream opens, its verdict is cursor_invalid.", "length", len(raw), "error", err)
		}
		cur = c
	}

	rc, err := boundStream(w, h.cfg.writeTimeout)
	if err != nil {
		h.unsupportedOnce.Do(func() {
			h.log().Error("sse.writer.unsupported", "detail", "The response writer is no http.Flusher or does not take a write or a read deadline, so streams are refused: a wrapper has to forward the method that fails, or leave it out and have Unwrap.", "writer", fmt.Sprintf("%T", w))
		})
		h.cfg.errs(w, r, http.StatusInternalServerError, "streaming_unsupported", "streaming not supported")
		return
	}
	req, ok := h.connectRequest(w, r, grant, &sc, tag)
	if !ok {
		return
	}
	sub, err := h.subscribe(req, cur, present)
	if err != nil {
		if errors.Is(err, errClientCap) {
			h.log().Info("sse.client.cap_reached", "detail", "The audience of this client had reached WithMaxClients, so the client was refused.", "clients", h.ClientCount(), "max", h.maxClients())
		}
		h.cfg.errs(w, r, http.StatusServiceUnavailable, "sse_unavailable", "sse unavailable")
		return
	}
	// Released last, after the departing presence call: Shutdown's nil promises that no
	// callback of a stream still runs.
	defer h.leave()
	c := sub.c
	writeStreamHeaders(w)
	sw := &Writer{w: w, rc: rc, ctx: r.Context(), onAdmit: h.cfg.onAdmit, keepalive: h.cfg.keepaliveEvent, timeout: h.cfg.writeTimeout}
	err = sw.writeAndFlush(sw.timeout, func(w io.Writer) error { return h.writeHandshake(sw, w, sub) })
	if err == nil {
		err = clearDeadlines(rc)
	}
	if err != nil {
		h.endOnWriteError(sw, c, "handshake", err)
		h.unsubscribe(c)
		return
	}
	sw.lastOffset = handshakeOffset(sub, cur)
	connected := h.presenceEvent(c, PresenceConnected)
	connected.Verdict = sub.hello.Verdict
	h.presence(&connected)
	// Deferred so a panicking connect hook still unregisters the client and still
	// pairs its connected event with one disconnected; the hook is then the
	// cause by default.
	dep := departure{cause: PresenceHookFailed}
	defer func() {
		h.unsubscribe(c)
		disconnected := h.presenceEvent(c, PresenceDisconnected)
		disconnected.Cause, disconnected.Write = dep.cause, dep.write
		h.presence(&disconnected)
	}()
	dep = h.serveConnected(r.Context(), sw, sub, &sc)
}

// connectRequest builds the subscription a Serve call asks for; under
// WithRequestScope it reads SSE-Topics and answers a refusal itself, and ok is
// false once it has.
func (h *Hub) connectRequest(w http.ResponseWriter, r *http.Request, grant Scope, sc *serveConfig, tag string) (subRequest, bool) {
	req := subRequest{grant: grant, scope: grant, tag: tag, owner: sc.owner, rescopable: sc.requestScope}
	if !sc.requestScope {
		return req, true
	}
	s, err := requestScope(r)
	if err != nil {
		h.log().Debug("sse.connect.scope_refused", "error", err)
		h.cfg.errs(w, r, http.StatusBadRequest, "sse_scope", "scope outside the topic grammar or bound")
		return req, false
	}
	req.scope = s
	return req, true
}

// serveConnected runs the hook and the live loop once the hello has left, and
// reports why the connection ended.
func (h *Hub) serveConnected(ctx context.Context, sw *Writer, sub *subscription, sc *serveConfig) departure {
	c := sub.c
	if isClosed(c.reset) {
		return h.writeReset(sw, c)
	}
	if sc.onConnect != nil {
		if err := sc.onConnect(sw, sub.hello); err != nil {
			return h.hookDeparture(sw, sub, err)
		}
	}
	return h.stream(ctx, sw, c)
}

// hookDeparture classifies a connect hook's error by the operation it came
// from: a refused admission, a failed write, or the hook's own.
func (h *Hub) hookDeparture(sw *Writer, sub *subscription, err error) departure {
	c := sub.c
	if sw.refused(err) {
		return h.closedDeparture(c)
	}
	if sw.failed {
		return h.endOnWriteError(sw, c, PresenceWriteHook, err)
	}
	if sw.ended() {
		return h.closedDeparture(c)
	}
	h.log().Warn("sse.connect.hook_failed", "detail", "The function given to WithOnConnect returned an error, so the stream of the client ends.", "epoch", c.aud.epoch, "verdict", sub.hello.Verdict, "client_id", c.id)
	if isClosed(c.reset) {
		return resetDeparture(c, nil)
	}
	return departure{cause: PresenceHookFailed}
}

// clientTag applies the tag grammar; a failing tag is absent, with one Warn.
func (h *Hub) clientTag(sc *serveConfig) string {
	if sc.tag == "" || httpserver.ValidRequestID(sc.tag) {
		return sc.tag
	}
	class := "char"
	if len(sc.tag) > 64 {
		class = "too_long"
	}
	h.log().Warn("sse.client.tag_rejected", "detail", "The tag of a client has a wrong form, so it was left out.", "length", len(sc.tag), "class", class)
	return ""
}

func (h *Hub) maxClients() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.maxClients
}

// stream is the live loop. reset is checked before every frame written: a
// non-blocking receive at the top of each iteration, as a case of the blocking
// select, and inside the drain before each frame.
func (h *Hub) stream(ctx context.Context, sw *Writer, c *client) departure {
	ticker := time.NewTicker(h.cfg.keepalive)
	defer ticker.Stop()
	marks, stopMarks, err := h.startMarks(sw, c)
	defer stopMarks()
	if err != nil {
		return h.endOnWriteError(sw, c, PresenceWriteFrame, err)
	}
	for {
		if isClosed(c.reset) {
			return h.writeReset(sw, c)
		}
		select {
		case <-c.reset:
			return h.writeReset(sw, c)
		case e := <-c.ch:
			if err := drain(sw, c, &e); err != nil {
				return h.endOnWriteError(sw, c, PresenceWriteFrame, err)
			}
		case <-ticker.C:
			err := sw.writeAndFlush(sw.timeout, func(w io.Writer) error {
				return writeKeepalive(w, h.cfg.keepaliveEvent)
			})
			if err != nil {
				return h.endOnWriteError(sw, c, PresenceWriteKeepalive, err)
			}
		case <-marks:
			if err := h.mark(sw, c); err != nil {
				return h.endOnWriteError(sw, c, PresenceWriteFrame, err)
			}
		case <-ctx.Done():
			return h.closedDeparture(c)
		}
	}
}

// startMarks starts a connection's position marks, writing the first at once:
// a WithRequestScope connection may narrow below its grant and needs them,
// and any other hears its whole audience and gets a nil channel, which never
// fires.
func (h *Hub) startMarks(sw *Writer, c *client) (marks <-chan time.Time, stop func(), err error) {
	if c.conn == "" {
		return nil, func() {}, nil
	}
	ticker := time.NewTicker(scopeMarkInterval)
	return ticker.C, ticker.Stop, h.mark(sw, c)
}

// mark writes an id-only block with the audience head when the live scope is
// narrower than the grant, the channel is empty and the head moved past the
// last id written, so frames outside the live scope cannot push the floor
// past a narrow cursor.
// The check holds the lock and the write does not: every matching frame at or
// below that head was already written by this goroutine, and a later one
// drains after the mark. A WHATWG parser records the id and dispatches nothing.
func (h *Hub) mark(sw *Writer, c *client) error {
	h.mu.Lock()
	narrowed, empty, seq := !c.scope.equal(c.aud.grant), len(c.ch) == 0, c.aud.seq
	h.mu.Unlock()
	if !narrowed || !empty || seq <= sw.lastOffset {
		return nil
	}
	err := sw.writeAndFlush(sw.timeout, func(w io.Writer) error {
		return writeFrame(w, Cursor{Epoch: c.aud.epoch, Offset: seq}.String(), "", nil)
	})
	if err == nil {
		sw.lastOffset = seq
	}
	return err
}

// drain writes first plus everything queued behind it as one bounded write
// and flush, admitting each frame as it leaves the queue and stopping at the
// first refused admission or failed reset check; the loop top then writes
// the reset. Whatever is still queued is dropped, which is safe because the
// client's cursor never passed a frame it did not receive.
func drain(sw *Writer, c *client, first *entry) error {
	return sw.writeAndFlush(sw.timeout, func(w io.Writer) error {
		e := *first
		for {
			if isClosed(c.reset) {
				return nil
			}
			if err := writeEntry(w, c.aud.epoch, &e); err != nil {
				return err
			}
			sw.lastOffset = e.offset
			select {
			case e = <-c.ch:
			case <-c.reset:
				return nil
			default:
				return nil
			}
			if err := sw.admitNext(); err != nil {
				return err
			}
		}
	})
}

// writeHandshake writes the retry: field, the hello and the replay slice,
// admitting each after the first; the caller flushes them together so they
// leave before any application code runs.
func (h *Hub) writeHandshake(sw *Writer, w io.Writer, sub *subscription) error {
	if err := writeRetry(w, h.cfg.reconnectDelay); err != nil {
		return err
	}
	hello, err := json.Marshal(sub.hello)
	if err != nil {
		return err
	}
	if err := sw.admitNext(); err != nil {
		return err
	}
	if err := writeFrame(w, "", helloEvent, [][]byte{hello}); err != nil {
		return err
	}
	for i := range sub.replay {
		if err := sw.admitNext(); err != nil {
			return err
		}
		if err := writeEntry(w, sub.hello.Epoch, &sub.replay[i]); err != nil {
			return err
		}
	}
	return nil
}

// handshakeOffset is the offset the client's cursor holds after the
// handshake: the last replayed frame, the presented cursor of a resume that
// replayed nothing, or the head of a hello that did not resume.
func handshakeOffset(sub *subscription, cur Cursor) uint64 {
	if n := len(sub.replay); n > 0 {
		return sub.replay[n-1].offset
	}
	if sub.hello.Resumed {
		return cur.Offset
	}
	return sub.hello.Head
}

func writeEntry(w io.Writer, epoch string, e *entry) error {
	id := Cursor{Epoch: epoch, Offset: e.offset}.String()
	return writeFrame(w, id, e.event.Name, splitDataLines(e.event.Data))
}

// writeReset writes the sse:reset frame under its own short deadline and
// returns; a failure there means the peer is gone and costs one Debug line.
func (h *Hub) writeReset(sw *Writer, c *client) departure {
	err := writeResetFrame(sw, c)
	if sw.refused(err) {
		return h.closedDeparture(c)
	}
	h.log().Debug("sse.client.reset", "reason", c.reason, "reset_unwritten", err != nil, "client_id", c.id)
	return resetDeparture(c, err)
}

func writeResetFrame(sw *Writer, c *client) error {
	return sw.writeAndFlush(resetWriteTimeout, func(w io.Writer) error {
		return writeFrame(w, "", resetEvent, [][]byte{fmt.Appendf(nil, `{"reason":%q}`, c.reason)})
	})
}

// endOnWriteError logs a failed write, then attempts the reset write if the
// client was already signalled; on a timed-out socket that attempt fails at
// once and is counted reset_unwritten. A write the context's end refused is
// a closed departure. An admitted write that failed stays dead even though
// net/http then cancels the request context
// (https://github.com/golang/go/blob/go1.27.4/src/net/http/server.go#L4282),
// and admission refuses its reset write.
func (h *Hub) endOnWriteError(sw *Writer, c *client, write PresenceWrite, err error) departure {
	if sw.refused(err) || (!sw.failed && sw.ended()) {
		return h.closedDeparture(c)
	}
	attrs := []any{"write", write, "write_timeout", errors.Is(err, os.ErrDeadlineExceeded), "client_id", c.id}
	dep := departure{cause: PresenceDead, write: write}
	if isClosed(c.reset) {
		resetErr := writeResetFrame(sw, c)
		attrs = append(attrs, "reason", c.reason, "reset_unwritten", resetErr != nil)
		dep = resetDeparture(c, resetErr)
	}
	h.log().Debug("sse.stream.write_failed", attrs...)
	return dep
}

// closedDeparture is a departure the request context's end caused.
func (h *Hub) closedDeparture(c *client) departure {
	h.log().Debug("sse.peer.disconnected", "client_id", c.id)
	return departure{cause: PresenceClosed}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// writeKeepalive writes the named form "event: <name>\ndata: {}\n\n", or the
// comment ": keepalive\n\n" when no name is configured. The data: line is what
// makes the named form dispatch: a frame with no data: field is discarded by
// the receiver before it becomes an event.
func writeKeepalive(w io.Writer, name string) error {
	if name == "" {
		_, err := io.WriteString(w, ": keepalive\n\n")
		return err
	}
	return writeFrame(w, "", name, [][]byte{[]byte("{}")})
}

func writeRetry(w io.Writer, d time.Duration) error {
	_, err := fmt.Fprintf(w, "retry: %d\n\n", d.Milliseconds())
	return err
}

// writeStreamHeaders sets the proxy-defensive headers: no-transform stops an
// intermediary from gzip-wrapping the stream and buffering per-event flushes,
// X-Accel-Buffering disables nginx-style response buffering.
func writeStreamHeaders(w http.ResponseWriter) {
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache, no-transform")
	hdr.Set("X-Accel-Buffering", "no")
}
