package sqlitestore_test

import (
	"errors"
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
