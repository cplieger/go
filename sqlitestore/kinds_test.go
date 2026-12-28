package sqlitestore_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

func TestChanged_isToldInOrderAndOnlyWhenSaved(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	d := db(t, s, "app")
	var mu sync.Mutex
	var heard []string
	var epoch string
	stop := d.OnSaved(func(all []sqlitestore.Change) {
		mu.Lock()
		defer mu.Unlock()
		for _, x := range all {
			heard, epoch = append(heard, fmt.Sprintf("%s%d%v", x.Kind, x.Number, x.Keys)), x.Epoch
		}
	})
	d.OnSaved(func([]sqlitestore.Change) { panic("a fault of the app") })
	refused := errors.New("refused")
	for i := range 5 {
		err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			n, err := tx.Changed(ctx, "people", fmt.Sprint("p", i))
			if err != nil {
				return err
			}
			if i == 2 {
				return refused
			}
			if want := uint64(i + 1); i < 2 && n != want {
				t.Errorf("Changed() = %d, want %d", n, want)
			}
			_, err = tx.ExecContext(ctx, "insert into people(mail) values(?)", i)
			return err
		})
		if (i == 2) != errors.Is(err, refused) {
			t.Errorf("save %d: %v", i, err)
		}
	}
	var now string
	var n map[string]uint64
	err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		now, n, err = tx.Numbers(ctx, "people", "films")
		return err
	})
	if err != nil || n["people"] != 4 || n["films"] != 0 {
		t.Errorf("Numbers() = %v, %v, want people 4, films 0", n, err)
	}
	stop() // waits until everything was told
	closed(t, s)
	want := "[people1[p0] people2[p1] people3[p3] people4[p4]]"
	if got := fmt.Sprint(heard); got != want {
		t.Errorf("heard %s, want %s", got, want)
	}
	if epoch != now {
		t.Errorf("a change names the epoch %q, a read %q", epoch, now)
	}

	err = db(t, open(t, c), "app").Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		epoch, n, err = tx.Numbers(ctx, "people")
		return err
	})
	if err != nil || n["people"] != 4 || epoch == now || epoch == "" {
		t.Errorf("after opening again: number %d (want 4), epoch %q (before %q), %v", n["people"], epoch, now, err)
	}
}

func TestOnSaved_slowListenerHoldsUpNoSave(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	leave := make(chan struct{})
	defer close(leave)
	d.OnSaved(func([]sqlitestore.Change) { <-leave })
	done := make(chan error, 1)
	go func() {
		var err error
		for range 20 {
			err = errors.Join(err, d.Save(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.Changed(ctx, "people")
				return err
			}))
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the saves wait for the listener")
	}
}
