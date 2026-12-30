package slogx

import (
	"context"
	"log/slog"
	"slices"
)

// causeHandler adds the attribute "cause" to a line with an error, for [Options].Cause.
type causeHandler struct {
	slog.Handler
	word func(error) string
	own  bool // the logger has a cause of its own, in the group that is open
}

func (h causeHandler) Handle(ctx context.Context, r slog.Record) error { //nolint:gocritic // the interface passes the record by value
	var failed error
	own := h.own
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "error":
			failed, _ = a.Value.Any().(error)
		case "cause":
			own = true
		}
		return true
	})
	if failed != nil && !own {
		if word := h.word(failed); word != "" {
			r = r.Clone()
			r.AddAttrs(slog.String("cause", word))
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h causeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	own := h.own || slices.ContainsFunc(attrs, func(a slog.Attr) bool { return a.Key == "cause" })
	return causeHandler{Handler: h.Handler.WithAttrs(attrs), word: h.word, own: own}
}

func (h causeHandler) WithGroup(name string) slog.Handler {
	return causeHandler{Handler: h.Handler.WithGroup(name), word: h.word, own: h.own && name == ""}
}
