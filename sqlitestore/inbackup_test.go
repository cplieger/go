package sqlitestore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

func TestInBackup(t *testing.T) {
	restored := 0
	files := func(steps ...sqlitestore.Step) []sqlitestore.File {
		f := file("app", steps...)
		f.Parts[0].Restored = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error { restored++; return nil }
		return []sqlitestore.File{f, file("other", people...)}
	}
	c := config(t, files(people...)...)
	s := create(t, c)
	if err := add(db(t, s, "app"), "then"); err != nil {
		t.Fatal(err)
	}
	made := map[string]string{}
	for _, name := range []string{"app", "other"} {
		made[name] = filepath.Join(t.TempDir(), name+".db")
		if err := db(t, s, name).Backup(t.Context(), made[name]); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)

	// The version of today has a column more.
	c.Files = files(people[0], sqlitestore.Step{SQL: "alter table people add column up text generated always as (upper(mail)) virtual"})
	s = open(t, c)
	if err := add(db(t, s, "app"), "since"); err != nil {
		t.Fatal(err)
	}
	read := func(r sqlitestore.Restoring) (up string, err error) {
		t.Helper()
		b, err := s.InBackup(r)
		if err != nil {
			return "", err
		}
		return up, b.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			return tx.QueryRowContext(ctx, "select group_concat(up) from people").Scan(&up)
		})
	}
	before, err := os.ReadFile(made["app"])
	if err != nil {
		t.Fatal(err)
	}
	if up, err := read(sqlitestore.Restoring{File: "app", Backup: made["app"]}); err != nil || up != "THEN" {
		t.Errorf("the backup has %q, %v, want THEN", up, err)
	}
	if after, err := os.ReadFile(made["app"]); err != nil || string(after) != string(before) || restored != 0 {
		t.Errorf("the backup is the same: %t, %v, and Restored ran %d times", string(after) == string(before), err, restored)
	}
	want(t, db(t, s, "app"), "then", "since")
	b, err := s.InBackup(sqlitestore.Restoring{File: "app", Backup: made["app"]})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"delete from people", "pragma query_only=0", "pragma temp_store_directory='/tmp'"} {
		if err := b.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, bad)
			return err
		}); err == nil {
			t.Errorf("a read of a backup can %s", bad)
		}
	}
	if left, err := os.ReadDir(filepath.Join(c.Dir, "scratch")); err != nil || len(left) != 0 {
		t.Errorf("it has left %v, %v", left, err)
	}
	if _, err := read(sqlitestore.Restoring{File: "app", Backup: made["other"]}); !errors.Is(err, sqlitestore.ErrOther) {
		t.Errorf("the backup of another file: %v, want %v", err, sqlitestore.ErrOther)
	}
	if err := os.WriteFile(made["other"], before[:len(before)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(sqlitestore.Restoring{File: "app", Backup: made["other"]}); !errors.Is(err, sqlitestore.ErrDamaged) {
		t.Errorf("half a backup: %v, want %v", err, sqlitestore.ErrDamaged)
	}
	closed(t, s)
	if _, err := read(sqlitestore.Restoring{File: "app", Backup: made["app"]}); !errors.Is(err, sqlitestore.ErrClosed) {
		t.Errorf("after the end of the store: %v, want %v", err, sqlitestore.ErrClosed)
	}
}
