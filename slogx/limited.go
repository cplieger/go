package slogx

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Limited logs a line that would otherwise repeat at most once per window for
// each key, and counts the occurrences it holds back. The zero value is not
// usable: build one with NewLimited. Its methods are safe for concurrent use.
type Limited struct {
	// Now is the clock Log reads; nil means time.Now. Set it before the first
	// Log, as a test does to step through windows.
	Now func() time.Time

	keys map[string]*window
	// nextSweep is no later than the end of any window in keys, so a sweep
	// before it would free nothing.
	nextSweep time.Time
	overflow  window
	every     time.Duration
	maxKeys   int
	mu        sync.Mutex
}

// window is one key's open window. A zero start is a window never opened.
type window struct {
	start      time.Time
	suppressed int
}

// NewLimited returns a Limited whose windows last every and whose map holds
// at most maxKeys keys. It panics if every or maxKeys is not positive, the
// way NewHandler panics on an invalid Format.
func NewLimited(every time.Duration, maxKeys int) *Limited {
	if every <= 0 {
		panic("slogx: invalid Limited window " + every.String())
	}
	if maxKeys <= 0 {
		panic("slogx: invalid Limited key cap " + strconv.Itoa(maxKeys))
	}
	return &Limited{keys: make(map[string]*window), every: every, maxKeys: maxKeys}
}

// Log writes msg with args at level through logger for the first occurrence
// of key in a window and counts every later one until the window ends. The
// next line logged for key carries suppressed=<n> when it held back n. The key
// only selects the window and is never logged, so a value the caller wants in
// the line goes in args. An occurrence at a level logger does not enable is
// neither logged nor counted. The line is written after Log releases its lock,
// so a slow handler never holds up another caller.
//
// Once the map holds maxKeys keys, every new key shares one overflow window.
// An overflow line is the caller's own line, from whichever key opened the
// overflow window, and its suppressed count spans every key counted there. At
// the cap, a key whose window has ended gives up its slot to a new key and
// moves any count it holds to the overflow window, so no occurrence goes
// uncounted.
func (l *Limited) Log(ctx context.Context, logger *slog.Logger, level slog.Level, key, msg string, args ...any) {
	if !logger.Enabled(ctx, level) {
		return
	}
	ok, n := l.admit(key)
	if !ok {
		return
	}
	if n > 0 {
		// Clip makes append copy, so the caller's backing array is never
		// written.
		args = append(slices.Clip(args), "suppressed", n)
	}
	logger.Log(ctx, level, msg, args...)
}

// admit reports whether an occurrence of key logs now and, when it does, how
// many occurrences its window held back.
func (l *Limited) admit(key string) (ok bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Read under the lock, so the times compared never run backwards.
	clock := l.Now
	if clock == nil {
		clock = time.Now
	}
	now := clock()
	w := l.keys[key]
	if w == nil {
		w = l.slot(key, now)
	}
	return w.admit(now, l.every)
}

// slot returns a new window for key, or the overflow window when every slot
// holds an open window.
func (l *Limited) slot(key string, now time.Time) *window {
	if len(l.keys) >= l.maxKeys && !now.Before(l.nextSweep) {
		l.sweep(now)
	}
	if len(l.keys) >= l.maxKeys {
		return &l.overflow
	}
	w := &window{}
	l.keys[key] = w
	return w
}

// sweep frees every key whose window has ended, moving its count to the
// overflow window.
func (l *Limited) sweep(now time.Time) {
	l.nextSweep = time.Time{}
	for k, w := range l.keys {
		end := w.start.Add(l.every)
		if !now.Before(end) {
			l.overflow.suppressed += w.suppressed
			delete(l.keys, k)
		} else if l.nextSweep.IsZero() || end.Before(l.nextSweep) {
			l.nextSweep = end
		}
	}
}

func (w *window) admit(now time.Time, every time.Duration) (ok bool, suppressed int) {
	if !w.start.IsZero() && now.Sub(w.start) < every {
		w.suppressed++
		return false, 0
	}
	suppressed, w.start, w.suppressed = w.suppressed, now, 0
	return true, suppressed
}
