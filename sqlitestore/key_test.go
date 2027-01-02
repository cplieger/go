package sqlitestore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// maySeal asks inside a save of each file.
func maySeal(t *testing.T, s *sqlitestore.Set, k *sealed.Sealer) (err error) {
	t.Helper()
	for _, name := range []string{"app", "people"} {
		d, e := s.DB(name)
		if e != nil {
			t.Fatal(e)
		}
		err = errors.Join(err, d.Save(t.Context(), func(_ context.Context, tx *sqlitestore.Tx) error { return tx.MaySeal(k) }))
	}
	return err
}

// An app seals its first secret, starts again, loses its key file, finds that of another
// installation in its place, and in the end somebody gives the old key up.
func TestCheckKey(t *testing.T) {
	ours, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	begun := time.Now().Truncate(time.Millisecond)
	c := keyed(t)
	s := create(t, c)
	check := func(when string, k *sealed.Sealer, want sqlitestore.Key) {
		t.Helper()
		got, err := s.CheckKey(t.Context(), k)
		if want.Newer.IsZero() != got.Newer.IsZero() || got.Newer.After(time.Now()) || got.Newer.Before(begun) && !got.Newer.IsZero() {
			t.Errorf("%s: a newer key since %v, want one since this test began: %t", when, got.Newer, !want.Newer.IsZero())
		}
		if want.Newer = got.Newer; err != nil || got != want {
			t.Errorf("%s: CheckKey() = %+v, %v, want %+v", when, got, err, want)
		}
		if err := maySeal(t, s, k); errors.Is(err, sqlitestore.ErrWrongKey) != (want.Foreign || !want.Newer.IsZero()) {
			t.Errorf("%s: MaySeal() error = %v", when, err)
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
	if err := errors.Join(s.NewKey(t.Context(), theirs), maySeal(t, s, theirs)); err != nil {
		t.Fatal(err)
	}
	check("after a person has given the old one up", theirs, sqlitestore.Key{Sealed: 2})
	check("with the old one found after all", ours, sqlitestore.Key{Sealed: 2, Newer: begun})
	check("with that one once more", ours, sqlitestore.Key{Sealed: 2, Newer: begun})
	check("with the new one back", theirs, sqlitestore.Key{Sealed: 2})
	if err := s.NewKey(t.Context(), ours); err != nil {
		t.Fatal(err)
	}
	check("after a person goes on with the old one", ours, sqlitestore.Key{Sealed: 2})
	check("with the other one then", theirs, sqlitestore.Key{Sealed: 2, Newer: begun})
	check("while the key is changed from the first to a third", both(t, [32]byte{3}, [32]byte{1}), sqlitestore.Key{Sealed: 2})
	check("with the copy of the file from before that", ours, sqlitestore.Key{Sealed: 2, Newer: begun})
	check("with both again", both(t, [32]byte{3}, [32]byte{1}), sqlitestore.Key{Sealed: 2})
	if err := maySeal(t, s, ours); !errors.Is(err, sqlitestore.ErrWrongKey) {
		t.Errorf("MaySeal() with the copy, once the file with both was seen: %v, want %v", err, sqlitestore.ErrWrongKey)
	}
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
	run(t, db(t, s, "app"), "update doors set code = 'sealed by the second'")
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if k, err := s.CheckKey(t.Context(), second); err != nil || k.Foreign {
		t.Errorf("CheckKey() = %+v, %v, want its own key", k, err)
	}
}

// The key file is away. The store hears of a new key, and its file cannot be written, as on a full
// disk. Then the old file is found, and nobody may be sent to look for one that never was.
func TestAnnounceKey_whoseFileNeverCame(t *testing.T) {
	old, announced, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2}), sealed.New([32]byte{3})
	s := create(t, keyed(t))
	check := func(when string, k *sealed.Sealer, foreign, newer bool) {
		t.Helper()
		if got, err := s.CheckKey(t.Context(), k); err != nil || got.Foreign != foreign || got.Newer.IsZero() == newer {
			t.Errorf("%s: CheckKey() = %+v, %v, want foreign: %t, a later key: %t", when, got, err, foreign, newer)
		}
	}
	announce := func(k *sealed.Sealer) {
		t.Helper()
		if err := s.AnnounceKey(t.Context(), k); err != nil {
			t.Fatal(err)
		}
	}
	announce(old)
	run(t, db(t, s, "app"), "insert into doors values('front', 'sealed')")
	check("another file before the next start", theirs, true, false)
	check("the one of the first start", old, false, false)
	announce(announced)
	check("the old file is found", old, false, false)
	check("the file of another installation", theirs, true, false)
	announce(announced)
	check("the second try has made the file", announced, false, false)
	check("the old file now", old, false, true)
}

// A person begins with a new key, and the old file turns up on the same day, before any start and
// any look with the new one.
func TestNewKey_countsAtOnce(t *testing.T) {
	first, second := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	s := create(t, keyed(t))
	run(t, db(t, s, "app"), "insert into doors values('front', 'sealed')")
	if _, err := s.CheckKey(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.AnnounceKey(t.Context(), second), s.NewKey(t.Context(), second)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.CheckKey(t.Context(), first); err != nil || got.Newer.IsZero() {
		t.Errorf("the old file on the same day: CheckKey() = %+v, %v, want a later key", got, err)
	}
}

// The first key is announced when it is made, and its file goes before any start has seen it. A
// second key takes its place and is used. Then the first file is found.
func TestCheckKey_anOlderKeyThatWasOnlyAnnounced(t *testing.T) {
	first, second := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	s := create(t, keyed(t))
	for _, step := range []struct {
		when    string
		k       *sealed.Sealer
		newer   bool
		prepare func() error
	}{
		{"no key file", nil, false, func() error {
			run(t, db(t, s, "app"), "insert into doors values('front', 'sealed')")
			return s.AnnounceKey(t.Context(), first)
		}},
		{"the second key", second, false, func() error { return s.AnnounceKey(t.Context(), second) }},
		{"the first file is found", first, true, nil},
		{"a person goes on with it", first, false, func() error { return s.NewKey(t.Context(), first) }},
		{"the second file after that", second, true, nil},
	} {
		if step.prepare != nil {
			if err := step.prepare(); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := s.CheckKey(t.Context(), step.k); err != nil || got.Foreign || got.Newer.IsZero() == step.newer {
			t.Errorf("%s: CheckKey() = %+v, %v, want a later key: %t", step.when, got, err, step.newer)
		}
	}
}

// The key is lost, a backup without secrets comes back, and the app makes a new key for it. Then
// somebody goes back to the secrets from before, which that key does not open.
func TestCheckKey_backToWhatALostKeySealed(t *testing.T) {
	lost, second := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	c := keyed(t)
	s := create(t, c)
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	run(t, db(t, s, "app"), "insert into doors values('front', 'sealed')")
	if _, err := s.CheckKey(t.Context(), lost); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if k, err := s.CheckKey(t.Context(), second); err != nil || k != (sqlitestore.Key{}) {
		t.Fatalf("with nothing sealed: CheckKey() = %+v, %v", k, err)
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if k, err := s.CheckKey(t.Context(), second); err != nil || !k.Foreign {
		t.Errorf("the new key beside what the lost one has sealed: %+v, %v, want it told apart", k, err)
	}
	if k, err := s.CheckKey(t.Context(), lost); err != nil || k.Foreign || !k.Newer.IsZero() {
		t.Errorf("the lost key, found again: %+v, %v, want the right one", k, err)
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

// The first of two files is damaged. The other still tells the key of another installation, and
// whoever asks before a new key is made gets no 0 without an error.
func TestCheckKey_besideAFileThatDoesNotOpen(t *testing.T) {
	ours, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	for name, c := range map[string]struct {
		file, fill string // where the sealed value is
		foreign    sqlitestore.Key
	}{
		"the sealed value is in the other": {"people", "insert into second values('ada', 'sealed')", sqlitestore.Key{Sealed: 1, Foreign: true}},
		"it is in the damaged one":         {"app", "insert into doors values('front', 'sealed')", sqlitestore.Key{}},
	} {
		t.Run(name, func(t *testing.T) {
			conf := keyed(t)
			app, good := filepath.Join(conf.Dir, "app.db"), filepath.Join(t.TempDir(), "good.db")
			s := create(t, conf)
			run(t, db(t, s, c.file), c.fill)
			if _, err := s.CheckKey(t.Context(), ours); err != nil {
				t.Fatal(err)
			}
			closed(t, s)
			cp(t, app, good)
			cp(t, filepath.Join(conf.Dir, "people.db"), app)

			s = open(t, conf)
			fits := c.foreign
			fits.Foreign = false
			for _, step := range []struct {
				who  string
				k    *sealed.Sealer
				want sqlitestore.Key
			}{{"no key", nil, fits}, {"our key", ours, fits}, {"their key", theirs, c.foreign}, {"their key again", theirs, c.foreign}} {
				if got, err := s.CheckKey(t.Context(), step.k); err == nil || got != step.want {
					t.Errorf("CheckKey(%s) = %+v, %v, want %+v and an error", step.who, got, err, step.want)
				}
			}
			closed(t, s)
			cp(t, good, app)

			s = open(t, conf)
			if got, err := s.CheckKey(t.Context(), theirs); err != nil || got != (sqlitestore.Key{Sealed: 1, Foreign: true}) {
				t.Errorf("with the file back: CheckKey(their key) = %+v, %v, want the key of another installation", got, err)
			}
		})
	}
}

// both is the sealer of a key file with two keys, as it is while the key is changed.
func both(t *testing.T, current, previous [32]byte) *sealed.Sealer {
	t.Helper()
	text := fmt.Sprintf("sealed-key/v1\ncurrent %s %x\nprevious %s %x\n",
		sealed.New(current).KeyIDs().Current, current, sealed.New(previous).KeyIDs().Current, previous)
	dir := filepath.Join(t.TempDir(), "keys")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(dir, "app.key"), []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
	f, err := sealed.OpenKeyFile(t.Context(), filepath.Join(dir, "app.key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f.Sealer()
}

// The key is changed while the first of two files is damaged. The other knows both keys from then
// on, so the new one alone is no key of another installation.
func TestCheckKey_aChangeBesideAFileThatDoesNotOpen(t *testing.T) {
	before, after := [32]byte{1}, [32]byte{2}
	c := keyed(t)
	s := create(t, c)
	run(t, db(t, s, "people"), "insert into second values('ada', 'sealed')")
	if _, err := s.CheckKey(t.Context(), sealed.New(before)); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	cp(t, filepath.Join(c.Dir, "people.db"), filepath.Join(c.Dir, "app.db"))
	s = open(t, c)
	for _, k := range []*sealed.Sealer{both(t, after, before), sealed.New(after)} {
		if got, err := s.CheckKey(t.Context(), k); err == nil || got != (sqlitestore.Key{Sealed: 1}) {
			t.Errorf("CheckKey(%+v) = %+v, %v, want a key that fits and an error", k.KeyIDs(), got, err)
		}
	}
}

// A person gives the old key up while the first of two files is damaged.
func TestNewKey_besideAFileThatDoesNotOpen(t *testing.T) {
	ours, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	c := keyed(t)
	s := create(t, c)
	run(t, db(t, s, "people"), "insert into second values('ada', 'sealed')")
	if _, err := s.CheckKey(t.Context(), ours); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	cp(t, filepath.Join(c.Dir, "people.db"), filepath.Join(c.Dir, "app.db"))
	s = open(t, c)
	may := func() error {
		return db(t, s, "people").Save(t.Context(), func(_ context.Context, tx *sqlitestore.Tx) error { return tx.MaySeal(theirs) })
	}
	if got, err := s.CheckKey(t.Context(), theirs); err == nil || !got.Foreign || !errors.Is(may(), sqlitestore.ErrWrongKey) {
		t.Errorf("CheckKey() before that = %+v, %v, and MaySeal() error = %v, want a foreign key and %v", got, err, may(), sqlitestore.ErrWrongKey)
	}
	if err := s.NewKey(t.Context(), theirs); err == nil {
		t.Error("NewKey() says nothing of the damaged file")
	}
	if err := may(); err != nil {
		t.Errorf("MaySeal() after that error = %v", err)
	}
	if got, err := s.CheckKey(t.Context(), theirs); err == nil || got.Foreign {
		t.Errorf("CheckKey() = %+v, %v, want the new key known and an error", got, err)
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
