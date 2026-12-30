package slogx

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestOptionsCause(t *testing.T) {
	t.Parallel()
	refused, other := errors.New("no answer"), errors.New("no key")
	word := func(err error) string {
		if errors.Is(err, refused) {
			return "refused"
		}
		return ""
	}
	for name, c := range map[string]struct {
		log  func(*slog.Logger)
		want string
	}{
		"an error with a cause":    {func(l *slog.Logger) { l.Warn("m", "id", 1, "error", refused, "n", 2) }, `id=1 error="no answer" n=2 cause=refused`},
		"an error without one":     {func(l *slog.Logger) { l.Warn("m", "error", other) }, `error="no key"`},
		"a cause of its own":       {func(l *slog.Logger) { l.Warn("m", "error", refused, "cause", "shutdown") }, `error="no answer" cause=shutdown`},
		"an error that is text":    {func(l *slog.Logger) { l.Warn("m", "error", "no answer") }, `error="no answer"`},
		"an error that is nil":     {func(l *slog.Logger) { l.Warn("m", "error", error(nil)) }, `error=<nil>`},
		"no error":                 {func(l *slog.Logger) { l.Info("m", "n", 1) }, `n=1`},
		"a logger with attributes": {func(l *slog.Logger) { l.With("app", "x").Warn("m", "error", refused) }, `app=x error="no answer" cause=refused`},
		"a logger with a cause":    {func(l *slog.Logger) { l.With("cause", "shutdown").Warn("m", "error", refused) }, `cause=shutdown error="no answer"`},
		"a cause, then a group":    {func(l *slog.Logger) { l.With("cause", "x").WithGroup("g").Warn("m", "error", refused) }, `cause=x g.error="no answer" g.cause=refused`},
		"a logger with a group":    {func(l *slog.Logger) { l.WithGroup("g").Warn("m", "error", refused) }, `g.error="no answer" g.cause=refused`},
		"a record that is used twice": {func(l *slog.Logger) {
			r := slog.Record{Level: slog.LevelWarn, Message: "m"}
			r.AddAttrs(slog.Int("a", 1), slog.Int("b", 2), slog.Int("c", 3), slog.Int("d", 4), slog.Int("e", 5), slog.Any("error", refused))
			_ = l.Handler().Handle(context.Background(), r)
			r.AddAttrs(slog.Int("f", 6)) // slog tells of a record that somebody changed behind a copy
			_ = l.Handler().Handle(context.Background(), r)
		}, `a=1 b=2 c=3 d=4 e=5 error="no answer" cause=refused` + "\nlevel=WARN msg=m " + `a=1 b=2 c=3 d=4 e=5 error="no answer" f=6 cause=refused`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var b strings.Builder
			h, _ := NewHandler(Options{Output: &b, Cause: word})
			c.log(slog.New(h))
			if _, got, _ := strings.Cut(b.String(), "msg=m "); got != c.want+"\n" {
				t.Errorf("the line ends in %q, want %q", got, c.want)
			}
		})
	}
}
