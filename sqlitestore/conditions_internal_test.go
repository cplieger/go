package sqlitestore

import (
	"errors"
	"io/fs"
	"syscall"
	"testing"

	"github.com/cplieger/go/health/v2"
)

// The user that the tests run as can read each file, so these errors are made here.
func TestReason(t *testing.T) {
	for want, err := range map[health.Text]error{
		"no_access":  plain(&fs.PathError{Op: "open", Path: "/config/live/app.db", Err: syscall.EACCES}),
		"next_start": errors.Join(errMissed, errors.New("and it did not close")),
		"copied":     ErrCopied,
		"other":      plain(&fs.PathError{Op: "open", Path: "/config/live/app.db", Err: syscall.EMFILE}),
	} {
		if got := reason(err); got != want {
			t.Errorf("reason(%v) = %q, want %q", err, got, want)
		}
	}
}
