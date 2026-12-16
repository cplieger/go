package health

import (
	"context"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Signal is one health condition a Check reports. *Status and SignalFunc
// implement it; any type the service keeps can too.
type Signal interface {
	Healthy() bool
}

// SignalFunc adapts a function to a Signal, as http.HandlerFunc adapts one to
// an http.Handler. A nil SignalFunc is unhealthy.
type SignalFunc func() bool

// Healthy reports f(), or false for a nil f.
func (f SignalFunc) Healthy() bool { return f != nil && f() }

// now is the clock a Status, its marker and the probe read; tests replace it.
var now = time.Now

// since is how long ago t was, as the end of a standing state logs it.
func since(t time.Time) time.Duration { return now().Sub(t).Round(time.Millisecond) }

// Status is a service's health verdict, kept in memory. It starts unhealthy.
// Set records a verdict, BeginDrain makes it unhealthy for good, and Healthy
// and Fresh read it without blocking on a write. With WithMarker, every write
// is mirrored to a marker file for RunProbe. Each call logs its changes of
// verdict after it releases the lock (docs/status.md, "Logging").
//
// The zero Status is ready to use, with no marker and slog.Default. A Status
// is safe for concurrent use and must not be copied after first use.
type Status struct {
	unhealthySince time.Time
	logger         *slog.Logger
	// mirror is written under mu, so the file follows the order of the calls.
	mirror *marker
	// verdict is read without mu, so a reader never waits on a writer.
	verdict atomic.Pointer[verdict]
	// lines holds the lines the call under mu notes; locked hands them to
	// that call, which writes them once mu is released. A pointer keeps
	// Status comparable, as it was in v2.0.1.
	lines    *[]slog.Record
	mu       sync.Mutex
	draining bool
}

var _ Signal = (*Status)(nil)

// verdict is one immutable reading; a healthy one records in at when its Set ran.
type verdict struct {
	at      time.Time
	healthy bool
}

// NewStatus returns an unhealthy Status configured by opts; a nil option is
// skipped. With WithMarker it checks that the marker can be written and
// removes any marker an earlier run left (and warns if it cannot). A marker
// it cannot write puts the Status in degraded mode and logs one warning
// saying so. Create a Status with a marker only in the long-running process,
// after the health subcommand is dispatched: a second process that creates
// one removes the marker and turns the running service unhealthy.
func NewStatus(opts ...StatusOption) *Status {
	s := &Status{}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	s.unhealthySince = now()
	if s.mirror != nil {
		s.emit(s.locked(s.mirror.open))
	}
	return s
}

// StatusOption configures NewStatus. The last of two options of one kind wins.
type StatusOption func(*Status)

// WithLogger sets the logger a Status reports to. A nil logger, like none,
// means slog.Default at the time of each line.
func WithLogger(l *slog.Logger) StatusOption {
	return func(s *Status) { s.logger = l }
}

// WithMarker mirrors the verdict to a marker file at path, for a service whose
// healthcheck runs RunProbe on the same path. Set(true) creates the marker or
// refreshes its modification time, so RunProbe with WithMaxAge measures the
// age Fresh does unless the wall clock steps; Set(false) and BeginDrain remove
// it unless the marker stays in degraded mode. A failed write leaves the
// verdict unchanged and warns once per distinct error in a run of failures;
// docs/file-marker.md covers symlinks. NewStatus panics on an empty path.
// Give each Status its own path.
func WithMarker(path string) StatusOption {
	return func(s *Status) {
		if path == "" {
			panic("health: WithMarker with an empty path")
		}
		s.mirror = &marker{path: path, note: s.note}
	}
}

func (s *Status) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// Set records the verdict: healthy when ok, unhealthy otherwise. A healthy Set
// also restarts the age Fresh measures, even when the verdict was already
// healthy. After BeginDrain a healthy Set is dropped and an unhealthy one
// still lands. Set may be called from any goroutine. A Status with a marker
// writes it under the same lock, so the file follows the order of the calls.
// A Set that logs returns once its own log calls finish.
func (s *Status) Set(ok bool) {
	s.emit(s.record(ok))
}

// record is Set without its log calls: it records ok and returns the lines
// for the caller to write.
func (s *Status) record(ok bool) []slog.Record {
	return s.locked(func() { s.set(ok) })
}

func (s *Status) set(ok bool) {
	if s.draining && ok {
		return
	}
	prev := s.verdict.Load()
	next := &verdict{healthy: ok}
	if ok {
		next.at = now()
	}
	s.verdict.Store(next)
	if wasHealthy := prev.isHealthy(); wasHealthy != ok {
		s.logChange(ok)
	}
	if s.mirror != nil {
		s.mirror.write(ok)
	}
}

// BeginDrain makes the verdict unhealthy at once and for good: every later
// healthy Set is dropped. Call it when shutdown begins, before waiting for
// work in flight, so work that finishes during the drain cannot report the
// service healthy. It is safe to call more than once. The verdict changes,
// and the marker removal is tried unless the marker stays in degraded mode,
// before BeginDrain writes its line, so a log write that blocks delays the
// call's return but not what readers see.
func (s *Status) BeginDrain() {
	s.emit(s.locked(s.drain))
}

func (s *Status) drain() {
	s.draining = true
	wasHealthy := s.verdict.Load().isHealthy()
	if wasHealthy {
		s.verdict.Store(&verdict{})
		s.logChange(false, "draining", true)
	}
	if s.mirror != nil {
		s.mirror.write(false)
	}
}

// locked runs f under mu and returns the lines f noted, for the caller to
// write once mu is released. A panic in f drops them with the lock.
func (s *Status) locked(f func()) []slog.Record {
	s.mu.Lock()
	defer func() {
		s.lines = nil
		s.mu.Unlock()
	}()
	f()
	if s.lines == nil {
		return nil
	}
	return *s.lines
}

// logChange notes the line for a change of verdict. The healthy line
// carries how long the service was unhealthy, which a zero Status that never
// ran NewStatus cannot know before its first write. Caller holds mu.
func (s *Status) logChange(healthy bool, attrs ...any) {
	if !healthy {
		s.unhealthySince = now()
		s.note(slog.LevelWarn, "health state changed", append([]any{"healthy", false}, attrs...)...)
		return
	}
	attrs = append([]any{"healthy", true}, attrs...)
	if !s.unhealthySince.IsZero() {
		attrs = append(attrs, "duration", since(s.unhealthySince))
	}
	s.note(slog.LevelInfo, "health state changed", attrs...)
}

// note keeps a line for the call in progress, stamped now and with its
// attributes read now. Its source is note's caller, as Logger.Log would
// record it there. Caller holds mu.
func (s *Status) note(level slog.Level, msg string, attrs ...any) {
	var pcs [1]uintptr
	runtime.Callers(2, pcs[:])
	r := slog.NewRecord(now(), level, msg, pcs[0])
	r.Add(attrs...)
	if s.lines == nil {
		s.lines = new([]slog.Record)
	}
	*s.lines = append(*s.lines, r)
}

// emit hands lines in order to the handler of the logger in effect at each
// line, as Logger.Log would: a level the handler does not enable is skipped.
// It returns once the handler calls return; what the handler does with a
// record after that is its own.
func (s *Status) emit(lines []slog.Record) {
	ctx := context.Background()
	for i := range lines {
		if h := s.log().Handler(); h.Enabled(ctx, lines[i].Level) {
			_ = h.Handle(ctx, lines[i])
		}
	}
}

// Healthy reports the verdict. It reads memory only, never the marker. A nil
// *Status is unhealthy.
func (s *Status) Healthy() bool { return s != nil && s.verdict.Load().isHealthy() }

func (v *verdict) isHealthy() bool { return v != nil && v.healthy }

// Fresh returns a Signal that fails only while the verdict is healthy and its
// last healthy Set is older than d; a non-positive d never fails. An unhealthy
// verdict passes it, so list Fresh beside the Status itself and each failure
// gives its own reason: the Status's when the service reports a fault, Fresh's
// when a work loop stopped refreshing a healthy verdict. CheckHandler reads
// both from one verdict per request. Pass the d the healthcheck gives
// WithMaxAge.
func (s *Status) Fresh(d time.Duration) Signal { return fresh{s: s, d: d} }

// fresh is the Signal Fresh returns.
type fresh struct {
	s *Status
	d time.Duration
}

func (f fresh) Healthy() bool {
	if f.s == nil {
		return true
	}
	v := f.s.verdict.Load()
	return !v.isHealthy() || !stale(now().Sub(v.at), f.d)
}

// freshAt reports whether v passes a Fresh of d at the time at: an
// unhealthy or missing verdict does.
func (v *verdict) freshAt(at time.Time, d time.Duration) bool {
	return !v.isHealthy() || !stale(at.Sub(v.at), d)
}
