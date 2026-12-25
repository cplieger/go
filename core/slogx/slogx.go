// Package slogx sets up an app's log the way all our apps do: to standard
// error, as text or JSON, in UTC, at a level that can change while it runs.
package slogx

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/core/textsafe"
)

// Setup makes the app's log the default one. level and format are the
// settings of the app, see New.
func Setup(level, format string) (*slog.LevelVar, error) {
	log, at, err := New(os.Stderr, level, format)
	if err == nil {
		slog.SetDefault(log)
	}
	return at, err
}

// New returns a log that writes to w. level is debug, info, warn or error,
// empty for info; format is text or json, empty for text. What New returns
// beside the log changes the level later.
func New(w io.Writer, level, format string) (*slog.Logger, *slog.LevelVar, error) {
	at := new(slog.LevelVar)
	l, err := ParseLevel(level)
	if err != nil {
		return nil, nil, err
	}
	at.Set(l)
	opts := &slog.HandlerOptions{Level: at, ReplaceAttr: replace}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		return slog.New(slog.NewTextHandler(w, opts)), at, nil
	case "json":
		return slog.New(slog.NewJSONHandler(escaping{w}, opts)), at, nil
	}
	return nil, nil, errors.New("the format of the log is text or json, and the setting is neither") // not what it is: it may be a password in the wrong line
}

// escaping writes JSON with an escape for every character that would move the
// cursor or turn the direction of writing where the log is read. The text form
// has them by itself.
type escaping struct{ w io.Writer }

func (e escaping) Write(line []byte) (int, error) {
	safe := make([]byte, 0, len(line))
	for _, r := range string(line) {
		if textsafe.Unsafe(r) && r != '\n' {
			safe = fmt.Appendf(safe, `\u%04x`, r)
		} else {
			safe = utf8.AppendRune(safe, r)
		}
	}
	if _, err := e.w.Write(safe); err != nil {
		return 0, err
	}
	return len(line), nil
}

// ParseLevel reads debug, info, warn, warning or error, empty for info.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, errors.New("the level of the log is debug, info, warn or error, and the setting is none of them")
}

// unasked begins a line net/http writes by itself when a server sends
// something nobody asked for. What follows is the server's text, which can
// repeat a password it was sent.
const unasked = "Unsolicited response received on idle HTTP channel"

func replace(groups []string, a slog.Attr) slog.Attr {
	switch {
	case a.Value.Kind() == slog.KindTime: // not only the line's own
		a.Value = slog.TimeValue(a.Value.Time().UTC())
	case len(groups) == 0 && a.Key == slog.MessageKey:
		if before, _, found := strings.Cut(a.Value.String(), unasked); found {
			a.Value = slog.StringValue(before + unasked)
		}
	}
	return a
}

// Crash says what a recovered panic was, for a log or an error: Go's own words,
// such as "index out of range", or only the type of anything else, since that
// can hold an address with a key in it.
func Crash(v any) string {
	t := reflect.TypeOf(v)
	if t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if err, ok := v.(runtime.Error); ok && t.PkgPath() == "runtime" { // others can have that method too
		return textsafe.Line(err.Error(), 300)
	}
	return fmt.Sprintf("a panic with a %T", v)
}

// Panic is what a recovered panic is logged with, as the value of "panic": what
// it was, see [Crash], and where it happened. Call it in the deferred function
// itself.
func Panic(v any) slog.Value {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var where []string
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, "runtime.") {
			where = append(where, fmt.Sprintf("%s %s:%d", f.Function, path.Base(f.File), f.Line))
		}
		if !more {
			break
		}
	}
	return slog.GroupValue(slog.String("value", Crash(v)), slog.String("at", strings.Join(where, "\n")))
}

// Rarely lets something be said at most once in Every, for a line that
// somebody outside could cause again and again.
type Rarely struct {
	Every   time.Duration
	mu      sync.Mutex
	last    time.Time
	skipped int
}

// Do calls say with the number of calls it left out since the last time, or
// leaves this one out.
func (r *Rarely) Do(say func(skipped int)) {
	r.mu.Lock()
	now := time.Now()
	if !r.last.IsZero() && now.Sub(r.last) < r.Every {
		r.skipped++
		r.mu.Unlock()
		return
	}
	skipped := r.skipped
	r.last, r.skipped = now, 0
	r.mu.Unlock()
	say(skipped)
}
