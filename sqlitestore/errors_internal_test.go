package sqlitestore

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
)

// The folder of an app turns read-only while it runs. An app has to tell that from a fault of its own.
func TestSave_onADiskThatTakesNothing(t *testing.T) {
	part := Part{Name: "app", Steps: []Step{{SQL: "create table notes(body text not null) strict"}}}
	set, err := Create(t.Context(), Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.DiscardHandler), Files: []File{{Name: "app", Parts: []Part{part}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close(context.WithoutCancel(t.Context())) //nolint:errcheck // the test is over
	d := set.dbs["app"]
	note := func(ctx context.Context, tx *Tx) error {
		_, err := tx.ExecContext(ctx, "insert into notes values('hello')")
		return err
	}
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
