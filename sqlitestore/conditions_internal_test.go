package sqlitestore

import (
	"errors"
	"io/fs"
	"syscall"
	"testing"
	"time"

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

// An app without a Set says the same of its files as one that has it.
func TestUnreadable(t *testing.T) {
	since := time.Date(2026, 12, 31, 23, 59, 58, 7, time.FixedZone("home", 3600))
	c := Unreadable("accounts", since, errors.Join(errors.New("the start has failed"), ErrNewer))
	if got, _ := c.Facts.Text("reason"); c.Code != CondUnreadable || c.ID != "accounts" || !c.Unhealthy || got != "newer" || !c.Since.Equal(since.Truncate(time.Second)) || c.Since.Location() != time.UTC {
		t.Errorf("Unreadable() = %+v with the reason %q", c, got)
	}
	if err := ConditionCodes().Check(c); err != nil {
		t.Errorf("the list of the app does not take it: %v", err)
	}
}
