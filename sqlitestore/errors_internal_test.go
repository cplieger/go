package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// The folder of an app turns read-only while it runs. An app has to tell that from a fault of its own.
func TestSave_onADiskThatTakesNothing(t *testing.T) {
	d, note := oneNote(t)
	if err := d.w.do(t.Context(), "pragma query_only=on"); err != nil { // SQLite says the same of a disk
		t.Fatal(err)
	}
	if err := d.Save(t.Context(), note); !errors.Is(err, ErrDisk) || errors.Is(err, ErrFull) || errors.Is(err, ErrDamaged) {
		t.Errorf("Save() error = %v, want %v alone", err, ErrDisk)
	}
	if s, err := d.State(t.Context()); err != nil || s.Failed != 1 || s.FailingSince.IsZero() {
		t.Errorf("State() = %+v, %v, want one that the disk has refused", s, err)
	}
	if err := errors.Join(d.w.do(t.Context(), "pragma query_only=off"), d.Save(t.Context(), note)); err != nil {
		t.Errorf("Save() on a disk in order again: %v", err)
	}
}

// Linux turns a file system read-only after an error of its disk. The store sees it before the end of a
// save: it reads on, and saves go on once the disk takes them.
func TestSave_onAFileSystemThatTurnedReadOnly(t *testing.T) {
	d, note := oneNote(t)
	testhook.ReadOnly.Store(true)
	defer testhook.ReadOnly.Store(false)
	if err := d.Save(t.Context(), note); !errors.Is(err, ErrDisk) || errors.Is(err, ErrUnknown) {
		t.Errorf("Save() error = %v, want %v", err, ErrDisk)
	}
	count := func(want string) {
		t.Helper()
		if err := d.Read(t.Context(), func(ctx context.Context, tx *Tx) error {
			got, _, err := One(ctx, tx, func(r *sql.Rows) (n string, err error) { err = r.Scan(&n); return n, err }, "select count(*) from notes")
			if got != want {
				t.Errorf("there are %s notes, want %s", got, want)
			}
			return err
		}); err != nil {
			t.Errorf("Read() error = %v", err)
		}
	}
	count("0")
	testhook.ReadOnly.Store(false)
	if err := d.Save(t.Context(), note); err != nil {
		t.Errorf("Save() on a disk that takes saves again: %v", err)
	}
	count("1")
}

func oneNote(t *testing.T) (*DB, func(context.Context, *Tx) error) {
	t.Helper()
	part := Part{Name: "app", Steps: []Step{{SQL: "create table notes(body text not null) strict"}}}
	set, err := Create(t.Context(), Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.DiscardHandler), Files: []File{{Name: "app", Parts: []Part{part}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close(context.Background()) })
	return set.dbs["app"], func(ctx context.Context, tx *Tx) error {
		_, err := tx.ExecContext(ctx, "insert into notes values('hello')")
		return err
	}
}

// SQLite has the same words for a file that it cannot open to read.
func TestRead_neverEndsWithWhatASaveEndsWith(t *testing.T) {
	d, note := oneNote(t)
	err := d.Read(t.Context(), note) // a read that writes is READONLY for SQLite
	if err == nil || errors.Is(err, ErrDisk) {
		t.Errorf("Read() error = %v, want one that is not %v", err, ErrDisk)
	}
}
