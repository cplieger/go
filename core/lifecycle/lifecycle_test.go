package lifecycle_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/lifecycle"
	"github.com/cplieger/go/core/slogx/capture"
)

// diary is what happened, in order.
type diary struct {
	lines []string
	mu    sync.Mutex
}

func (d *diary) write(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lines = append(d.lines, s)
}

func (d *diary) read() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.lines...)
}

// until is a part that works until it is told to stop, and needs takes for that.
func (d *diary) until(name string, takes time.Duration) lifecycle.Part {
	return lifecycle.Part{Name: name, Run: func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(takes)
		d.write(name + " ended")
		return ctx.Err()
	}}
}

func last(p lifecycle.Part) lifecycle.Part { p.Last = true; return p }

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestBegin(t *testing.T) {
	for _, own := range []bool{true, false} {
		def := capture.Default(t)
		logger, rec := capture.New()
		if !own {
			logger, rec = nil, def
		}
		lifecycle.Begin(logger, "myapp", "v1.2.3")
		lifecycle.Begin(logger, "myapp", "")
		var got []string
		for _, r := range rec.Records() {
			line := r.Level.String() + " " + r.Message
			r.Attrs(func(a slog.Attr) bool { line += " " + a.String(); return true })
			got = append(got, line)
		}
		want := []string{"INFO lifecycle.app.started app=myapp version=v1.2.3", "INFO lifecycle.app.started app=myapp version=unknown"}
		if !slices.Equal(got, want) {
			t.Errorf("own logger %v: %q, want %q", own, got, want)
		}
	}
}

func TestRun_theOrderOfAStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d diary
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error)
		go func() {
			done <- lifecycle.Run(ctx, lifecycle.Config{
				Logger: quiet(), Drain: func() { d.write("drain") },
				Parts: []lifecycle.Part{last(d.until("history", 0)), d.until("ports", 2*time.Second), d.until("backups", time.Second)},
				Close: []func(context.Context) error{
					func(context.Context) error { d.write("key closed"); return nil }, nil,
					func(context.Context) error { d.write("store closed"); return nil },
				},
			})
		}()
		time.Sleep(time.Hour)
		if got := d.read(); len(got) != 0 {
			t.Fatalf("before the stop: %q", got)
		}
		stop()
		if err := <-done; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		want := []string{"drain", "backups ended", "ports ended", "history ended", "store closed", "key closed"}
		if got := d.read(); !reflect.DeepEqual(got, want) {
			t.Errorf("the stop went %q, want %q", got, want)
		}
	})
}

func TestRun_aPartThatEndsEndsTheApp(t *testing.T) {
	broken := errors.New("the disk is gone")
	for name, c := range map[string]struct {
		run  func(context.Context) error
		is   error
		text string
		log  []string
	}{
		"with an error": {func(context.Context) error { return broken }, broken, "lifecycle: writer ended while the app ran: the disk is gone", []string{"lifecycle.part.ended"}},
		"without one":   {func(context.Context) error { return nil }, nil, "lifecycle: writer ended while the app ran", []string{"lifecycle.part.ended"}},
		"by a panic":    {func(context.Context) error { panic("SECRET") }, nil, "lifecycle: writer ended while the app ran: lifecycle: a panic", []string{"lifecycle.part.panicked", "lifecycle.part.ended"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var d diary
				log, rec := capture.New()
				err := lifecycle.Run(t.Context(), lifecycle.Config{
					Logger: log, Parts: []lifecycle.Part{d.until("ports", 0), {Name: "writer", Run: c.run}},
					Drain: func() { // the end is in the log before the stop begins
						d.write("drain")
						if rec.CountLevel(slog.LevelError, "lifecycle.part.ended") != 1 || !rec.HasAttr("lifecycle.part.ended", "stage", "writer") || c.is != nil && !rec.AttrContains("lifecycle.part.ended", "error", c.is.Error()) {
							t.Errorf("as the stop begins the log says %q", rec.Messages())
						}
					},
				})
				ended, ok := errors.AsType[*lifecycle.EndedError](err)
				if !ok || ended.Part != "writer" || err.Error() != c.text || c.is != nil && !errors.Is(err, c.is) {
					t.Errorf("Run = %v, want %q", err, c.text)
				}
				if got, want := d.read(), []string{"drain", "ports ended"}; !reflect.DeepEqual(got, want) {
					t.Errorf("the stop went %q, want %q", got, want)
				}
				if got := lifecycle.Stage(err); got != "writer" {
					t.Errorf("Stage = %q, want writer", got)
				}
				if got := rec.Messages(); !slices.Equal(got, c.log) || rec.AttrContains("", "", "SECRET") {
					t.Errorf("the log says %q, want %q", got, c.log)
				}
			})
		})
	}
}

func TestRun_anOptionalPartEndsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d diary
		log, rec := capture.New()
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		err := lifecycle.Run(ctx, lifecycle.Config{Logger: log, Parts: []lifecycle.Part{
			d.until("ports", 0), {Name: "news", Optional: true, Run: func(context.Context) error { return errors.New("no route") }},
		}})
		if err != nil || !reflect.DeepEqual(d.read(), []string{"ports ended"}) {
			t.Errorf("Run = %v, %q", err, d.read())
		}
		if !rec.HasAttr("lifecycle.part.ended", "stage", "news") || rec.CountLevel(slog.LevelWarn, "lifecycle.part.ended") != 1 {
			t.Errorf("the log says %q", rec.Messages())
		}
	})
}

// Nothing is closed under a part that still runs, and the last ones keep a quarter of the
// time however late the others are.
func TestRun_aStopThatTakesTooLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d diary
		ctx, stop := context.WithCancel(t.Context())
		stop()
		began := time.Now()
		err := lifecycle.Run(ctx, lifecycle.Config{
			Logger: quiet(), Within: 8 * time.Second,
			Parts: []lifecycle.Part{d.until("a scan", time.Minute), d.until("ports", 7500*time.Millisecond), last(d.until("history", time.Second))},
			Close: []func(context.Context) error{func(context.Context) error { d.write("store closed"); return nil }},
		})
		late, ok := errors.AsType[*lifecycle.LateError](err)
		if !ok || !reflect.DeepEqual(late.Parts, []string{"a scan"}) || !strings.HasSuffix(err.Error(), "still running at the end of the stop: a scan") {
			t.Errorf("Run = %v, want only the scan to be late", err)
		}
		if got := lifecycle.Stage(err); got != "stop" {
			t.Errorf("Stage = %q, want stop", got)
		}
		if took := time.Since(began); took > 8*time.Second {
			t.Errorf("the stop took %v, want 8 s at most", took)
		}
		if got, want := d.read(), []string{"history ended", "ports ended"}; !reflect.DeepEqual(got, want) {
			t.Errorf("the stop went %q, want %q", got, want)
		}
		time.Sleep(time.Hour) // the scan ends, for the bubble
	})
}

// A Drain that hangs is named, and the parts are told all the same.
func TestRun_aDrainThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d diary
		ctx, stop := context.WithCancel(t.Context())
		stop()
		began, over := time.Now(), make(chan struct{})
		err := lifecycle.Run(ctx, lifecycle.Config{
			Logger: quiet(), Drain: func() { <-over }, Parts: []lifecycle.Part{d.until("ports", time.Second), last(d.until("history", time.Second))},
			Close: []func(context.Context) error{func(context.Context) error { d.write("store closed"); return nil }},
		})
		if late, ok := errors.AsType[*lifecycle.LateError](err); !ok || !reflect.DeepEqual(late.Parts, []string{"drain"}) || time.Since(began) != lifecycle.DefaultWithin {
			t.Errorf("Run = %v after %v, want drain to be late after %v", err, time.Since(began), lifecycle.DefaultWithin)
		}
		got := d.read()
		slices.Sort(got)
		if want := []string{"history ended", "ports ended"}; !reflect.DeepEqual(got, want) {
			t.Errorf("the stop went %q, want %q", got, want)
		}
		close(over)
	})
}

func TestRun_aDrainThatPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d diary
		ctx, stop := context.WithCancel(t.Context())
		stop()
		log, rec := capture.New()
		err := lifecycle.Run(ctx, lifecycle.Config{Logger: log, Drain: func() { panic("SECRET") }, Parts: []lifecycle.Part{d.until("ports", 0)}})
		if err == nil || strings.Contains(err.Error(), "SECRET") || !rec.HasAttr("lifecycle.part.panicked", "stage", "drain") || !reflect.DeepEqual(d.read(), []string{"ports ended"}) {
			t.Errorf("Run = %v, the log %q, the stop %q", err, rec.Messages(), d.read())
		}
	})
}

func TestRun_aCloseThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		stop()
		began, over := time.Now(), make(chan struct{})
		full := errors.New("the disk is full")
		err := lifecycle.Run(ctx, lifecycle.Config{Logger: quiet(), Close: []func(context.Context) error{
			func(context.Context) error { <-over; return nil }, func(context.Context) error { return full },
		}})
		if !errors.Is(err, full) {
			t.Errorf("Run = %v without what the first function of Close returned", err)
		}
		if late, ok := errors.AsType[*lifecycle.LateError](err); !ok || !reflect.DeepEqual(late.Parts, []string{"close"}) || time.Since(began) != lifecycle.DefaultWithin {
			t.Errorf("Run = %v after %v, want close to be late after %v", err, time.Since(began), lifecycle.DefaultWithin)
		}
		close(over)
	})
}

// What a part had to stop in the middle of is told, and is no failed stop.
func TestRun_aCallThatTheStopCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, rec := capture.New()
		ctx, stop := context.WithCancel(t.Context())
		stop()
		err := lifecycle.Run(ctx, lifecycle.Config{Logger: log, Parts: []lifecycle.Part{
			{Name: "ports", Run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
			{Name: "history", Run: func(ctx context.Context) error { <-ctx.Done(); return fmt.Errorf("write the last line: %w", ctx.Err()) }},
		}})
		if err != nil {
			t.Errorf("Run = %v", err)
		}
		if got := rec.Messages(); !slices.Equal(got, []string{"lifecycle.part.cut"}) || !rec.HasAttr("lifecycle.part.cut", "stage", "history") {
			t.Errorf("the log says %q, want one line for history", got)
		}
	})
}

func TestRun_whatGoesWrongWhileItStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		stop()
		lost, open := errors.New("the last line is lost"), errors.New("the store stays open")
		err := lifecycle.Run(ctx, lifecycle.Config{
			Logger: quiet(),
			Parts:  []lifecycle.Part{{Name: "history", Run: func(ctx context.Context) error { <-ctx.Done(); return lost }}},
			Close:  []func(context.Context) error{func(context.Context) error { return open }},
		})
		if !errors.Is(err, lost) || !errors.Is(err, open) || !strings.Contains(err.Error(), "lifecycle: history, while it stopped: the last line is lost") {
			t.Errorf("Run = %v, want both errors", err)
		}
		if _, ended := errors.AsType[*lifecycle.EndedError](err); ended {
			t.Error("a part that was told to stop counts as one that ended the app")
		}
	})
}

func TestRun_partsThatEndAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fails := func(name string) lifecycle.Part {
			return lifecycle.Part{Name: name, Run: func(context.Context) error { return errors.New(name) }}
		}
		log, rec := capture.New()
		err := lifecycle.Run(t.Context(), lifecycle.Config{
			Logger: log,
			Drain:  func() { time.Sleep(time.Second) }, // all three have ended before one is told to
			Parts:  []lifecycle.Part{fails("a"), fails("b"), last(fails("c"))},
		})
		if _, late := errors.AsType[*lifecycle.LateError](err); late || err == nil {
			t.Fatalf("Run = %v, want the three ends", err)
		}
		for _, name := range []string{"a", "b", "c"} {
			if !strings.Contains(err.Error(), "lifecycle: "+name+" ended while the app ran: "+name) {
				t.Errorf("Run = %v, want the end of %s in it", err, name)
			}
		}
		if rec.Count("lifecycle.part.ended") != 1 {
			t.Errorf("the log says %q, want the end that ended the app alone", rec.Messages())
		}
	})
}

// A part that listens to the app's own context ends with it, and that is no fault. A last
// one that does so stops before its work is over, and that is.
func TestRun_aPartOnTheAppsOwnContext(t *testing.T) {
	for _, isLast := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), time.Second)
			defer stop()
			err := lifecycle.Run(ctx, lifecycle.Config{
				Logger: quiet(),
				Drain:  func() { time.Sleep(time.Second) },
				Parts:  []lifecycle.Part{{Name: "writer", Last: isLast, Run: func(context.Context) error { <-ctx.Done(); return ctx.Err() }}},
			})
			if _, blamed := errors.AsType[*lifecycle.EndedError](err); blamed != isLast {
				t.Errorf("last %v: Run = %v", isLast, err)
			}
		})
	}
}

func TestStage_ofNothing(t *testing.T) {
	if got := lifecycle.Stage(nil); got != "" {
		t.Errorf("Stage(nil) = %q", got)
	}
}

func TestRun_aPartWithoutANameOrARun(t *testing.T) {
	for _, p := range []lifecycle.Part{{Name: "x"}, {Run: func(context.Context) error { return nil }}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Run took %+v", p.Name)
				}
			}()
			_ = lifecycle.Run(t.Context(), lifecycle.Config{Parts: []lifecycle.Part{p}})
		}()
	}
}

func ExampleRun() {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond) // signal.NotifyContext in an app
	defer stop()
	until := func(name, says string) lifecycle.Part {
		return lifecycle.Part{Name: name, Run: func(ctx context.Context) error {
			<-ctx.Done()
			fmt.Println(says)
			return nil
		}}
	}
	history := until("history", "the last line is written")
	history.Last = true
	err := lifecycle.Run(ctx, lifecycle.Config{
		Drain: func() { fmt.Println("/readyz says no") },
		Parts: []lifecycle.Part{until("ports", "the ports are closed"), history},
		Close: []func(context.Context) error{func(context.Context) error {
			fmt.Println("the store is closed")
			return nil
		}},
	})
	fmt.Println(err)
	// Output:
	// /readyz says no
	// the ports are closed
	// the last line is written
	// the store is closed
	// <nil>
}
