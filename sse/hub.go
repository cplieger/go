package sse

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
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

// Position is one audience's replay window at one instant: the epoch, the
// oldest offset its ring can replay (0 when empty) and the newest offset
// published to it.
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
	aud        *audience
	scope      Scope
	ch         chan entry
	reset      chan struct{}
	reason     string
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

// subRequest is what one Serve call subscribes with: the grant its audience
// is keyed by and the scope the client asked for within it.
type subRequest struct {
	owner      any
	grant      Scope
	scope      Scope
	tag        string
	rescopable bool
}

// audience is every connection a hub serves under one grant, with its own
// epoch, sequence and ring. idle is when it last had no connection, which
// starts its lifetime. Guarded by the hub lock; epoch and grant never change.
type audience struct {
	grant   Scope
	ring    *ring
	clients map[*client]struct{}
	idle    time.Time
	epoch   string
	seq     uint64
}

// Hub is a broadcast fan-out for Server-Sent Events with one replay ring per
// audience. The zero value and a nil *Hub are not usable; construct with New
// or MustNew. Safe for concurrent use by any number of publishers and
// subscribers.
type Hub struct {
	audiences       map[string]*audience
	byConn          map[string]*client
	sweep           *time.Timer
	cfg             config
	wg              sync.WaitGroup
	mu              sync.Mutex
	unsupportedOnce sync.Once
	// streams counts the Serve calls that hold a place in wg.
	streams int
	// drained is closed once every stream has returned; nil until the first Shutdown.
	drained chan struct{}
	closed  bool
}

// lastClientID numbers the clients of every hub in the process, so a presence
// table fed by two hubs never folds two connections into one.
var lastClientID atomic.Uint64

// log returns the logger set with WithLogger, else the default at this moment.
func (h *Hub) log() *slog.Logger {
	if h.cfg.logger != nil {
		return h.cfg.logger
	}
	return slog.Default()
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
	return &Hub{
		audiences: make(map[string]*audience),
		byConn:    make(map[string]*client),
		cfg:       cfg,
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

// Publish appends ev to the ring of every audience whose grant matches its
// Topic and fans it out without blocking; a client whose buffer is full is
// reset as slow. It returns nil for a frame no audience grants or after
// Shutdown, ErrEventName, ErrInvalidUTF8, or ErrFrameTooLarge when the frame
// encoded with MaxOffset's 16-digit id exceeds MaxFrameBytes. No refusal
// depends on or touches an audience, so a frame reaches all of its audiences
// or none; each ring charges its own encoded size. A nil *Hub panics.
func (h *Hub) Publish(ev Event) error {
	if err := checkEventName(ev.Name, h.cfg.keepaliveEvent); err != nil {
		return err
	}
	if err := checkData(ev.Data); err != nil {
		return err
	}
	lines := splitDataLines(ev.Data)
	base := frameSize(len(ev.Name), lines, 0)
	if size := base + idLineBytes(digits(MaxOffset)); size > MaxFrameBytes {
		return tooLarge(size)
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	now := h.cfg.now()
	matched := h.matchLocked(ev.Topic, now)
	var evicted []eviction
	for _, a := range matched {
		evicted = h.appendLocked(a, ev, base, now, evicted)
	}
	h.mu.Unlock()

	for _, ev := range evicted {
		h.log().Warn("sse.client.evicted", "detail", "The client did not read its stream fast enough and its buffer was full, so the hub ended the stream, and the client has to connect again.", "client_id", ev.c.id, "queued", len(ev.c.ch), "head", ev.head)
	}
	return nil
}

// eviction is a client Publish reset as slow, with its audience's head then.
type eviction struct {
	c    *client
	head uint64
}

// matchLocked retires expired audiences and returns those whose grant
// matches topic, panicking before any is touched when one would pass
// MaxOffset.
func (h *Hub) matchLocked(topic string, now time.Time) []*audience {
	var matched []*audience
	for key, a := range h.audiences {
		if h.expiredLocked(a, now) {
			delete(h.audiences, key)
			continue
		}
		if !a.grant.matches(topic) {
			continue
		}
		if a.seq == MaxOffset {
			h.mu.Unlock()
			panic("sse: offset would exceed MaxOffset")
		}
		matched = append(matched, a)
	}
	return matched
}

// appendLocked numbers ev in a, appends it to a's ring charged at its own
// id, and queues it to a's matching clients, resetting a full one as slow.
func (h *Hub) appendLocked(a *audience, ev Event, base int, now time.Time, evicted []eviction) []eviction {
	a.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	a.seq++
	e := entry{at: now, event: ev, offset: a.seq, size: base + idLineBytes(digits(a.seq))}
	a.ring.append(&e)
	a.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	for c := range a.clients {
		if !c.scope.matches(ev.Topic) {
			continue
		}
		select {
		case c.ch <- e:
		default:
			c.reason = reasonSlow
			close(c.reset)
			h.dropLocked(c, now)
			evicted = append(evicted, eviction{c: c, head: a.seq})
		}
	}
	return evicted
}

// Position returns grant's audience's replay window after evicting expired
// entries, creating the audience when no Serve has used grant yet, so its
// Epoch is the one a later connection under grant receives and its Floor the
// one a subscription at this instant would be judged against.
func (h *Hub) Position(grant Scope) Position {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.cfg.now()
	a := h.observeLocked(grant, now)
	a.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	return Position{Epoch: a.epoch, Floor: a.ring.floor(), Head: a.seq}
}

// Snapshot returns grant's audience's ring after evicting expired entries,
// oldest first, each entry with that audience's offset and a copy of its Data,
// creating the audience as Position does. A diagnostic for tests and
// debugging.
func (h *Hub) Snapshot(grant Scope) []ReplayEvent {
	h.mu.Lock()
	now := h.cfg.now()
	a := h.observeLocked(grant, now)
	a.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	entries := a.ring.since(0, All(), a.ring.len())
	h.mu.Unlock()
	out := make([]ReplayEvent, len(entries))
	for i, e := range entries {
		ev := e.event
		ev.Data = bytes.Clone(ev.Data)
		out[i] = ReplayEvent{At: e.at, Event: ev, Offset: e.offset}
	}
	return out
}

// ClientCount returns the number of subscribed clients across every
// audience: registered and not yet reset as slow. A connection inside its
// WithOnConnect hook is counted; one that Publish evicted is not, even while
// its goroutine is still writing the reset. After Shutdown it counts the
// streams still ending, one inside its departing presence hook excluded.
// Operator-only: no client reads it.
func (h *Hub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clientsLocked()
}

func (h *Hub) clientsLocked() int {
	n := 0
	for _, a := range h.audiences {
		n += len(a.clients)
	}
	return n
}

// QueuedFrames returns the sum of frames queued across client channels.
func (h *Hub) QueuedFrames() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, a := range h.audiences {
		for c := range a.clients {
			n += len(c.ch)
		}
	}
	return n
}

// Shutdown refuses new subscriptions, signals every client to write its
// sse:reset and waits for the stream goroutines to return, bounded by ctx.
// Per client the wait is the remainder of a running WithOnConnect hook plus
// max(write timeout, 250ms), and then its presence hook. A nil return means
// that no stream runs a WithOnConnect or WithPresence hook any more, and none
// will. Either hook would wait for itself here. A request refused from now on
// still reaches WithErrors' responder. Returns ctx.Err() when ctx expires
// first; a later call waits on.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		drained := make(chan struct{})
		h.drained = drained
		go func() {
			h.wg.Wait()
			close(drained)
		}()
		for _, a := range h.audiences {
			for c := range a.clients {
				c.reason = reasonShutdown
				close(c.reset)
			}
		}
		if h.sweep != nil {
			h.sweep.Stop()
			h.sweep = nil
		}
	}
	drained := h.drained
	h.mu.Unlock()

	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		if isClosed(drained) {
			return nil
		}
		h.mu.Lock()
		remaining := h.streams
		h.mu.Unlock()
		h.log().Warn("sse.shutdown.deadline_expired", "detail", "The context of Shutdown ended before all streams did, and remaining says how many are left.", "remaining", remaining)
		return ctx.Err()
	}
}

// audienceLocked returns grant's audience, replacing one that outlived its
// lifetime idle with a fresh audience, whose new epoch tells every cursor of
// the old one to start over.
func (h *Hub) audienceLocked(grant Scope, now time.Time) *audience {
	key := grant.key()
	if a, ok := h.audiences[key]; ok && !h.expiredLocked(a, now) {
		return a
	}
	a := &audience{grant: grant, ring: newRing(h.cfg.ringSize), clients: make(map[*client]struct{}), idle: now, epoch: h.mintEpoch()}
	h.audiences[key] = a
	return a
}

// observeLocked is audienceLocked for a caller that connects nothing, so the
// audience may be idle and the sweep must run.
func (h *Hub) observeLocked(grant Scope, now time.Time) *audience {
	a := h.audienceLocked(grant, now)
	if len(a.clients) == 0 {
		h.armSweepLocked()
	}
	return a
}

func (h *Hub) expiredLocked(a *audience, now time.Time) bool {
	return len(a.clients) == 0 && now.Sub(a.idle) > h.cfg.lifetime
}

// mintEpoch hands the pinned test epoch to the first audience only.
func (h *Hub) mintEpoch() string {
	if e := h.cfg.epoch; e != "" {
		h.cfg.epoch = ""
		return e
	}
	return newEpoch()
}

// armSweepLocked starts the retirement sweep unless one is pending: it runs
// only while some audience is idle, so a hub whose audiences all have a
// connection, or a dropped hub, holds no timer.
func (h *Hub) armSweepLocked() {
	if h.sweep == nil && !h.closed {
		h.sweep = time.AfterFunc(h.cfg.keepalive, h.sweepIdle)
	}
}

// sweepIdle retires idle audiences past their lifetime and evicts expired
// entries from every other ring, so a quiet hub releases abandoned grants.
func (h *Hub) sweepIdle() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sweep = nil
	if h.closed {
		return
	}
	now := h.cfg.now()
	idle := false
	for key, a := range h.audiences {
		if h.expiredLocked(a, now) {
			delete(h.audiences, key)
			continue
		}
		a.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
		idle = idle || len(a.clients) == 0
	}
	if idle {
		h.armSweepLocked()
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
	now := h.cfg.now()
	a := h.audienceLocked(req.grant, now)
	if h.cfg.maxClients > 0 && len(a.clients) >= h.cfg.maxClients {
		h.mu.Unlock()
		return nil, errClientCap
	}
	a.ring.evict(now, h.cfg.ttl, h.cfg.maxBytes)
	floor, head := a.ring.floor(), a.seq
	scope := req.scope.within(req.grant)
	// The reply cap counts what this connection would receive, so frames
	// outside its live scope cannot push a short reconnect past it.
	var replay []entry
	matched := func() int {
		// One past the cap is enough to refuse it, so no more is copied under the lock.
		replay = a.ring.since(cur.Offset, scope, h.cfg.replyMax+1)
		return len(replay)
	}
	verdict, resumed := resolve(cur, present, a.epoch, floor, head, a.ring.len(), h.cfg.replyMax, matched)
	if !resumed {
		replay = nil
	}
	c := &client{
		owner:      req.owner,
		aud:        a,
		scope:      scope,
		ch:         make(chan entry, h.cfg.clientBuffer),
		reset:      make(chan struct{}),
		tag:        req.tag,
		id:         lastClientID.Add(1),
		topicCount: len(scope.topics),
		scoped:     !scope.all,
	}
	if req.rescopable {
		c.conn = newConn()
		h.byConn[c.conn] = c
	}
	sub := &subscription{
		c:      c,
		replay: replay,
		hello: Hello{
			Wire:           Wire,
			Epoch:          a.epoch,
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
	h.wg.Add(1)
	h.streams++
	a.clients[c] = struct{}{}
	n := h.clientsLocked()
	h.mu.Unlock()

	h.log().Debug("sse.client.connected",
		"epoch", a.epoch, "verdict", verdict, "head", head, "floor", floor,
		"replayed", len(replay), "client_id", c.id, "scoped", c.scoped, "topic_count", c.topicCount, "clients", n)
	return sub, nil
}

// dropLocked unregisters c; an audience losing its last connection starts
// its lifetime.
func (h *Hub) dropLocked(c *client, now time.Time) {
	delete(h.byConn, c.conn)
	a := c.aud
	if _, ok := a.clients[c]; !ok {
		return
	}
	delete(a.clients, c)
	if len(a.clients) == 0 {
		a.idle = now
		h.armSweepLocked()
	}
}

// leave gives back a stream's place in the wait of Shutdown, the last thing a
// Serve call does.
func (h *Hub) leave() {
	h.mu.Lock()
	h.streams--
	h.mu.Unlock()
	h.wg.Done()
}

func (h *Hub) unsubscribe(c *client) {
	h.mu.Lock()
	h.dropLocked(c, h.cfg.now())
	n := h.clientsLocked()
	h.mu.Unlock()
	h.log().Debug("sse.client.disconnected", "client_id", c.id, "clients", n)
}
