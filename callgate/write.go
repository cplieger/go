package callgate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Reservation is write-cap units taken by Reserve, drawn one per write Wrap
// sends under it.
type Reservation struct {
	deadline time.Time // Reserve's context deadline, zero when none
	g        *Gate
	// wc is the write cap r was taken under: its writes count against its
	// Store and its Mutates whatever the gate's Config reads by then.
	wc    *WriteCap
	done  <-chan struct{}
	units int // guarded by g.writes.mu
}

// writes is the write cap's running reservations. Its lock is not the
// service's: the store's I/O runs under it, so every check sees each write
// as reserved or counted, never neither.
type writes struct {
	held []*Reservation
	mu   sync.Mutex
}

// Reserve checks the write cap for n writes and takes them in one step,
// counting each window's stored writes and the units running reservations
// hold. A window n would pass refuses with write_cap_reached, Until the
// latest moment across the refusing windows at which n fits again (zero when
// none is known); an unreadable store refuses with store_unavailable. No
// WriteCap, n below 1 or above a window's Limit is an error. The units come
// back at Release or when ctx ends, so reserve under the context the writes
// are sent on.
func (g *Gate) Reserve(ctx context.Context, n int) (*Reservation, error) {
	g.mu.Lock()
	wc, svc, name, logger := g.cfg.WriteCap, g.cfg.Service, g.name, g.logger
	g.mu.Unlock()
	longest, err := wc.reservable(n)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	w := &g.writes
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	held := w.sweep(now)
	if perr := wc.Store.PruneBefore(ctx, now.Add(-longest)); perr != nil {
		logger.ErrorContext(ctx, "callgate: the write cap's old writes could not be pruned", "gate", name, "err", perr)
	}
	until, fits, err := w.room(ctx, wc, now, held, n)
	switch {
	case err != nil:
		return nil, &RefusedError{Code: CodeStoreUnavailable, Service: svc, Err: err}
	case !fits:
		return nil, &RefusedError{Code: CodeWriteCapReached, Service: svc, Until: until}
	}
	r := &Reservation{g: g, wc: wc, done: ctx.Done(), units: n}
	r.deadline, _ = ctx.Deadline()
	w.held = append(w.held, r)
	return r, nil
}

// reservable returns wc's longest window when n writes can ever be reserved
// under it.
func (wc *WriteCap) reservable(n int) (time.Duration, error) {
	if wc == nil {
		return 0, errors.New("callgate: Reserve needs a Config.WriteCap")
	}
	if n < 1 {
		return 0, fmt.Errorf("callgate: Reserve(%d): n must be 1 or more", n)
	}
	longest := time.Duration(0)
	for i, win := range wc.Windows {
		if n > win.Limit {
			return 0, fmt.Errorf("callgate: Reserve(%d) can never fit Config.WriteCap.Windows[%d], whose Limit is %d", n, i, win.Limit)
		}
		longest = max(longest, win.Window)
	}
	return longest, nil
}

// Release drops the units r still holds; it writes nothing and may be called
// more than once.
func (r *Reservation) Release() {
	if r == nil {
		return
	}
	w := &r.g.writes
	w.mu.Lock()
	defer w.mu.Unlock()
	r.units = 0
	w.held = slices.DeleteFunc(w.held, func(h *Reservation) bool { return h == r })
}

// WithReservation carries r for the call's writes to draw on in Wrap.
func WithReservation(ctx context.Context, r *Reservation) context.Context {
	return context.WithValue(ctx, reservationKey, r)
}

// live reports whether r still holds units: not released, not spent, and
// its context not ended; w.mu is held.
func (r *Reservation) live(now time.Time) bool {
	if r.units < 1 || (!r.deadline.IsZero() && !now.Before(r.deadline)) {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// sweep drops the reservations that hold nothing any more and sums the
// units the rest hold; w.mu is held.
func (w *writes) sweep(now time.Time) int {
	w.held = slices.DeleteFunc(w.held, func(r *Reservation) bool { return !r.live(now) })
	units := 0
	for _, r := range w.held {
		units += r.units
	}
	return units
}

// room reports whether n more units fit every window beside held, and when
// they do not, the latest moment across the refusing windows they would:
// zero when one refusing window has no known moment; w.mu is held.
func (w *writes) room(ctx context.Context, wc *WriteCap, now time.Time, held, n int) (until time.Time, fits bool, err error) {
	fits, unknown := true, false
	for _, win := range wc.Windows {
		at, ok, err := w.fitAt(ctx, wc.Store, win, now, held, n)
		if err != nil {
			return time.Time{}, false, err
		}
		if ok {
			continue
		}
		fits = false
		unknown = unknown || at.IsZero()
		if at.After(until) {
			until = at
		}
	}
	if unknown {
		until = time.Time{}
	}
	return until, fits, nil
}

// fitAt reports whether n more units fit win beside held, and when they do
// not, the moment they would; ok false with a zero time is no known moment,
// a store that answers the same oldest write past it, which would otherwise
// loop forever under w.mu; w.mu is held.
func (w *writes) fitAt(ctx context.Context, store WriteStore, win WriteWindow, now time.Time, held, n int) (at time.Time, ok bool, err error) {
	// A write leaves its window Window after it was made, so one made
	// exactly Window ago no longer counts.
	counted, oldest, err := store.CountSince(ctx, now.Add(1-win.Window))
	if err != nil {
		return time.Time{}, false, err
	}
	excess := counted + held + n - win.Limit
	if excess <= 0 {
		return time.Time{}, true, nil
	}
	ends := w.deadlines()
	for excess > 0 {
		writeLeaves := counted > 0 && (len(ends) == 0 || !ends[0].deadline.Before(oldest.Add(win.Window)))
		switch {
		case writeLeaves:
			at = oldest.Add(win.Window)
			next, nextOldest, err := store.CountSince(ctx, oldest.Add(1))
			if err != nil {
				return time.Time{}, false, err
			}
			if next > 0 && !nextOldest.After(oldest) {
				return time.Time{}, false, nil
			}
			excess -= counted - next
			counted, oldest = next, nextOldest
		case len(ends) > 0:
			at = ends[0].deadline
			excess -= ends[0].units
			ends = ends[1:]
		default:
			return time.Time{}, false, nil
		}
	}
	return at, false, nil
}

// deadlines returns the held reservations that end at a deadline, soonest
// first; w.mu is held.
func (w *writes) deadlines() []*Reservation {
	ends := make([]*Reservation, 0, len(w.held))
	for _, r := range w.held {
		if !r.deadline.IsZero() {
			ends = append(ends, r)
		}
	}
	slices.SortFunc(ends, func(a, b *Reservation) int { return a.deadline.Compare(b.deadline) })
	return ends
}

// turnOver commits a write attempt to the store and draws one unit from its
// context's reservation, under the write lock and before the attempt is
// sent.
func (g *Gate) turnOver(r *http.Request, res *Reservation, wc *WriteCap, svc string) error {
	ctx := r.Context()
	w := &g.writes
	w.mu.Lock()
	defer w.mu.Unlock()
	if res == nil || res.g != g || !res.live(time.Now()) {
		return &RefusedError{Code: CodeWriteUnreserved, Service: svc}
	}
	if err := wc.Store.AddWrite(ctx, time.Now()); err != nil {
		return &RefusedError{Code: CodeStoreUnavailable, Service: svc, Err: err}
	}
	res.units--
	return nil
}

// mutates reports whether r, with its write fact, counts toward wc:
// wc.Mutates when set, else the fact when known, else every method RFC 9110
// section 9.2.1 does not define as safe.
func mutates(wc *WriteCap, r *http.Request, write, known bool) bool {
	switch {
	case wc.Mutates != nil:
		return wc.Mutates(r)
	case known:
		return write
	}
	return !safe(r.Method)
}
