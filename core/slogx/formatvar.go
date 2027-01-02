package slogx

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
)

// FormatVar is the form of a log that can change while the program runs, as slog.LevelVar is
// for the level. NewHandler and Setup return the one behind their handler. It is safe for
// concurrent use.
type FormatVar struct{ text atomic.Bool }

// Format returns the form in which the next line is written.
func (v *FormatVar) Format() Format {
	if v.text.Load() {
		return Text
	}
	return JSON
}

// Set changes the form from the next line on, also for a logger that With or WithGroup has
// made before. A line that is being written keeps the one it began with. It panics if f is neither JSON nor Text, as NewHandler does.
func (v *FormatVar) Set(f Format) {
	if f != JSON && f != Text {
		panic("slogx: invalid Format value " + strconv.Itoa(int(f)))
	}
	v.text.Store(f == Text)
}

// eitherForm writes each record by one of two handlers, which hold the same groups and
// attributes and write to the same place.
type eitherForm struct {
	form       *FormatVar
	json, text slog.Handler
}

func (h eitherForm) Enabled(ctx context.Context, l slog.Level) bool { return h.json.Enabled(ctx, l) }

func (h eitherForm) Handle(ctx context.Context, r slog.Record) error { //nolint:gocritic // slog.Handler's signature
	if h.form.Format() == Text {
		return h.text.Handle(ctx, r)
	}
	return h.json.Handle(ctx, r)
}

// WithAttrs asks each LogValuer once, as one handler alone would.
func (h eitherForm) WithAttrs(attrs []slog.Attr) slog.Handler {
	attrs = resolved(attrs)
	return eitherForm{form: h.form, json: h.json.WithAttrs(attrs), text: h.text.WithAttrs(attrs)}
}

func resolved(attrs []slog.Attr) []slog.Attr {
	out := slices.Clone(attrs)
	for i := range out {
		out[i].Value = out[i].Value.Resolve()
		if out[i].Value.Kind() == slog.KindGroup {
			out[i].Value = slog.GroupValue(resolved(out[i].Value.Group())...)
		}
	}
	return out
}

func (h eitherForm) WithGroup(name string) slog.Handler {
	return eitherForm{form: h.form, json: h.json.WithGroup(name), text: h.text.WithGroup(name)}
}

// oneAtATime keeps the lines of both handlers whole, since each has a lock of its own.
type oneAtATime struct {
	w  io.Writer
	mu sync.Mutex
}

func (o *oneAtATime) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.w.Write(b)
}
