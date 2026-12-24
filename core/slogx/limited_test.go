package slogx_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/slogx"
)

const window = time.Minute

// stepClock is a Limited's clock that moves only when the test steps it.
type stepClock struct{ now time.Time }

func (c *stepClock) Now() time.Time { return c.now }

func (c *stepClock) step(d time.Duration) { c.now = c.now.Add(d) }

// newLimited returns a Limited on a stepped clock and a logger whose lines,
// stripped of their time, land in the returned buffer.
func newLimited(maxKeys int, level slog.Leveler) (*slogx.Limited, *stepClock, *slog.Logger, *bytes.Buffer) {
	clock := &stepClock{now: time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC)}
	l := slogx.NewLimited(window, maxKeys)
	l.Now = clock.Now
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	return l, clock, logger, &buf
}

func wantLines(t *testing.T, buf *bytes.Buffer, want ...string) {
	t.Helper()
	got := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if buf.Len() == 0 {
		got = nil
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLimitedLog(t *testing.T) {
	ctx := t.Context()
	t.Run("counts within a window and reports on the next line", func(t *testing.T) {
		l, clock, logger, buf := newLimited(8, nil)
		for range 3 {
			l.Log(ctx, logger, slog.LevelError, "store", "store failed", "table", "t1")
		}
		clock.step(window)
		l.Log(ctx, logger, slog.LevelError, "store", "store failed", "table", "t1")
		wantLines(t, buf,
			`level=ERROR msg="store failed" table=t1`,
			`level=ERROR msg="store failed" table=t1 suppressed=2`)
	})
	t.Run("a line that held nothing back carries no count", func(t *testing.T) {
		l, clock, logger, buf := newLimited(8, nil)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		wantLines(t, buf, `level=WARN msg=refused`, `level=WARN msg=refused`)
	})
	t.Run("the window runs from the line that logged", func(t *testing.T) {
		l, clock, logger, buf := newLimited(8, nil)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		clock.step(window - time.Nanosecond)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		clock.step(time.Nanosecond)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		wantLines(t, buf, `level=WARN msg=refused`, `level=WARN msg=refused suppressed=1`)
	})
	t.Run("each key has its own window", func(t *testing.T) {
		l, _, logger, buf := newLimited(8, nil)
		l.Log(ctx, logger, slog.LevelWarn, "uid-1", "refused", "uid", 1)
		l.Log(ctx, logger, slog.LevelWarn, "uid-2", "refused", "uid", 2)
		l.Log(ctx, logger, slog.LevelWarn, "uid-1", "refused", "uid", 1)
		wantLines(t, buf, `level=WARN msg=refused uid=1`, `level=WARN msg=refused uid=2`)
	})
	t.Run("the key is never logged", func(t *testing.T) {
		l, clock, logger, buf := newLimited(1, nil)
		const key = "peer-chose-this\nlevel=ERROR msg=forged"
		l.Log(ctx, logger, slog.LevelWarn, key, "refused")
		l.Log(ctx, logger, slog.LevelWarn, key+"2", "refused")
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, key, "refused")
		if strings.Contains(buf.String(), "peer-chose-this") {
			t.Errorf("a line holds the key:\n%s", buf)
		}
	})
	t.Run("keys past the cap share one overflow window", func(t *testing.T) {
		l, clock, logger, buf := newLimited(1, nil)
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		l.Log(ctx, logger, slog.LevelWarn, "b", "refused", "uid", "b")
		l.Log(ctx, logger, slog.LevelWarn, "c", "refused", "uid", "c")
		l.Log(ctx, logger, slog.LevelWarn, "b", "refused", "uid", "b")
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		l.Log(ctx, logger, slog.LevelWarn, "d", "refused", "uid", "d")
		wantLines(t, buf,
			`level=WARN msg=refused uid=a`,
			`level=WARN msg=refused uid=b`,
			`level=WARN msg=refused uid=a`,
			`level=WARN msg=refused uid=d suppressed=2 overflow=true`)
	})
	t.Run("an ended key's count shows on the line that takes its slot", func(t *testing.T) {
		l, clock, logger, buf := newLimited(1, nil)
		for range 3 {
			l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		}
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, "b", "refused", "uid", "b")
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		wantLines(t, buf,
			`level=WARN msg=refused uid=a`,
			`level=WARN msg=refused uid=b suppressed=2 overflow=true`,
			`level=WARN msg=refused uid=a`)
	})
	t.Run("a moved count waits for the open overflow window's next line", func(t *testing.T) {
		l, clock, logger, buf := newLimited(1, nil)
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		clock.step(window / 2)
		l.Log(ctx, logger, slog.LevelWarn, "b", "refused", "uid", "b")
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		clock.step(window / 2)
		l.Log(ctx, logger, slog.LevelWarn, "c", "refused", "uid", "c")
		clock.step(window / 2)
		l.Log(ctx, logger, slog.LevelWarn, "d", "refused", "uid", "d")
		wantLines(t, buf,
			`level=WARN msg=refused uid=a`,
			`level=WARN msg=refused uid=b`,
			`level=WARN msg=refused uid=c`,
			`level=WARN msg=refused uid=d suppressed=1 overflow=true`)
	})
	t.Run("a sweep frees the first window to end", func(t *testing.T) {
		l, clock, logger, buf := newLimited(2, nil)
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused", "uid", "a")
		clock.step(50 * time.Second)
		l.Log(ctx, logger, slog.LevelWarn, "x", "refused", "uid", "x")
		clock.step(5 * time.Second)
		l.Log(ctx, logger, slog.LevelWarn, "b", "refused", "uid", "b")
		clock.step(6 * time.Second)
		l.Log(ctx, logger, slog.LevelWarn, "c", "refused", "uid", "c")
		wantLines(t, buf,
			`level=WARN msg=refused uid=a`,
			`level=WARN msg=refused uid=x`,
			`level=WARN msg=refused uid=b`,
			`level=WARN msg=refused uid=c`)
	})
	t.Run("a clock that starts at the zero Time still counts", func(t *testing.T) {
		l, clock, logger, buf := newLimited(8, nil)
		clock.now = time.Time{}
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused")
		wantLines(t, buf, `level=WARN msg=refused`, `level=WARN msg=refused suppressed=1`)
	})
	t.Run("an ended key keeps its count below the cap", func(t *testing.T) {
		l, clock, logger, buf := newLimited(2, nil)
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused")
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused")
		clock.step(3 * window)
		l.Log(ctx, logger, slog.LevelWarn, "b", "other")
		l.Log(ctx, logger, slog.LevelWarn, "a", "refused")
		wantLines(t, buf,
			`level=WARN msg=refused`,
			`level=WARN msg=other`,
			`level=WARN msg=refused suppressed=1`)
	})
	t.Run("a level the logger does not enable is neither logged nor counted", func(t *testing.T) {
		var level slog.LevelVar
		l, _, logger, buf := newLimited(8, &level)
		l.Log(ctx, logger, slog.LevelDebug, "k", "probe")
		l.Log(ctx, logger, slog.LevelDebug, "k", "probe")
		level.Set(slog.LevelDebug)
		l.Log(ctx, logger, slog.LevelDebug, "k", "probe")
		wantLines(t, buf, `level=DEBUG msg=probe`)
	})
	t.Run("the caller's args are never written", func(t *testing.T) {
		l, clock, logger, _ := newLimited(8, nil)
		args := make([]any, 2, 4)
		args[0], args[1] = "uid", 1
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused", args...)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused", args...)
		clock.step(window)
		l.Log(ctx, logger, slog.LevelWarn, "k", "refused", args...)
		if spare := args[:4]; spare[2] != nil || spare[3] != nil {
			t.Errorf("Log wrote past the caller's args: %v", spare)
		}
	})
	t.Run("a handler can log through the same Limited", func(t *testing.T) {
		l, _, inner, buf := newLimited(8, nil)
		outer := slog.New(reentrant{Handler: inner.Handler(), l: l, inner: inner})
		l.Log(ctx, outer, slog.LevelWarn, "outer", "first")
		wantLines(t, buf, `level=WARN msg=nested`, `level=WARN msg=first`)
	})
}

// reentrant logs through l from inside Handle, which deadlocks if Log still
// holds its lock while it writes.
type reentrant struct {
	slog.Handler
	l     *slogx.Limited
	inner *slog.Logger
}

func (h reentrant) Handle(ctx context.Context, r slog.Record) error {
	h.l.Log(ctx, h.inner, slog.LevelWarn, "inner", "nested")
	return h.Handler.Handle(ctx, r)
}

func TestLimitedLog_concurrentCallersCountEveryOccurrence(t *testing.T) {
	l, clock, logger, buf := newLimited(8, nil)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 20 {
				l.Log(t.Context(), logger, slog.LevelWarn, "k", "refused")
			}
		})
	}
	wg.Wait()
	clock.step(window)
	l.Log(t.Context(), logger, slog.LevelWarn, "k", "refused")
	wantLines(t, buf, `level=WARN msg=refused`, `level=WARN msg=refused suppressed=999`)
}

func TestNewLimited_refusesANonPositiveArgument(t *testing.T) {
	cases := []struct {
		name    string
		every   time.Duration
		maxKeys int
	}{
		{"zero window", 0, 1},
		{"negative window", -time.Second, 1},
		{"zero key cap", time.Second, 0},
		{"negative key cap", time.Second, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				msg, _ := recover().(string)
				if !strings.HasPrefix(msg, "slogx: invalid Limited ") {
					t.Errorf("NewLimited(%v, %d) panicked with %q, want an invalid-Limited panic", tc.every, tc.maxKeys, msg)
				}
			}()
			slogx.NewLimited(tc.every, tc.maxKeys)
		})
	}
}
