package toast

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
)

const (
	// pageLinger is how long a page counts as open after its end, and every
	// account's after the process start, so a reload, a stream that begins
	// again and an update of the app push nothing the page shows a moment
	// later.
	pageLinger = 10 * time.Second
	// offerFor is how long a toast waits for an open page to show it.
	offerFor = 10 * time.Second
	maxShown = 100
)

// pages counts each account's open pages in memory. The zero value is ready.
type pages struct {
	open    map[string]int
	ended   map[string]time.Time // account to the end of its last page, while none is open
	mu      sync.Mutex
	counted bool // the app has called PageOpen
}

func (pg *pages) begin(account string) {
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.open == nil {
		pg.open, pg.ended = map[string]int{}, map[string]time.Time{}
	}
	pg.counted = true
	pg.open[account]++
}

func (pg *pages) end(account string, now time.Time) {
	pg.mu.Lock()
	defer pg.mu.Unlock()
	maps.DeleteFunc(pg.ended, func(_ string, at time.Time) bool { return !now.Before(at.Add(pageLinger)) })
	pg.open[account]--
	if pg.open[account] == 0 {
		delete(pg.open, account)
		pg.ended[account] = now
	}
}

func (pg *pages) has(account string, now time.Time) bool {
	pg.mu.Lock()
	defer pg.mu.Unlock()
	at, ended := pg.ended[account]
	return pg.open[account] > 0 || ended && now.Before(at.Add(pageLinger))
}

// PageOpen counts one open page of account until the end it answers is
// called. Call it where the page's live stream begins, for a session and
// never for an API key, and call end when that stream ends; a second end
// does nothing. While a page is open a toast waits 10 seconds for it to say
// Shown before it goes to the browser. A page counts for 10 more seconds
// after its end, and everybody's for the first 10 of the process.
func (s *Service) PageOpen(account string) (end func()) {
	s.pages.begin(account)
	return sync.OnceFunc(func() { s.pages.end(account, s.clock.Now()) })
}

// Shown is one toast that has appeared on a page: its View's ID and Rev.
type Shown struct {
	ID  string
	Rev uint64
}

// Shown takes back the browser notifications not yet sent of the toasts a
// page of p's has shown while it was visible and in front. The toasts stay
// open. One that is closed, has a newer Rev, is not p's or may not be read by
// p is left as it is and answered like the others, as is one of a LockedBoth
// kind and one its kind's Hold still holds. An API key takes nothing back. It
// answers an errcode.FieldErrors on shown for more than 100.
func (s *Service) Shown(ctx context.Context, p Principal, shown []Shown) error {
	switch {
	case len(shown) > maxShown:
		return errcode.FieldErrors{{Path: "shown", Code: errcode.FieldRange}}
	case p.Key || len(shown) == 0:
		return nil
	}
	s.uncounted()
	return s.cfg.Store.Update(ctx, func(tx Tx) error {
		for _, one := range shown {
			row, found, err := tx.Toast(one.ID)
			if err != nil {
				return err
			}
			if _, ok := s.readable(ctx, p, &row); !found || !ok || row.Rev != one.Rev || !takesBack(&row) {
				continue
			}
			if err := s.cancelPush(tx, &row); err != nil {
				return err
			}
		}
		return nil
	})
}

// takesBack reports whether a page's word that it showed row ends row's
// push. A closed row has none waiting, but for a locked one's.
func takesBack(row *ToastRow) bool { return !row.Locked && row.Push.State != PushHeld }

// uncounted logs once that a page says what it showed in an app that never
// called PageOpen, where every toast goes to the browser at once.
func (s *Service) uncounted() {
	s.pages.mu.Lock()
	counted := s.pages.counted
	s.pages.mu.Unlock()
	if !counted && !s.starting(s.clock.Now()) {
		s.logOnce("uncounted", slog.LevelError, "toast.page.uncounted")
	}
}

// starting reports whether the process is so young that its pages may not
// have come back yet.
func (s *Service) starting(now time.Time) bool { return now.Before(s.started.Add(pageLinger)) }

// pageOpen reports whether account has a page open, or may have one.
func (s *Service) pageOpen(account string, now time.Time) bool {
	return s.starting(now) || s.pages.has(account, now)
}

// actsAt is when the loop acts on a held or offered row: its own time, and
// no sooner than pageLinger after the process start.
func (s *Service) actsAt(p Push) time.Time {
	if floor := s.started.Add(pageLinger); floor.After(p.HoldUntil) {
		return floor
	}
	return p.HoldUntil
}
