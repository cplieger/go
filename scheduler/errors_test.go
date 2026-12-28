package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/textproto"
	"os"
	"strings"
	"syscall"
	"testing"
)

// A cause's own text can hold a path or a caller's value, so no rendering of an Error
// shows it, and errors.Is still finds it.
func TestErrorShowsNoForeignText(t *testing.T) {
	t.Parallel()
	const marker = "tok3n-abc123"
	cause := textproto.ProtocolError(marker)
	err := fileFault("open lock file", cause)
	var line bytes.Buffer
	slog.New(slog.NewTextHandler(&line, nil)).Error("fault", "err", *err)
	for how, got := range map[string]string{
		"Error()":                       err.Error(),
		"%#v on the error":              fmt.Sprintf("%#v", err),
		"%+v on the dereferenced value": fmt.Sprintf("%+v", *err),
		"a slog text handler's line":    line.String(),
	} {
		if strings.Contains(got, marker) {
			t.Errorf("%s = %q, must not render %q", how, got, marker)
		}
	}
	if !errors.Is(err, cause) {
		t.Errorf("errors.Is(%v, its cause) = false", err)
	}
}

func TestErrorNamesTheReasonItKnows(t *testing.T) {
	t.Parallel()
	for want, cause := range map[string]error{
		"scheduler: open lock file: permission denied": syscall.EACCES,
		"scheduler: open lock file: errno 7654321":     syscall.Errno(7654321),
		"scheduler: open lock file: deadline exceeded": os.ErrDeadlineExceeded,
		"scheduler: open lock file: canceled":          fmt.Errorf("x: %w", context.Canceled),
		"scheduler: open lock file":                    errors.New("something of another package"),
	} {
		if got := fileFault("open lock file", cause).Error(); got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	}
}
