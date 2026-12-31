package sqlitestore_test

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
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
// gone, so nobody can tell the room on the disk any more.
func TestState_conditions(t *testing.T) {
	c := config(t, file("People", people...))
	d := db(t, create(t, c), "People")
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
	t.Cleanup(func() { _ = os.Rename(c.Dir+"-away", c.Dir) })
	gone, err := d.State(t.Context())
	if err == nil || !reflect.DeepEqual(gone.Unasked, []string{sqlitestore.CondDiskLow}) {
		t.Errorf("State() without its folder: %v and nothing told of %v, want an error and %s", err, gone.Unasked, sqlitestore.CondDiskLow)
	}
	if !reflect.DeepEqual(gone.Conditions, first.Conditions) {
		t.Errorf("a second later State() has %+v, want what it had: %+v", gone.Conditions, first.Conditions)
	}
}
