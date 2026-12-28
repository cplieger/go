package toast

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/testhook"
)

// The delivery loop's store backoff: it doubles from storeRetryFirst up to
// storeRetryMax. deliveryIdle is the longest the loop waits between passes,
// so its deadline gauge never stays in the past while it is idle.
const (
	storeRetryFirst = time.Second
	storeRetryMax   = 30 * time.Second
	deliveryIdle    = time.Minute
)

// loopState is the delivery loop's own: the time it armed for, a store
// outage's start and backoff, and the backoff of a failed Head read.
type loopState struct {
	armed  time.Time
	outage time.Time // when the store started failing; zero while it works
	store  backoff
	head   backoff
}

// backoff is a retry time that moves out by a wait doubling from
// storeRetryFirst to storeRetryMax at each failure, cleared at a success.
type backoff struct {
	at   time.Time
	wait time.Duration
}

func (b *backoff) fail(now time.Time) {
	b.wait = min(max(2*b.wait, storeRetryFirst), storeRetryMax)
	b.at = now.Add(b.wait)
}

// sendBackoff is the senders' backoff after a failed store write, which
// holds every hand-off until its time; the senders write it and the
// delivery loop reads it.
type sendBackoff struct {
	b  backoff
	mu sync.Mutex
}

func (h *sendBackoff) fail(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.b.fail(now)
}

func (h *sendBackoff) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.b = backoff{}
}

func (h *sendBackoff) until() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b.at
}

// Run owns toast's goroutines: the key's opening, the delivery loop, the 4
// senders and the calendar loop. It opens or makes the VAPID key pair,
// retrying a store error with backoff to 30 s while browser delivery stays
// off and in-app toasts still list. It returns when ctx ends, after every
// goroutine returns: a send in flight has 10 s to finish and its answer 5 s to
// be written.
func (s *Service) Run(ctx context.Context) error {
	if err := s.start(); err != nil {
		return err
	}
	stop := s.listen()
	defer stop()
	var wg sync.WaitGroup
	wg.Go(func() { s.keyLoop(ctx) })
	wg.Go(func() { s.deliveryLoop(ctx) })
	for _, b := range s.beats.senders {
		wg.Go(func() { s.sender(ctx, b) })
	}
	wg.Go(func() { s.calendarLoop(ctx) })
	wg.Wait()
	return nil
}

// signal wakes the delivery loop without blocking.
func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// deliveryLoop runs a pass at start and after every wake, then waits on
// one timer armed for the earliest stored time the pass read.
func (s *Service) deliveryLoop(ctx context.Context) {
	b := s.beats.delivery
	for {
		sends, next := s.deliveryStep(ctx)
		s.queue.add(sends)
		b.Beat()
		if !s.awaitDelivery(ctx, b, next) {
			return
		}
	}
}

// awaitDelivery waits for a wake or next, beating on the lease's C, and
// reports false once ctx ends.
func (s *Service) awaitDelivery(ctx context.Context, b beat, next time.Time) bool {
	var timer <-chan time.Time
	if !next.IsZero() {
		t := s.clock.NewTimer(next.Sub(s.clock.Now()))
		defer t.Stop()
		timer = t.C()
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-b.C():
			b.Beat()
		case <-s.wake:
			return true
		case <-timer:
			return true
		}
	}
}

// deliveryStep runs one pass and the deletions after Forget, and answers the
// pass's deliveries for the senders and when the loop acts next: the pass's
// time, or the store's backoff after a failure. A pass that committed hands
// off its deliveries even when a deletion fails.
func (s *Service) deliveryStep(ctx context.Context) ([]store.Delivery, time.Time) {
	p, err := s.deliveryPass(ctx)
	if err == nil {
		err = s.forgetPass(ctx)
	}
	now := s.clock.Now()
	if err != nil {
		if ctx.Err() != nil {
			return nil, time.Time{}
		}
		s.loop.armed = s.storeFailed(ctx, now)
		return p.sends, s.loop.armed
	}
	s.storeWorks(ctx, now)
	next := now.Add(deliveryIdle)
	if !p.next.IsZero() && p.next.Before(next) {
		next = p.next
	}
	s.loop.armed = next
	s.metrics.lastSuccess.Set(float64(now.Unix()))
	s.metrics.deadline.Set(float64(next.Unix()))
	return p.sends, next
}

// storeFailed logs an outage's start once and answers the retry's time.
func (s *Service) storeFailed(ctx context.Context, now time.Time) time.Time {
	l := &s.loop
	if l.outage.IsZero() {
		l.outage = now
		s.log().Log(ctx, slog.LevelWarn, "toast.store.unavailable", "code", codeStore)
	}
	l.store.fail(now)
	return l.store.at
}

// storeWorks logs an outage's end with its duration.
func (s *Service) storeWorks(ctx context.Context, now time.Time) {
	l := &s.loop
	if !l.outage.IsZero() {
		s.log().Log(ctx, slog.LevelInfo, "toast.store.available", "duration_seconds", now.Sub(l.outage).Seconds())
	}
	l.outage, l.store = time.Time{}, backoff{}
}

// sender sends the deliveries the loop hands off, one at a time, and wakes
// the loop after each so it arms for the time the answer stored.
func (s *Service) sender(ctx context.Context, b beat) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.C():
			b.Beat()
		case <-s.queue.ready:
			for d, ok := s.queue.take(); ok && ctx.Err() == nil; d, ok = s.queue.take() {
				s.sendOne(ctx, &d)
				b.Beat()
			}
		}
	}
}

// sendOne makes d's attempt, releases it and wakes the loop to arm for the
// time the answer stored. An error leaves the delivery pending, as it was,
// and moves the senders' backoff out, so the loop hands it off again at the
// backoff's time and never spins on it.
func (s *Service) sendOne(ctx context.Context, d *store.Delivery) {
	err := s.sendDelivery(ctx, d)
	s.queue.done(d)
	if err != nil {
		s.sendHold.fail(s.clock.Now())
		s.log().Log(ctx, slog.LevelDebug, "toast.delivery.attempt", "toast_id", d.ToastID, "subscription_id", d.SubscriptionID, "code", "unrecorded")
	} else {
		s.sendHold.clear()
	}
	s.signal()
}

// driver runs a Service synchronously for toasttest. calendar is when the
// calendar pass runs next, a minute after the last, as RunLoop runs it.
type driver struct {
	calendar time.Time
	stop     func() // what listen answered
	s        *Service
}

func init() {
	testhook.New = func(cfg any, h testhook.Hooks) (testhook.Driver, error) {
		c, ok := cfg.(Config)
		if !ok {
			return nil, fmt.Errorf("%w: testhook.New takes a toast.Config, got %T", ErrConfig, cfg)
		}
		s, err := newService(&c, h)
		if err != nil {
			return nil, err
		}
		return &driver{s: s}, nil
	}
}

func (d *driver) Service() any { return d.s }

func (d *driver) Run(ctx context.Context) error { return d.s.Run(ctx) }

// Start opens the key and runs the calendar's and the delivery loop's
// start passes.
func (d *driver) Start(ctx context.Context) error {
	if err := d.s.start(); err != nil {
		return err
	}
	d.stop = d.s.listen()
	d.s.keyStep(ctx)
	d.calendarPass(ctx)
	d.woken() // the start pass reads every stored time, so it answers the wakes before it
	d.deliver(ctx)
	return nil
}

// Step runs the key's retry, the calendar pass once its minute has come,
// and a delivery pass when a wake is pending or the armed time has come,
// as the loops would.
func (d *driver) Step(ctx context.Context) error {
	if d.s.keyDue() {
		d.s.keyStep(ctx)
	}
	if !d.s.clock.Now().Before(d.calendar) {
		d.calendarPass(ctx)
	}
	if d.woken() {
		d.deliver(ctx)
	}
	_, err := d.s.syncKey(ctx)
	d.hear()
	return err
}

// calendarPass runs one pass as calendarLoop's job does.
func (d *driver) calendarPass(ctx context.Context) {
	d.calendar = d.s.clock.Now().Add(calendarEvery)
	d.s.calendarPass(ctx)
	d.s.beats.calendar.Beat()
}

// woken hears every save until now, takes the pending wake and reports whether
// a pass is due.
func (d *driver) woken() bool {
	d.hear()
	woken := false
	select {
	case <-d.s.wake:
		woken = true
	default:
	}
	armed := d.s.loop.armed
	return woken || !armed.IsZero() && !d.s.clock.Now().Before(armed)
}

// hear has the Service told of every save until now.
func (d *driver) hear() {
	d.stop()
	d.stop = d.s.listen()
}

// deliver runs a pass and its sends in order, as the senders make them, and
// another after them, as each send's wake would, until a pass hands nothing
// off. A store error is the loop's or the senders' backoff, retried at its
// time.
func (d *driver) deliver(ctx context.Context) {
	for {
		sends, _ := d.s.deliveryStep(ctx)
		if len(sends) == 0 {
			return
		}
		d.s.queue.add(sends)
		for row, ok := d.s.queue.take(); ok; row, ok = d.s.queue.take() {
			d.s.sendOne(ctx, &row)
		}
	}
}
