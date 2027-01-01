package sqlitestore_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// codes are the codes of these conditions, each of which has to be as the list says.
func codes(t *testing.T, all []health.Condition) (names []string) {
	t.Helper()
	for _, c := range all {
		if err := sqlitestore.ConditionCodes().Check(c); err != nil {
			t.Error(err)
		}
		names = append(names, c.Code)
	}
	return names
}

func TestConditionCodes(t *testing.T) {
	if err := sqlitestore.ConditionCodes().Validate(); err != nil {
		t.Error(err)
	}
}

// A file near its limit says so with its name, its sizes and since when. Then the folder is
// gone for a second, so nobody can tell the sizes.
func TestState_conditions(t *testing.T) {
	c := config(t, file("people", people...))
	d := db(t, create(t, c), "people")
	const limit = 1 << 20
	if err := d.Limit(t.Context(), limit); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Second)
	first := state(t, d)
	for i := 0; first.Conditions == nil; i++ {
		if err := add(d, strings.Repeat("x", 20_000)+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
		first = state(t, d)
	}
	if got := codes(t, first.Conditions); !reflect.DeepEqual(got, []string{sqlitestore.CondNearFull}) || first.Unasked != nil {
		t.Fatalf("State() has %v and nothing told of %v, want %s", got, first.Unasked, sqlitestore.CondNearFull)
	}
	near := first.Conditions[0]
	used, _ := near.Facts.Number("in_use_bytes")
	most, _ := near.Facts.Number("max_bytes")
	if near.ID != "people" || near.Since.Before(start) || used <= limit/2 || used > limit || most != limit {
		t.Errorf("the condition = %+v", near)
	}

	time.Sleep(time.Second)
	if err := os.Rename(c.Dir, c.Dir+"-away"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Rename(c.Dir+"-away", c.Dir) }()
	gone, err := d.State(t.Context())
	if err != nil || gone.Why == nil || !reflect.DeepEqual(gone.Unasked, []string{sqlitestore.CondFull, sqlitestore.CondNearFull, sqlitestore.CondDiskLow, sqlitestore.CondLogLong}) {
		t.Errorf("State() without its folder: %v, %v and nothing told of %v, want no error, a reason and what goes by a size", err, gone.Why, gone.Unasked)
	}
	if got := codes(t, gone.Conditions); !slices.Equal(got, []string{sqlitestore.CondGone}) || !gone.Conditions[0].Unhealthy || near.Unhealthy {
		t.Errorf("State() without its folder has %v, want %s", got, sqlitestore.CondGone)
	}
	if err := os.Rename(c.Dir+"-away", c.Dir); err != nil {
		t.Fatal(err)
	}
	if back := state(t, d); !reflect.DeepEqual(back.Conditions, first.Conditions) {
		t.Errorf("State() a second later, with its folder, has %+v, want what it had: %+v", back.Conditions, first.Conditions)
	}
}

// A caller that gives up leaves the size of the file unknown. A large file could need all the
// room that the disk has left.
func TestState_unknownSize(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	left := int64(500 << 20)
	free := func() int64 { return left }
	testhook.FreeRoom.Store(&free)
	defer testhook.FreeRoom.Store(nil)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	s, err := d.State(ctx)
	if !errors.Is(err, context.Canceled) || len(s.Conditions) != 0 || !slices.Contains(s.Unasked, sqlitestore.CondDiskLow) {
		t.Errorf("State() = %v and nothing told of %v, %v, want %s among what is not told", s.Conditions, s.Unasked, err, sqlitestore.CondDiskLow)
	}
	left = 100 << 20
	if s, _ = d.State(ctx); !slices.Equal(codes(t, s.Conditions), []string{sqlitestore.CondDiskLow}) {
		t.Errorf("State() has %v with 100 MB left, want %s for a file of any size", s.Conditions, sqlitestore.CondDiskLow)
	}
}

// A store that is closed has no state, also when its last save has ended in doubt.
func TestState_closed(t *testing.T) {
	for name, doubt := range map[string]bool{"in order": false, "after a save whose end nobody knows": true} {
		t.Run(name, func(t *testing.T) {
			s := create(t, config(t, file("app", people...)))
			d := db(t, s, "app")
			if doubt {
				defer testhook.Set(d, testhook.Hooks{Commit: func(func() error) error { return errors.New("the disk is gone") }})()
				if err := add(d, "a"); !errors.Is(err, sqlitestore.ErrUnknown) {
					t.Fatal(err)
				}
			}
			closed(t, s)
			if _, err := d.State(t.Context()); !errors.Is(err, sqlitestore.ErrClosed) {
				t.Errorf("State() of a closed store error = %v, want %v", err, sqlitestore.ErrClosed)
			}
		})
	}
}
