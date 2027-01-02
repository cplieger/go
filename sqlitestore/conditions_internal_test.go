package sqlitestore

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// The user that the tests run as can read each file, so these errors are made here.
func TestReason(t *testing.T) {
	for want, err := range map[health.Text]error{
		"no_access":  plain(&fs.PathError{Op: "open", Path: "/config/live/app.db", Err: syscall.EACCES}),
		"next_start": errors.Join(errMissed, errors.New("and it did not close")),
		"copied":     ErrCopied,
		"full":       plain(&fs.PathError{Op: "write", Path: "/config/live/app.db-wal", Err: syscall.ENOSPC}),
		"read_only":  plain(&fs.PathError{Op: "open", Path: "/config/live/lock", Err: syscall.EROFS}),
		"other":      plain(&fs.PathError{Op: "open", Path: "/config/live/app.db", Err: syscall.EMFILE}),
	} {
		if got := reason(err); got != want {
			t.Errorf("reason(%v) = %q, want %q", err, got, want)
		}
	}
}

// A full disk and a copy made by root leave the data as it was, and nobody should be sent to a backup.
func TestReason_isNoneThatNeedsABackup(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want health.Text
	}{
		{errors.Join(errors.New("the start has failed"), ErrFull), "full"},
		{ErrNoRoom, "full"},
		{filesafe.ErrNotOwned, "no_access"},
	} {
		if got := reason(tt.err); got != tt.want {
			t.Errorf("reason(%v) = %q, want %q", tt.err, got, tt.want)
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

// A disk was full when the app started. SQLite says "disk I/O error" then, and every row is there.
func TestAsked_whatTheDiskSays(t *testing.T) {
	part := Part{Name: "app", Steps: []Step{{SQL: "create table notes(body text not null) strict"}}}
	set, err := Create(t.Context(), Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.DiscardHandler), Files: []File{{Name: "app", Parts: []Part{part}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close(context.WithoutCancel(t.Context())) }()
	w := set.dbs["app"].w
	if err := w.do(t.Context(), "pragma query_only=on"); err != nil {
		t.Fatal(err)
	}
	refused := w.do(t.Context(), "insert into notes values('hello')")
	defer testhook.SmallFile.Store(nil)
	for name, tt := range map[string]struct {
		disk error
		want health.Text
	}{"full": {syscall.ENOSPC, "full"}, "read-only": {syscall.EROFS, "read_only"}, "of another user": {syscall.EACCES, "no_access"}, "in order": {nil, "other"}} {
		says := func() error { return tt.disk }
		testhook.SmallFile.Store(&says)
		if got := set.asked(set.path("app"), refused); reason(got) != tt.want || !errors.Is(got, refused) {
			t.Errorf("a disk that is %s: %v with the reason %q, want %q", name, got, reason(got), tt.want)
		}
	}
	if got := set.asked(set.path("app"), ErrMissing); got != ErrMissing { //nolint:errorlint // it is not touched
		t.Errorf("asked(%v) = %v", ErrMissing, got)
	}
	if os.Geteuid() == 0 {
		return // who may write to everything
	}
	testhook.SmallFile.Store(nil)
	p := set.path("app")
	for _, of := range []string{p, walOf(p), filepath.Dir(p)} {
		st, err := os.Stat(of)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(of, st.Mode()&^0o222); err != nil {
			t.Fatal(err)
		}
		if got := set.asked(p, refused); reason(got) != "no_access" || !errors.Is(got, refused) {
			t.Errorf("%s can only be read: %v with the reason %q, want no_access", filepath.Base(of), got, reason(got))
		}
		if err := os.Chmod(of, st.Mode()); err != nil {
			t.Fatal(err)
		}
	}
}
