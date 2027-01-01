package slogx

import (
	"context"
	"log/slog"
	"regexp"
)

// otherEvent stands for a line that has no name.
const otherEvent = "other"

// eventName is what the name of a line looks like, such as "store.export.failed".
var eventName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// errorHandler tells the name of each line at ERROR, for [Options].Errors.
type errorHandler struct {
	slog.Handler
	tell func(event string)
}

func (h errorHandler) Handle(ctx context.Context, r slog.Record) error { //nolint:gocritic // the interface passes the record by value
	if r.Level >= slog.LevelError {
		event := r.Message
		if !eventName.MatchString(event) {
			event = otherEvent
		}
		h.tell(event)
	}
	return h.Handler.Handle(ctx, r)
}

func (h errorHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return errorHandler{Handler: h.Handler.WithAttrs(attrs), tell: h.tell}
}

func (h errorHandler) WithGroup(name string) slog.Handler {
	return errorHandler{Handler: h.Handler.WithGroup(name), tell: h.tell}
}
