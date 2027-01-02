// Package lifecycle runs the parts of an app side by side and stops them in one order.
//
// An app hands [Run] everything that runs as long as it does: its ports, a nightly backup,
// a writer of its history. Run ends when the app is told to stop, or when one of the parts
// ends by itself, so that no app goes on with half of itself gone.
package lifecycle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/slogx"
)

// DefaultWithin is how long a stop may take. Docker kills a container ten seconds after it
// asked for the stop.
const DefaultWithin = 8 * time.Second

// Part is something that runs as long as the app does.
type Part struct {
	// Run works until ctx ends, and returns then. An error it returns before that, a return
	// without one and a panic all count as the part's end.
	Run func(ctx context.Context) error
	// Name is what a log line and an error call the part, such as "backups". It is the same
	// at every start, since it stands in the field stage of the app's last line.
	Name string
	// Last marks a part that the others hand their work to, such as a writer of the
	// history. It is told to stop once every other part has ended.
	Last bool
	// Optional marks a part whose end does not end the app: one line in the log tells it.
	Optional bool
}

// Config is what [Run] runs and how it stops.
type Config struct {
	// Logger gets the lines of the README's table; nil means slog.Default at the time of
	// each.
	Logger *slog.Logger
	// Drain is called once as the stop begins, before a part hears of it: the place to
	// have /healthz and /readyz say so. It returns at once: the parts wait for it, three
	// quarters of the time at most. nil for nothing.
	Drain func()
	// Parts run side by side.
	Parts []Part
	// Close is called after every part has ended, the last one first, such as the end of
	// the store and then of its key. A function that is nil is passed over.
	Close []func(ctx context.Context) error
	// Within is how long the stop may take in all, 0 for DefaultWithin.
	Within time.Duration
}

// EndedError tells which part ended while the app ran, and why.
type EndedError struct {
	// Err is what the part returned, nil when it returned without an error.
	Err  error
	Part string
}

// Error names the part, and the reason when there is one.
func (e *EndedError) Error() string {
	if e.Err == nil {
		return "lifecycle: " + e.Part + " ended while the app ran"
	}
	return "lifecycle: " + e.Part + " ended while the app ran: " + e.Err.Error()
}

// Unwrap returns Err.
func (e *EndedError) Unwrap() error { return e.Err }

// LateError tells which parts still ran when the time for the stop was over, "drain" for Drain
// and "close" for a function of Close. Nothing was closed under them, so the app has to end now.
type LateError struct {
	Parts []string
}

// Error names the parts.
func (e *LateError) Error() string {
	return "lifecycle: still running at the end of the stop: " + strings.Join(e.Parts, ", ")
}

// Stage names where the error of [Run] came from, for the field stage of the one line an app
// logs before it ends: the part that ended the app, or "stop" for what went wrong during a
// stop. It is "" for nil.
func Stage(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := errors.AsType[*EndedError](err); ok {
		return e.Part
	}
	return "stop"
}

// errPanic is the end of a part that panicked. The log has where; the value stays out of
// it, since it can hold anything.
var errPanic = errors.New("lifecycle: a panic")

// Begin logs the first line of a start, lifecycle.app.started, with the app's name and its
// version. Call it as soon as the logger stands and before anything can fail, so that the
// log of a start that fails says which version it was. A nil logger means slog.Default.
func Begin(logger *slog.Logger, app, version string) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("lifecycle.app.started", "app", app, "version", cmp.Or(version, "unknown"))
}

// Run runs the parts of c until ctx ends or one of them does, and stops them. It returns
// nil for a stop that ctx asked for and that went well. Otherwise the error holds an
// [*EndedError] for the part that ended the app, what a part returned while it stopped, what
// Close returned, and a [*LateError] when the time was over first. It panics on a part
// without a name or a Run.
//
// The app logs that error as its last line. The end of a part that ends the app is in the log
// before that, from the moment it happens, since a stop can be cut short.
//
// The stop has one order: Drain; every part but the last ones; the last ones; Close.
func Run(ctx context.Context, c Config) error {
	for _, p := range c.Parts {
		if p.Name == "" || p.Run == nil {
			panic("lifecycle: a Part needs a Name and a Run")
		}
	}
	r := &runner{Config: c, ended: make(chan *EndedError, len(c.Parts))}
	stopFirst, first := r.start(ctx, false)
	defer stopFirst()
	stopLast, last := r.start(ctx, true)
	defer stopLast()

	var errs []error
	select {
	case <-ctx.Done():
	case e := <-r.ended:
		// Logged now, since nobody may live to log it after the stop.
		r.logger().Error("lifecycle.part.ended", "stage", e.Part, "error", e.Err)
		errs = append(errs, e)
	}
	within := cmp.Or(c.Within, DefaultWithin)
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), within)
	defer cancel()
	// The last ones keep a quarter of the time, for the work that was handed to them.
	early, cancelEarly := context.WithTimeout(stop, within-within/4)
	defer cancelEarly()
	drain := r.drain(early)
	_ = drain.wait(early)
	stopFirst()
	first = append(drain, first...)
	late := first.wait(early)
	stopLast()
	late = append(late, last...).wait(stop)
	for len(r.ended) > 0 { // others that ended by themselves at the same moment
		errs = append(errs, <-r.ended)
	}
	errs = append(errs, first.failed(), last.failed())
	if len(late) > 0 {
		return errors.Join(append(errs, &LateError{Parts: late.names()})...)
	}
	return errors.Join(append(errs, c.closeAll(stop)...)...)
}

// closeAll calls the functions of Close, the last one first, and gives up when ctx ends.
func (c *Config) closeAll(ctx context.Context) (errs []error) {
	closed := make(chan error, len(c.Close))
	go func() {
		defer close(closed)
		for _, f := range slices.Backward(c.Close) {
			if f != nil {
				closed <- f(ctx)
			}
		}
	}()
	for {
		select {
		case err, more := <-closed:
			if !more {
				return errs
			}
			errs = append(errs, err)
		case <-ctx.Done():
			for len(closed) > 0 {
				errs = append(errs, <-closed)
			}
			return append(errs, &LateError{Parts: []string{"close"}})
		}
	}
}

type runner struct {
	ended chan *EndedError
	Config
}

func (r *runner) logger() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// running is a part that has been started. err is what it returned while it stopped, and
// is read once done is closed.
type running struct {
	done chan struct{}
	err  error
	name string
}

func (p *running) over() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

type group []*running

// wait returns those that have not ended when ctx does.
func (g group) wait(ctx context.Context) group {
	var late group
	for _, p := range g {
		select {
		case <-p.done:
		case <-ctx.Done():
			if !p.over() {
				late = append(late, p)
			}
		}
	}
	return late
}

func (g group) names() []string {
	names := make([]string, len(g))
	for i, p := range g {
		names[i] = p.name
	}
	return names
}

// failed is what those that have ended returned while they stopped.
func (g group) failed() error {
	var errs []error
	for _, p := range g {
		if p.over() && p.err != nil {
			errs = append(errs, fmt.Errorf("lifecycle: %s, while it stopped: %w", p.name, p.err))
		}
	}
	return errors.Join(errs...)
}

// drain starts Drain as a part of its own, so that one that hangs holds nothing up and is
// named.
func (r *runner) drain(ctx context.Context) group {
	if r.Drain == nil {
		return nil
	}
	run := &running{name: "drain", done: make(chan struct{})}
	go func() {
		defer close(run.done)
		run.err = r.guarded(ctx, Part{Name: run.name, Run: func(context.Context) error { r.Drain(); return nil }})
	}()
	return group{run}
}

// start starts the parts whose Last is last, on a context that only the stop ends. A part
// that listens to app itself is not blamed for ending with it, unless it is one of the
// last ones, whose work is not over then.
func (r *runner) start(app context.Context, last bool) (stop context.CancelFunc, g group) {
	ctx, stop := context.WithCancel(context.WithoutCancel(app))
	for _, p := range r.Parts {
		if p.Last != last {
			continue
		}
		run := &running{name: p.Name, done: make(chan struct{})}
		g = append(g, run)
		go func() {
			defer close(run.done)
			err := r.guarded(ctx, p)
			told := ctx.Err() != nil || !last && app.Err() != nil
			switch {
			case !told && p.Optional:
				r.logger().Warn("lifecycle.part.ended", "stage", p.Name, "error", err)
			case !told:
				r.ended <- &EndedError{Part: p.Name, Err: err}
			case !errors.Is(err, context.Canceled):
				run.err = err
			case err != context.Canceled: //nolint:errorlint // that alone is what a context's end answers
				// Most often a call that the stop cut, and sometimes a last line that was not written.
				r.logger().Warn("lifecycle.part.cut", "stage", p.Name, "error", err)
			}
		}()
	}
	return stop, g
}

// guarded is p's Run, with a panic as an error.
func (r *runner) guarded(ctx context.Context, p Part) (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.logger().LogAttrs(ctx, slog.LevelError, "lifecycle.part.panicked", append(slogx.PanicAttrs(v), slog.String("stage", p.Name))...)
			err = errPanic
		}
	}()
	return p.Run(ctx)
}
