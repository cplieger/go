package slogx

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// tally counts the lines a Limited writes and the occurrences they report
// held back.
type tally struct {
	lines, suppressed int
}

func (*tally) Enabled(context.Context, slog.Level) bool { return true }

func (t *tally) Handle(_ context.Context, r slog.Record) error {
	t.lines++
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "suppressed" {
			t.suppressed += int(a.Value.Int64())
		}
		return true
	})
	return nil
}

func (t *tally) WithAttrs([]slog.Attr) slog.Handler { return t }

func (t *tally) WithGroup(string) slog.Handler { return t }

// FuzzLimited_countsEveryOccurrence drives one Limited with a sequence of
// keys and clock steps. Every occurrence is either a line, a count a line
// reported, or a count still held, and the map never passes its cap. Once
// every window has ended, a new key's line reports what the overflow window
// held.
func FuzzLimited_countsEveryOccurrence(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0x40, 0})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 0x60, 6, 7, 0x40, 0})
	f.Add([]byte{0, 0, 0x20, 1, 2, 3, 0x60, 4, 4, 4, 0x60, 5})
	f.Fuzz(func(t *testing.T, ops []byte) {
		const maxKeys = 3
		now := time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC)
		l := NewLimited(time.Minute, maxKeys)
		l.Now = func() time.Time { return now }
		var out tally
		logger := slog.New(&out)
		for _, op := range ops {
			now = now.Add(time.Duration(op>>5) * 20 * time.Second)
			l.Log(t.Context(), logger, slog.LevelWarn, string(rune('a'+op%8)), "m")
			if len(l.keys) > maxKeys {
				t.Fatalf("the map holds %d keys, over its cap of %d", len(l.keys), maxKeys)
			}
			checkOrder(t, l)
		}
		held := l.overflow.suppressed
		for _, w := range l.keys {
			held += w.suppressed
		}
		if got := out.lines + out.suppressed + held; got != len(ops) {
			t.Errorf("%d lines + %d reported + %d held = %d, want %d occurrences",
				out.lines, out.suppressed, held, got, len(ops))
		}
		now = now.Add(time.Minute)
		l.Log(t.Context(), logger, slog.LevelWarn, "new", "m")
		if l.overflow.suppressed != 0 {
			t.Errorf("a new key after every window ended left %d in the overflow window", l.overflow.suppressed)
		}
		held = 0
		for _, w := range l.keys {
			held += w.suppressed
		}
		if got := out.lines + out.suppressed + held; got != len(ops)+1 {
			t.Errorf("after a new key, %d lines + %d reported + %d held = %d, want %d occurrences",
				out.lines, out.suppressed, held, got, len(ops)+1)
		}
	})
}

// checkOrder fails t unless l.order holds exactly the keys in l.keys, each
// window's element is its key's, and the windows run oldest first.
func checkOrder(t *testing.T, l *Limited) {
	t.Helper()
	if l.order.Len() != len(l.keys) {
		t.Fatalf("the order list holds %d keys, the map %d", l.order.Len(), len(l.keys))
	}
	var last time.Time
	for e := l.order.Front(); e != nil; e = e.Next() {
		k, _ := e.Value.(string)
		w := l.keys[k]
		if w == nil || w.elem != e {
			t.Fatalf("the order list holds %q, which the map does not point back to", k)
		}
		if w.start.Before(last) {
			t.Fatalf("%q opened at %v, before the window ahead of it at %v", k, w.start, last)
		}
		last = w.start
	}
}
