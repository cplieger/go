package measure_test

import (
	"maps"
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
	f, ok := measure.Find(all, "myapp_errors_logged_total")
	if !ok || f.Type != measure.TypeCounter {
		t.Fatalf("myapp_errors_logged_total on the page: %v, %q, want a counter", ok, f.Type)
	}
	out := map[string]float64{}
	for _, s := range f.Samples {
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
	c.Inc("store.export.failed")
	c.Inc("other")
	for name, reg := range map[string]*measure.Registry{"first": first, "second": second} {
		if got, want := errorsOn(t, reg), map[string]float64{"other": 1, "store.export.failed": 2}; !maps.Equal(got, want) {
			t.Errorf("the %s registry has %v, want %v", name, got, want)
		}
	}
	if err := second.Register(c); err == nil {
		t.Error("one registry takes it twice, and its page would have the family twice")
	}
}

func TestErrorsLogged_none(t *testing.T) {
	for name, c := range map[string]*measure.ErrorsLogged{"nil": nil, "zero": {}} {
		if err := measure.NewRegistry("myapp").Register(c); err == nil {
			t.Errorf("Register takes a %s counter, which the first line at ERROR would crash on", name)
		}
	}
}
