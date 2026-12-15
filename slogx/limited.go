package slogx

import (
	"container/list"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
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
	// order holds the keys in keys by window start, oldest first, so the
	// windows that have ended are at its front.
	order    *list.List
	overflow window
	every    time.Duration
	maxKeys  int
	mu       sync.Mutex
}

// window is one key's window. opened is false until the window's first line,
// so a clock that reads the zero Time still opens one. elem is the key's
// element in Limited.order, nil for the overflow window.
type window struct {
	start      time.Time
	elem       *list.Element
	suppressed int
	opened     bool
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
	return &Limited{keys: make(map[string]*window), order: list.New(), every: every, maxKeys: maxKeys}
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
// overflow window. At the cap, a key whose window has ended gives up its slot
// to a new key and moves any count it holds to the overflow window. The
// overflow window's count spans many keys, so the line that reports it carries
// suppressed=<n> overflow=true. That line is the next overflow line, or, once
// the overflow window has ended, the line of the next key to take a slot,
// whichever comes first. A key that logged through the overflow window can log
// once more on its own when a slot frees before that window ends.
func (l *Limited) Log(ctx context.Context, logger *slog.Logger, level slog.Level, key, msg string, args ...any) {
	if !logger.Enabled(ctx, level) {
		return
	}
	ok, n, overflow := l.admit(key)
	if !ok {
		return
	}
	if n > 0 {
		// Clip makes append copy, so the caller's backing array is never
		// written.
		args = append(slices.Clip(args), "suppressed", n)
		if overflow {
			args = append(args, "overflow", true)
		}
	}
	logger.Log(ctx, level, msg, args...)
}

// admit reports whether an occurrence of key logs now and, when it does, how
// many occurrences it reports held back and whether that count is the
// overflow window's.
func (l *Limited) admit(key string) (ok bool, suppressed int, overflow bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Read under the lock, so the times compared never run backwards.
	clock := l.Now
	if clock == nil {
		clock = time.Now
	}
	now := clock()
	if w := l.keys[key]; w != nil {
		ok, suppressed = w.admit(now, l.every)
		if ok {
			l.order.MoveToBack(w.elem)
		}
		return ok, suppressed, false
	}
	if !l.claim(key, now) {
		ok, suppressed = l.overflow.admit(now, l.every)
		return ok, suppressed, true
	}
	// A new key's window holds nothing back, so its line reports the overflow
	// window's count unless that window is still open to report it.
	if l.overflow.due(now, l.every) {
		suppressed, l.overflow.suppressed = l.overflow.suppressed, 0
	}
	return true, suppressed, true
}

// claim opens a window for key and reports whether it found a slot for it.
func (l *Limited) claim(key string, now time.Time) bool {
	if len(l.keys) >= l.maxKeys {
		l.sweep(now)
	}
	if len(l.keys) >= l.maxKeys {
		return false
	}
	// Clone, so a key cut from a larger string does not keep that string.
	key = strings.Clone(key)
	l.keys[key] = &window{start: now, elem: l.order.PushBack(key), opened: true}
	return true
}

// sweep frees every key whose window has ended, moving its count to the
// overflow window. It stops at the first window still open, since every
// window after it opened no earlier.
func (l *Limited) sweep(now time.Time) {
	for e := l.order.Front(); e != nil; e = l.order.Front() {
		k, _ := e.Value.(string)
		w := l.keys[k]
		if !w.due(now, l.every) {
			return
		}
		l.overflow.suppressed += w.suppressed
		delete(l.keys, k)
		l.order.Remove(e)
	}
}

// due reports whether w's next occurrence logs: w was never opened or its
// window has ended.
func (w *window) due(now time.Time, every time.Duration) bool {
	return !w.opened || now.Sub(w.start) >= every
}

func (w *window) admit(now time.Time, every time.Duration) (ok bool, suppressed int) {
	if !w.due(now, every) {
		w.suppressed++
		return false, 0
	}
	suppressed, w.start, w.suppressed, w.opened = w.suppressed, now, 0, true
	return true, suppressed
}
