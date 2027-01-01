package measure_test

import (
	"maps"
	"sync"
	"testing"

	"github.com/cplieger/go/measure/v3"
)

// errorsOn is what a registry's page says of the lines at ERROR.
func errorsOn(t *testing.T, reg *measure.Registry) map[string]float64 {
	t.Helper()
	all, err := reg.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var found []measure.Family
	for _, f := range all {
		if f.Name == "myapp_errors_logged_total" && f.Type == measure.TypeCounter {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the counter is on the page %d times, want once", len(found))
	}
	out := map[string]float64{}
	for _, s := range found[0].Samples {
		if len(s.Labels) != 1 || s.Labels[0].Name != "event" {
			t.Fatalf("a series has the labels %v, want event alone", s.Labels)
		}
		out[s.Labels[0].Value] = s.Value
	}
	return out
}

// An app that starts anew in its process has a second registry, and what was logged before it
// is on its page too.
func TestErrorsLogged_everyRegistryHasAllOfThem(t *testing.T) {
	c := measure.NewErrorsLogged()
	first := measure.NewRegistry("myapp")
	first.MustRegister(c)
	if got, want := errorsOn(t, first), map[string]float64{"other": 0}; !maps.Equal(got, want) {
		t.Errorf("before the first line: %v, want %v", got, want)
	}
	c.Inc("store.export.failed")
	second := measure.NewRegistry("myapp")
	second.MustRegister(c)
	if err := second.Register(c); err == nil {
		t.Error("one registry takes it twice")
	}
	c.Inc("store.export.failed")
	c.Inc("other")
	for name, reg := range map[string]*measure.Registry{"first": first, "second": second} {
		if got, want := errorsOn(t, reg), map[string]float64{"other": 1, "store.export.failed": 2}; !maps.Equal(got, want) {
			t.Errorf("the %s registry has %v, want %v", name, got, want)
		}
	}
}

// Lines are logged while two pages are read, and none is lost.
func TestErrorsLogged_Concurrent(t *testing.T) {
	c := measure.NewErrorsLogged()
	regs := []*measure.Registry{measure.NewRegistry("myapp"), measure.NewRegistry("myapp")}
	for _, reg := range regs {
		reg.MustRegister(c)
	}
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			for range 500 {
				c.Inc("store.export.failed")
			}
		})
	}
	for _, reg := range regs {
		all.Go(func() {
			for range 50 {
				if _, err := reg.Gather(t.Context()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	all.Wait()
	for _, reg := range regs {
		if got := errorsOn(t, reg)["store.export.failed"]; got != 2000 {
			t.Errorf("a page has %v lines, want 2000", got)
		}
	}
}

func TestErrorsLogged_none(t *testing.T) {
	for name, c := range map[string]*measure.ErrorsLogged{"nil": nil, "zero": {}} {
		if err := measure.NewRegistry("myapp").Register(c); err == nil {
			t.Errorf("Register takes a %s counter, which the first line at ERROR would crash on", name)
		}
	}
}
