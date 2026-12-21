package callgate

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// writes serializes the write cap's check and commit, the store's I/O
// included, so two writes never both take a window's last room.
type writes struct {
	mu sync.Mutex
}

// commit checks every window of wc for one more write and commits it to
// the store before the attempt is sent. A full window refuses with
// write_cap_reached, Until the latest moment across the refusing windows at
// which the write fits, zero when one has no known moment; a store that
// cannot be read or written refuses with store_unavailable. The store cannot
// take a write back, so a write grant then refuses stays counted until it
// ages out of its windows: it only over-refuses, by one unit, and recovers
// on its own. An attempt whose ctx ends before its write is added counts
// nothing and answers ctx's error, never store_unavailable.
func (g *Gate) commit(ctx context.Context, wc *WriteCap, svc string) error {
	g.mu.Lock()
	name, logger := g.name, g.logger
	g.mu.Unlock()
	w := &g.writes
	w.mu.Lock()
	defer w.mu.Unlock()
	// The lock and each store call can outlast ctx.
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	longest := time.Duration(0)
	for _, win := range wc.Windows {
		longest = max(longest, win.Window)
	}
	if err := wc.Store.PruneBefore(ctx, now.Add(-longest)); err != nil {
		logger.ErrorContext(ctx, "callgate: the write cap's old writes could not be pruned", "gate", name, "err_class", storeErrClass(err))
	}
	until, fits, err := room(ctx, wc, now)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return &RefusedError{Code: CodeStoreUnavailable, Service: svc, Err: cause(err)}
	case !fits:
		return &RefusedError{Code: CodeWriteCapReached, Service: svc, Until: until}
	}
	if err := wc.Store.AddWrite(ctx, now); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return &RefusedError{Code: CodeStoreUnavailable, Service: svc, Err: cause(err)}
	}
	return nil
}

// room reports whether one more write fits every window of wc, and when it
// does not, the latest moment across the refusing windows it would: zero
// when one refusing window has no known moment.
func room(ctx context.Context, wc *WriteCap, now time.Time) (until time.Time, fits bool, err error) {
	fits, unknown := true, false
	for _, win := range wc.Windows {
		at, ok, err := fitAt(ctx, wc.Store, win, now)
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

// fitAt reports whether one more write fits win, and when it does not, the
// moment it would; ok false with a zero time is no known moment, a store
// that answers the same oldest write past it, which would otherwise loop
// forever under the write lock.
func fitAt(ctx context.Context, store WriteStore, win WriteWindow, now time.Time) (at time.Time, ok bool, err error) {
	// A write leaves its window Window after it was made, so one made
	// exactly Window ago no longer counts.
	counted, oldest, err := store.CountSince(ctx, now.Add(1-win.Window))
	if err != nil {
		return time.Time{}, false, err
	}
	// Limit is at least 1, so the loop ends before counted reaches 0.
	excess := counted + 1 - win.Limit
	if excess <= 0 {
		return time.Time{}, true, nil
	}
	for excess > 0 {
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
	}
	return at, false, nil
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
