package sqlitestore_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
)

// figures are the samples of the collector, by name and labels.
func figures(t *testing.T, c *measure.Collector) map[string]float64 {
	t.Helper()
	r := measure.NewRegistry("notes")
	if err := r.Register(c); err != nil {
		t.Fatal(err)
	}
	all, err := r.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, f := range all {
		if !strings.HasPrefix(f.Name, "notes_") {
			continue // those of Go and of the process
		}
		for _, s := range f.Samples {
			key := f.Name
			for _, l := range s.Labels {
				key += " " + l.Value
			}
			out[key] = s.Value
		}
	}
	return out
}

func TestMetrics(t *testing.T) {
	var set *sqlitestore.Set
	m := sqlitestore.Metrics(func() *sqlitestore.Set { return set })
	c := config(t, file("app", people...), file("other", people...))
	set = create(t, c)
	d := db(t, set, "app")
	d.SoftLimit(1 << 30)
	own := errors.New("no")
	if err := add(d, "a"); err != nil {
		t.Fatal(err)
	}
	if err := d.Save(t.Context(), func(context.Context, *sqlitestore.Tx) error { return own }); !errors.Is(err, own) {
		t.Fatal(err)
	}
	got := figures(t, m)
	for _, name := range []string{"notes_store_file_bytes app", "notes_store_file_bytes other", "notes_store_log_bytes app", "notes_store_disk_free_bytes"} {
		if got[name] <= 0 {
			t.Errorf("%s = %v, want more than nothing", name, got[name])
		}
	}
	for name, want := range map[string]float64{
		"notes_store_max_bytes app": 1 << 30, "notes_store_saves_total app saved": 1, "notes_store_saves_total app failed": 0,
		"notes_store_saves_total app refused": 1, "notes_store_saves_total other saved": 0,
	} {
		if v, is := got[name]; !is || v != want {
			t.Errorf("%s = %v, %t, want %v", name, v, is, want)
		}
	}
	if _, is := got["notes_store_max_bytes other"]; is {
		t.Error("a file without a limit has one")
	}
	// The folder goes away while the app runs. Whoever looks then needs the page most.
	if err := os.RemoveAll(c.Dir); err != nil {
		t.Fatal(err)
	}
	got = figures(t, sqlitestore.Metrics(func() *sqlitestore.Set { return set })) // each is for one registry
	if v, is := got["notes_store_saves_total app saved"]; !is || v != 1 {
		t.Errorf("without its folder the store has %v, want its saves all the same", got)
	}
	for _, name := range []string{"notes_store_file_bytes app", "notes_store_disk_free_bytes"} {
		if v, is := got[name]; is {
			t.Errorf("%s = %v without its folder, want no sample, since nobody can tell", name, v)
		}
	}
	set = nil
	if got := figures(t, sqlitestore.Metrics(func() *sqlitestore.Set { return nil })); len(got) != 0 {
		t.Errorf("with no store there are %v", maps.Collect(maps.All(got)))
	}
}

// An app that still takes deletions in a full file names its own limit.
func TestSoftLimit(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	size := state(t, d).Bytes
	d.SoftLimit(size)
	if s := state(t, d); s.MaxBytes != size || len(s.Conditions) != 1 || s.Conditions[0].Code != sqlitestore.CondFull {
		t.Errorf("State() has the limit %d and %v, want %d and %s", s.MaxBytes, s.Conditions, size, sqlitestore.CondFull)
	}
	if err := add(d, strings.Repeat("x", 100_000)); err != nil {
		t.Errorf("Save() beyond the limit of the app error = %v", err)
	}
	if err := d.Limit(t.Context(), 1<<30); err != nil {
		t.Fatal(err)
	}
	if s := state(t, d); s.MaxBytes != size {
		t.Errorf("State() has the limit %d, want the smaller one, %d", s.MaxBytes, size)
	}
	d.SoftLimit(sqlitestore.NoLimit)
	if s := state(t, d); s.MaxBytes != 1<<30 || len(s.Conditions) != 0 {
		t.Errorf("State() has the limit %d and %v, want %d and nothing wrong", s.MaxBytes, s.Conditions, 1<<30)
	}
}
