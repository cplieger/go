package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

func state(t *testing.T, d *sqlitestore.DB) sqlitestore.State {
	t.Helper()
	s, err := d.State(t.Context())
	if err != nil {
		t.Fatalf("State() error = %v", err)
	}
	return s
}

func TestLimit_stopsGrowth(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	const limit = 1 << 20
	if err := d.Limit(t.Context(), limit); err != nil {
		t.Fatalf("Limit() error = %v", err)
	}
	long := strings.Repeat("x", 50_000)
	var err error
	near := false
	for i := 0; err == nil && i < 100; i++ {
		err = add(d, long+string(rune('a'+i)))
		near = near || slices.Contains(state(t, d).Conditions(), sqlitestore.CondNearFull)
	}
	if !errors.Is(err, sqlitestore.ErrFull) {
		t.Fatalf("Save() beyond the limit error = %v, want %v", err, sqlitestore.ErrFull)
	}
	if !near {
		t.Errorf("no condition %s before the limit", sqlitestore.CondNearFull)
	}
	s := state(t, d)
	if s.Bytes > limit || s.MaxBytes != limit || s.NotSaved != 1 || s.Saves == 0 {
		t.Errorf("State() = %+v", s)
	}
	if err := add(d, "small"); err != nil {
		t.Errorf("a small save after a refused one: %v", err)
	}
	if err := d.Limit(t.Context(), sqlitestore.NoLimit); err != nil {
		t.Fatal(err)
	}
	if err := add(d, long); err != nil {
		t.Errorf("Save() without a limit error = %v", err)
	}
}

func TestShrink_givesRoomBack(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	for i := range 40 {
		if err := add(d, strings.Repeat("x", 100_000)+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from people")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if free := state(t, d).FreeBytes; free < 3_000_000 {
		t.Fatalf("only %d bytes are free after deleting", free)
	}
	if err := d.Shrink(t.Context()); err != nil {
		t.Fatalf("Shrink() error = %v", err)
	}
	if s := state(t, d); s.FreeBytes != 0 {
		t.Errorf("%d bytes are still free", s.FreeBytes)
	}
}

func TestShrink_deletedWordsGo(t *testing.T) {
	c := config(t, file("app", sqlitestore.Step{SQL: "create table notes(id integer primary key autoincrement, body text not null) strict; create virtual table ft using fts5(body, content='notes', content_rowid='id'); create trigger n after insert on notes begin insert into ft(rowid, body) values(new.id, new.body); end; create trigger o after delete on notes begin insert into ft(ft, rowid, body) values('delete', old.id, old.body); end"}))
	s := create(t, c)
	d := db(t, s, "app")
	for i := range 40 {
		if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert into notes(body) values('common word' || ?1), ('privateword' || ?1)", i)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from notes where body like 'private%'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Shrink(t.Context()); err != nil {
		t.Fatalf("Shrink() error = %v", err)
	}
	if got := ask(t, d, "select count(*) from ft('common')"); got != "40" {
		t.Errorf("%s rows are found, want 40", got)
	}
	closed(t, s)
	b, err := os.ReadFile(filepath.Join(c.Dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("privateword")) || bytes.Contains(b, []byte("rivateword")) {
		t.Error("a deleted word is still in the file")
	}
}
