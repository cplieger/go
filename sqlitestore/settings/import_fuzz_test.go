package settings_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// What an import has taken is readable, right, and can be saved again as it is.
func FuzzImport_takesOnlyWhatIsRight(f *testing.F) {
	a := newApp(f, sealed.NewEphemeral())
	in := withPassword("", "mail.example.com", "hunter2")
	in.Value.TLS = new(bool)
	if err := a.db.Save(f.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		now, err := a.mail.Stored(ctx, tx)
		if err == nil {
			in.Tag = now.Tag
			_, err = a.mail.Set(ctx, tx, alice, in)
		}
		return err
	}); err != nil {
		f.Fatal(err)
	}
	good, err := a.all.Export(f.Context(), a.db, nil)
	if err != nil {
		f.Fatal(err)
	}
	for _, change := range [][2]string{{"", ""}, {"587", "0"}, {"587", `"smtp"`}, {"mail.example.com", "other"}, {`"mail"`, `"nobody"`}, {"{", "["}, {"null", "1"}, {`"X-App"`, `"X-Api-Key"`}, {"3", "1e999"}} {
		f.Add([]byte(replaced(string(good), change[0], change[1])))
	}
	f.Add(good[:len(good)/2])
	f.Fuzz(func(t *testing.T, b []byte) {
		back := errors.New("nothing of it stays")
		err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if _, err := a.all.Import(ctx, tx, alice, b, nil); err != nil {
				return back
			}
			st, err := a.mail.Stored(ctx, tx)
			if err != nil || len(st.Invalid) > 0 {
				t.Errorf("after an import that went well: %+v, %v", st, err)
			}
			again, err := a.mail.Set(ctx, tx, alice, settings.Input[mail]{Tag: st.Tag, Value: st.Value})
			if err != nil || len(again.Changed) > 0 {
				t.Errorf("the same values saved again: %v, %v", again.Changed, err)
			}
			return back
		})
		if !errors.Is(err, back) {
			t.Errorf("Save() error = %v", err)
		}
	})
}
