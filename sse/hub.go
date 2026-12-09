package sse

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Event is one server-sent event to publish.
type Event struct {
	// Topic scopes delivery: "" reaches every client, any other value only the
	// clients subscribed to that topic.
	Topic string
	// Name is the event: field. It may be empty (no event: line; a browser
	// dispatches the frame as "message"), must not start with "sse:", and must
	// not contain CR or LF.
	Name string
	// Data is the data: payload, UTF-8 text split on CRLF, CR and LF into one
	// data: line each. Publish takes ownership of the slice: the ring retains
	// it until eviction and replay reads it, so a caller that writes to it
	// afterwards changes replay bytes after the UTF-8 and size checks passed.
	// Marshal fresh per publish.
	Data []byte
}

// Position is the hub's replay window at one instant: the epoch, the oldest
// offset the ring can replay (0 when empty) and the newest offset published.
type Position struct {
	Epoch string
	Floor uint64
	Head  uint64
}

// ReplayEvent is one ring entry as Snapshot returns it.
type ReplayEvent struct {
	At     time.Time
	Event  Event
	Offset uint64
}

const (
	reasonSlow     = "slow"
	reasonShutdown = "shutdown"
)

var (
	errShutdown  = errors.New("sse: hub is shut down")
	errClientCap = errors.New("sse: client cap reached")
)

// client is one connected stream. reset is closed at most once, under the hub
// lock, by Publish (which also deletes the record) or by Shutdown (which sets
// closed so no later Publish reaches the record); reason is written before
// the close and read after it. scope and lastSeq are read and written only
// under the hub lock; every other field but reason is fixed at subscribe.
type client struct {
	owner      any
	scope      Scope
	ch         chan entry
	reset      chan struct{}
	reason     string
	topic      string
	tag        string
	conn       string
	id         uint64
	lastSeq    uint64
	topicCount int
	scoped     bool
}

type subscription struct {
	c      *client
	replay []entry
	hello  Hello
}

// subRequest is what one Serve call subscribes with. topic is WithTopic's
// value, kept for logs and presence; scope is what delivery matches.
type subRequest struct {
	owner      any
	scope      Scope
	topic      string
	tag        string
	rescopable bool
}

// Hub is a broadcast fan-out for Server-Sent Events with a replay ring. The
// zero value and a nil *Hub are not usable; construct with New or MustNew.
// Safe for concurrent use by any number of publishers and subscribers.
type Hub struct {
	logger          *slog.Logger
	ring            *ring
	clients         map[*client]struct{}
	byConn          map[string]*client
	epoch           string
	cfg             config
	wg              sync.WaitGroup
	mu              sync.Mutex
	seq             uint64
	nextClientID    uint64
	unsupportedOnce sync.Once
	closed          bool
}

// New returns a Hub configured by opts, or an error wrapping ErrConfig for an
// incoherent option set. A nil option is skipped.
func New(opts ...Option) (*Hub, error) {
	cfg := defaultConfig()
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	if err := validate(&cfg); err != nil {
		return nil, err
	}
	if cfg.epoch == "" {
		cfg.epoch = newEpoch()
	}
	return &Hub{
		logger:  cfg.logger,
		ring:    newRing(cfg.ringSize),
		clients: make(map[*client]struct{}),
		byConn:  make(map[string]*client),
		epoch:   cfg.epoch,
		cfg:     cfg,
	}, nil
}

// MustNew is New for package-level construction in main; it panics with the
// error wrapping ErrConfig on an incoherent option set, so a recover can match
// it with errors.Is.
func MustNew(opts ...Option) *Hub {
	h, err := New(opts...)
	if err != nil {
		panic(err)
	}
	return h
}

// Publish assigns the event the next offset, appends it to the ring and fans
// it out to every matching client without blocking; a client whose buffer is
// full is reset as slow and dropped. It returns the offset, or (0, nil) for a
// valid frame after Shutdown (dropped). A Name outside Event's grammar returns
// ErrEventName, Data that is not UTF-8 returns ErrInvalidUTF8 and an encoded
// frame above MaxFrameBytes returns ErrFrameTooLarge; no refusal consumes an
// offset or touches the ring, before or after Shutdown. Like every Hub method,
// it needs a Hub from New or MustNew; a nil *Hub panics.
func (h *Hub) Publish(ev Event) (uint64, error) {
	if err := checkEventName(ev.Name, h.cfg.keepaliveEvent); err != nil {
		return 0, err
	}
	if err := checkData(ev.Data); err != nil {
		return 0, err
	}
	lines := splitDataLines(ev.Data)
	base := frameSize(len(ev.Name), lines, 0)
	if screen := base + idLineBytes(1); screen > MaxFrameBytes {
		return 0, tooLarge(screen)
	}

	h.mu.Lock()
	size := base + idLineBytes(digits(h.seq+1))
	if size > MaxFrameBytes {
		h.mu.Unlock()
		return 0, tooLarge(size)
	}
	if h.closed {
		h.mu.Unlock()
		return 0, nil
	}
	now := h.cfg.now()
	h.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	if h.seq == MaxOffset {
		h.mu.Unlock()
		panic("sse: offset would exceed MaxOffset")
	}
	h.seq++
	e := entry{at: now, event: ev, offset: h.seq, size: size}
	h.ring.append(&e)
	h.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	var evicted []*client
	for c := range h.clients {
		if !c.scope.matches(ev.Topic) {
			continue
		}
		select {
		case c.ch <- e:
		default:
			c.reason = reasonSlow
			close(c.reset)
			delete(h.clients, c)
			delete(h.byConn, c.conn)
			evicted = append(evicted, c)
		}
	}
	head := h.seq
	h.mu.Unlock()

	for _, c := range evicted {
		h.logger.Warn("sse: evicting slow client", "client_id", c.id, "queued", len(c.ch), "head", head)
	}
	return head, nil
}

// Position returns the replay window after evicting expired entries, so its
// Floor is the one a subscription at this instant would be judged against.
func (h *Hub) Position() Position {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ring.evict(h.cfg.now(), h.cfg.ttl, h.cfg.maxBytes)
	return Position{Epoch: h.epoch, Floor: h.ring.floor(), Head: h.seq}
}

// Snapshot returns a copy of the ring, oldest first, with each entry's Data
// cloned so the caller cannot change replay bytes. A diagnostic surface.
func (h *Hub) Snapshot() []ReplayEvent {
	h.mu.Lock()
	entries := h.ring.since(0, All())
	h.mu.Unlock()
	out := make([]ReplayEvent, len(entries))
	for i, e := range entries {
		ev := e.event
		ev.Data = bytes.Clone(ev.Data)
		out[i] = ReplayEvent{At: e.at, Event: ev, Offset: e.offset}
	}
	return out
}

// ClientCount returns the number of subscribed clients: registered and not yet
// reset as slow. A connection inside its WithOnConnect hook is counted; one that
// Publish evicted is not, even while its goroutine is still writing the reset.
// After Shutdown it counts the goroutines still draining.
func (h *Hub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// QueuedFrames returns the sum of frames queued across client channels.
func (h *Hub) QueuedFrames() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for c := range h.clients {
		n += len(c.ch)
	}
	return n
}

// Shutdown refuses new subscriptions, signals every client to write its
// sse:reset and waits for the stream goroutines to return, bounded by ctx.
// Per client the wait is the remainder of a running WithOnConnect hook plus
// max(write timeout, 250ms). Returns ctx.Err() when ctx expires first.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		for c := range h.clients {
			c.reason = reasonShutdown
			close(c.reset)
		}
	}
	h.mu.Unlock()

	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		h.logger.Warn("sse: shutdown deadline expired", "remaining", h.ClientCount())
		return ctx.Err()
	}
}

// subscribe is the one critical section a connection's position rests on:
// eviction, verdict, replay copy, hello, channel, wg.Add and registration all
// happen under the lock, so no later Publish can allocate an offset at or
// below the hello's head and wg.Add cannot race Shutdown's Wait.
func (h *Hub) subscribe(req subRequest, cur Cursor, present bool) (*subscription, error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, errShutdown
	}
	if h.cfg.maxClients > 0 && len(h.clients) >= h.cfg.maxClients {
		h.mu.Unlock()
		return nil, errClientCap
	}
	h.ring.evict(h.cfg.now(), h.cfg.ttl, h.cfg.maxBytes)
	floor, head := h.ring.floor(), h.seq
	// The reply cap counts what this connection would receive, so out-of-scope
	// traffic cannot push a short reconnect past it.
	var replay []entry
	matched := func() int {
		replay = h.ring.since(cur.Offset, req.scope)
		return len(replay)
	}
	verdict, resumed := resolve(cur, present, h.epoch, floor, head, h.ring.len(), h.cfg.replyMax, matched)
	if !resumed {
		replay = nil
	}
	c := &client{
		owner:  req.owner,
		scope:  req.scope,
		ch:     make(chan entry, h.cfg.clientBuffer),
		reset:  make(chan struct{}),
		topic:  req.topic,
		tag:    req.tag,
		id:     h.nextClientID + 1,
		scoped: req.scope.scoped,
	}
	c.topicCount = len(req.scope.topics)
	if req.rescopable {
		c.conn = newConn()
		h.byConn[c.conn] = c
	}
	sub := &subscription{
		c:      c,
		replay: replay,
		hello: Hello{
			Wire:           Wire,
			Epoch:          h.epoch,
			Floor:          floor,
			Head:           head,
			Resumed:        resumed,
			Verdict:        verdict,
			KeepaliveMS:    int(h.cfg.keepalive.Milliseconds()),
			KeepaliveEvent: h.cfg.keepaliveEvent,
			Build:          h.cfg.build,
			Conn:           c.conn,
		},
	}
	h.nextClientID++
	h.wg.Add(1)
	h.clients[sub.c] = struct{}{}
	n := len(h.clients)
	h.mu.Unlock()

	h.logger.Debug("sse: client connected",
		"epoch", h.epoch, "verdict", verdict, "head", head, "floor", floor,
		"replayed", len(replay), "client_id", c.id, "scoped", c.scoped, "topic_count", c.topicCount, "clients", n)
	return sub, nil
}

func (h *Hub) unsubscribe(c *client) {
	defer h.wg.Done()
	h.mu.Lock()
	delete(h.clients, c)
	delete(h.byConn, c.conn)
	n := len(h.clients)
	h.mu.Unlock()
	h.logger.Debug("sse: client disconnected", "client_id", c.id, "clients", n)
}
