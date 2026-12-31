package backup_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
)

type look struct {
	Theme string `json:"theme"`
}

// A person wants the settings of last night back, and keeps what they have written since.
func TestSettings_ofABackupAlone(t *testing.T) {
	section := &settings.Section[look]{Name: "look", Secrets: []settings.Secret{{Name: "token", For: []string{"theme"}}}}
	place := &settings.Section[look]{Name: "place", Local: true}
	all, err := settings.New("notes", sealed.New([32]byte{1}), nil, section, place)
	if err != nil {
		t.Fatal(err)
	}
	a := newApp(t, func(c *backup.Config) {
		c.Store.Files[0].Parts = append([]sqlitestore.Part{all.Part()}, c.Store.Files[0].Parts...)
	})
	save := func(do func(ctx context.Context, tx *sqlitestore.Tx) error) {
		t.Helper()
		db, err := a.set.DB("notes")
		if err == nil {
			err = db.Save(t.Context(), do)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	theme := func(v, token string) {
		t.Helper()
		save(func(ctx context.Context, tx *sqlitestore.Tx) error {
			was, err := section.Stored(ctx, tx)
			if err == nil {
				_, err = section.Set(ctx, tx, "ada", settings.Input[look]{Tag: was.Tag, Value: look{v}, Secrets: map[string]settings.SecretChange{"token": settings.Replace(masked.NewSecret(token))}})
			}
			return err
		})
	}
	theme("dark", "of last night")
	save(func(ctx context.Context, tx *sqlitestore.Tx) error {
		was, err := place.Stored(ctx, tx)
		if err == nil {
			_, err = place.Set(ctx, tx, "ada", settings.Input[look]{Tag: was.Tag, Value: look{"of the old server"}})
		}
		return err
	})
	made := a.run(t, backup.ByHand)
	theme("light", "of today")
	a.save(t, "notes", oneNote)

	name := map[string]string{}
	for _, x := range made {
		name[x.File] = x.Name
	}
	text, err := a.b.Settings(t.Context(), name["notes"], all, nil)
	if err != nil || strings.Contains(string(text), "last night") {
		t.Fatalf("Settings() = %s, %v, want them without the secret", text, err)
	}
	if left, err := os.ReadDir(filepath.Join(a.c.Store.Dir, "scratch")); err != nil || len(left) != 0 {
		t.Errorf("it has left %v, %v", left, err)
	}
	save(func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := tx.ExecContext(ctx, "delete from settings_sections where name = 'place'"); err != nil {
			return err // as on a new server
		}
		_, err := all.Import(ctx, tx, "ada", text, nil)
		return err
	})
	db, err := a.set.DB("notes")
	if err != nil {
		t.Fatal(err)
	}
	err = db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		s, err := section.Stored(ctx, tx)
		if err == nil && s.Value.Theme != "dark" {
			t.Errorf("the settings are %+v, want those of the backup", s.Value)
		}
		p, e := place.Stored(ctx, tx)
		if e == nil && (p.Value.Theme != "" || p.Offered == nil || p.Offered.Theme != "of the old server") {
			t.Errorf("what belongs to one installation is %+v and offers %+v, want only an offer", p.Value, p.Offered)
		}
		err = errors.Join(err, e)
		return err
	})
	if n := a.notes(t); err != nil || n != 1 {
		t.Errorf("%d notes, %v, want the one of today", n, err)
	}
	for bad, want := range map[string]error{"notes-20200101T000000Z.db": backup.ErrNotOurs, "../" + name["notes"]: backup.ErrNotOurs, name["accounts"]: backup.ErrNotOurs} {
		if _, err := a.b.Settings(t.Context(), bad, all, nil); !errors.Is(err, want) {
			t.Errorf("Settings(%q) error = %v, want %v", bad, err, want)
		}
	}
}
