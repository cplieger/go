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

// commit counts one more write against every window of cfg's WriteCap
// and adds it to the store before the attempt is sent, by rule 7 of
// docs/write-cap.md; an ended ctx answers its own error.
func (g *Gate) commit(ctx context.Context, cfg *Config) error {
	wc, store := cfg.WriteCap, liveWrites{cfg.WriteCap.Store}
	w := &g.writes
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	longest := time.Duration(0)
	for _, win := range wc.Windows {
		longest = max(longest, win.Window)
	}
	if err := store.PruneBefore(ctx, now.Add(-longest)); err != nil && ctx.Err() == nil {
		cfg.Logger.ErrorContext(ctx, "callgate: the write cap's old writes could not be pruned", "gate", g.name, "err_class", storeErrClass(err))
	}
	until, fits, err := room(ctx, store, wc.Windows, now)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return &RefusedError{Code: CodeStoreUnavailable, Service: cfg.Service, Err: cause(err)}
	case !fits:
		return &RefusedError{Code: CodeWriteCapReached, Service: cfg.Service, Until: until}
	}
	if err := store.AddWrite(ctx, now); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return &RefusedError{Code: CodeStoreUnavailable, Service: cfg.Service, Err: cause(err)}
	}
	return nil
}

// room reports whether one more write fits every window, and when it does
// not, the latest moment across the refusing windows it would: zero when
// one refusing window has no known moment.
func room(ctx context.Context, store liveWrites, windows []WriteWindow, now time.Time) (until time.Time, fits bool, err error) {
	fits, unknown := true, false
	for _, win := range windows {
		at, ok, err := fitAt(ctx, store, win, now)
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
func fitAt(ctx context.Context, store liveWrites, win WriteWindow, now time.Time) (at time.Time, ok bool, err error) {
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

// liveWrites is the write cap's one way to its WriteStore: no call starts
// once ctx has ended, which answers ctx's error instead.
type liveWrites struct{ s WriteStore }

func (w liveWrites) CountSince(ctx context.Context, since time.Time) (int, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return 0, time.Time{}, err
	}
	return w.s.CountSince(ctx, since)
}

func (w liveWrites) AddWrite(ctx context.Context, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return w.s.AddWrite(ctx, at)
}

func (w liveWrites) PruneBefore(ctx context.Context, before time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return w.s.PruneBefore(ctx, before)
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
