package httpclient_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

func TestLogCause(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		"level=WARN msg=m error=\"plexapi: connection refused\" cause=refused n=1\n": fmt.Errorf("plexapi: %w", syscall.ECONNREFUSED),
		"level=WARN msg=m error=\"no key\" n=1\n":                                    errors.New("no key"),
		"level=WARN msg=m error=<nil> n=1\n":                                         nil,
	} {
		var b strings.Builder
		log := slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}}))
		log.Warn("m", "error", err, httpclient.LogCause(err), "n", 1)
		if b.String() != want {
			t.Errorf("the line is %q, want %q", b.String(), want)
		}
	}
}
