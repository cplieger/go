package sqlitestore_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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

// Only what SQLite or the disk refuses counts, also when the function has its own word for it.
func TestState_savesThatTheDiskRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		set := create(t, config(t, file("app", people...)))
		d := db(t, set, "app")
		own := errors.New("not today")
		insert := func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert into people(mail) values(hex(randomblob(20000)))")
			return err
		}
		for name, fn := range map[string]func(context.Context, *sqlitestore.Tx) error{
			"the app": func(context.Context, *sqlitestore.Tx) error { return own },
			"a rule": func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.ExecContext(ctx, "insert into people(mail) values(null)")
				return err
			},
		} {
			if err := d.Save(t.Context(), fn); err == nil {
				t.Fatalf("%s has refused nothing", name)
			}
		}
		gone, cancel := context.WithCancel(t.Context())
		if err := d.Save(gone, func(context.Context, *sqlitestore.Tx) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("Save() that was given up error = %v", err)
		}
		if s := state(t, d); s.Failed != 0 || !s.FailingSince.IsZero() || s.NotSaved != 3 {
			t.Errorf("State() = %+v, want three that were not saved and none that the disk refused", s)
		}

		if err := d.Limit(t.Context(), 1); err != nil { // nothing more fits
			t.Fatal(err)
		}
		first := time.Now()
		if err := d.Save(t.Context(), insert); !errors.Is(err, sqlitestore.ErrFull) {
			t.Fatalf("Save() into a full file error = %v", err)
		}
		time.Sleep(3 * time.Minute)
		if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { // it never comes to the disk
			_, err := tx.ExecContext(ctx, "delete from people where mail='nobody'")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if insert(ctx, tx) != nil {
				return own
			}
			return nil
		}); !errors.Is(err, own) {
			t.Fatalf("Save() with an error of its own = %v", err)
		}
		if s := state(t, d); s.Failed != 2 || !s.FailingSince.Equal(first) || !slices.Contains(s.Conditions(), sqlitestore.CondFailing) {
			t.Errorf("State() = %+v with %v, want two since %v, and %s", s, s.Conditions(), first, sqlitestore.CondFailing)
		}

		if err := errors.Join(d.Limit(t.Context(), sqlitestore.NoLimit), d.Save(t.Context(), insert)); err != nil {
			t.Fatal(err)
		}
		if s := state(t, d); s.Failed != 2 || !s.FailingSince.IsZero() || slices.Contains(s.Conditions(), sqlitestore.CondFailing) {
			t.Errorf("State() after a save = %+v with %v, want that nothing fails now", s, s.Conditions())
		}
		closed(t, set)
	})
}
