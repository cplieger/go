package sqlitestore_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
)

// keyed is a store of two files, each with a column that the key of the app has sealed.
func keyed(t *testing.T) sqlitestore.Config {
	t.Helper()
	return config(t,
		sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{{
			Name: "app", Steps: []sqlitestore.Step{{SQL: "create table doors(id text primary key, code text) strict"}},
			Secret: []string{"doors.code"}, Sealed: []string{"doors.code"},
		}}},
		sqlitestore.File{Name: "people", Parts: []sqlitestore.Part{{
			Name: "people", Steps: []sqlitestore.Step{{SQL: "create table second(person text primary key, secret text not null) strict"}},
			NoBackup: []string{"second"}, Sealed: []string{"second.secret"},
		}}},
	)
}

func run(t *testing.T, d *sqlitestore.DB, query string) {
	t.Helper()
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { _, err := tx.ExecContext(ctx, query); return err }); err != nil {
		t.Fatal(err)
	}
}

// An app seals its first secret, starts again, loses its key file, finds that of another
// installation in its place, and in the end somebody gives the old key up.
func TestCheckKey(t *testing.T) {
	ours, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	c := keyed(t)
	s := create(t, c)
	check := func(when string, k *sealed.Sealer, want sqlitestore.Key) {
		t.Helper()
		if got, err := s.CheckKey(t.Context(), k); err != nil || got != want {
			t.Errorf("%s: CheckKey() = %+v, %v, want %+v", when, got, err, want)
		}
	}
	check("at a first start with no key yet", nil, sqlitestore.Key{})
	check("with a key and nothing sealed", theirs, sqlitestore.Key{})
	check("with another one and still nothing sealed", ours, sqlitestore.Key{})
	run(t, db(t, s, "app"), "insert into doors values('front', 'sealed'), ('back', null), ('side', '')")
	check("with one in the first file", ours, sqlitestore.Key{Sealed: 1})
	run(t, db(t, s, "people"), "insert into second values('ada', 'sealed')")
	closed(t, s)

	s = open(t, c)
	check("at the next start", ours, sqlitestore.Key{Sealed: 2})
	check("without the key file", &sealed.Sealer{}, sqlitestore.Key{Sealed: 2})
	check("with the key file of another installation", theirs, sqlitestore.Key{Sealed: 2, Foreign: true})
	check("with it once more", theirs, sqlitestore.Key{Sealed: 2, Foreign: true})
	check("with the right one again", ours, sqlitestore.Key{Sealed: 2})
	if err := s.NewKey(t.Context(), theirs); err != nil {
		t.Fatal(err)
	}
	check("after a person has given the old one up", theirs, sqlitestore.Key{Sealed: 2})
	check("with the old one found after all", ours, sqlitestore.Key{Sealed: 2})
}

// Everything sealed has gone, the key file is lost, and the app makes a new one by itself.
func TestCheckKey_aNewKeyWithNothingSealed(t *testing.T) {
	first, second := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	s := create(t, keyed(t))
	d := db(t, s, "app")
	run(t, d, "insert into doors values('front', 'sealed')")
	for _, step := range []struct {
		k      *sealed.Sealer
		before string
	}{{first, "delete from doors"}, {nil, ""}, {second, "insert into doors values('front', 'sealed anew')"}, {second, ""}} {
		if k, err := s.CheckKey(t.Context(), step.k); err != nil || k.Foreign {
			t.Errorf("CheckKey() = %+v, %v, want its own key", k, err)
		}
		if step.before != "" {
			run(t, d, step.before)
		}
	}
}

// Somebody goes back to the state before a restore. The app takes a secret of today along, and
// the key that sealed it is a new one.
func TestCheckKey_afterGoingBack(t *testing.T) {
	first, second := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	c := keyed(t)
	c.Files[0].Parts[0].WentBack = func(ctx context.Context, today, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update doors set code = 'sealed by the second'")
		return err
	}
	s := create(t, c)
	run(t, db(t, s, "app"), "insert into doors values('front', 'sealed by the first')")
	if _, err := s.CheckKey(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if err := s.NewKey(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if k, err := s.CheckKey(t.Context(), second); err != nil || k.Foreign {
		t.Errorf("CheckKey() = %+v, %v, want its own key", k, err)
	}
}

// A restore keeps what the store knows of its key, and a backup never tells it to another
// machine.
func TestCheckKey_afterARestore(t *testing.T) {
	ours, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	c := keyed(t)
	c.Files[0].Parts[0].Restored = func(ctx context.Context, today, tx *sqlitestore.Tx) error {
		if today == nil {
			return nil
		}
		_, err := tx.ExecContext(ctx, "update doors set code = 'sealed' where id = 'front'") // that of today
		return err
	}
	s := create(t, c)
	run(t, db(t, s, "app"), "insert into doors values('front', 'sealed')")
	if _, err := s.CheckKey(t.Context(), ours); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if k, err := s.CheckKey(t.Context(), theirs); err != nil || !k.Foreign {
		t.Errorf("after a restore with the key of another installation: %+v, %v", k, err)
	}
	if k, err := s.CheckKey(t.Context(), ours); err != nil || k != (sqlitestore.Key{Sealed: 1}) {
		t.Errorf("after a restore with its own key: %+v, %v", k, err)
	}

	other := keyed(t)
	closed(t, create(t, other))
	if err := sqlitestore.Restore(t.Context(), other, sqlitestore.Restoring{File: "app", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	s = open(t, other)
	run(t, db(t, s, "app"), "update doors set code = 'sealed anew'")
	if k, err := s.CheckKey(t.Context(), theirs); err != nil || k != (sqlitestore.Key{Sealed: 1}) {
		t.Errorf("the backup on another machine with a key of its own: %+v, %v", k, err)
	}
}

// Whoever asks before a new key is made gets no 0 where nobody can tell.
func TestCheckKey_aFileThatDoesNotOpen(t *testing.T) {
	c := keyed(t)
	closed(t, create(t, c))
	cp(t, filepath.Join(c.Dir, "app.db"), filepath.Join(c.Dir, "people.db"))
	s := open(t, c)
	if k, err := s.CheckKey(t.Context(), nil); err == nil {
		t.Errorf("CheckKey() beside a file that does not open = %+v without an error", k)
	}
}

func TestSealed_namesThatCannotBe(t *testing.T) {
	for name, column := range map[string]string{"one that would go into a backup": "doors.id", "one that is not there": "doors.key", "a table alone": "doors"} {
		c := keyed(t)
		p := &c.Files[0].Parts[0]
		p.Sealed = []string{column}
		if column == "doors.key" {
			p.Secret, p.NoBackup = nil, []string{"doors"}
		}
		if s, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrConfig) {
			t.Errorf("%s: Create() error = %v, want %v", name, err, sqlitestore.ErrConfig)
			if s != nil {
				closed(t, s)
			}
		}
	}
}
