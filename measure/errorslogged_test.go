package measure_test

import (
	"maps"
	"strconv"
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

// Lines are logged while two pages are read, and none is lost. The race detector does not see
// into maps.Clone, so only a read in the middle of a write shows a lock that is missing there:
// one round finds it every second time.
func TestErrorsLogged_Concurrent(t *testing.T) {
	for range 8 {
		logWhileRead(t)
	}
}

func logWhileRead(t *testing.T) {
	t.Helper()
	const lines, names = 20_000, 400 // so many that a page is read in the middle of a write
	c := measure.NewErrorsLogged()
	regs := []*measure.Registry{measure.NewRegistry("myapp"), measure.NewRegistry("myapp")}
	for _, reg := range regs {
		reg.MustRegister(c)
	}
	var writing, reading sync.WaitGroup
	written := make(chan struct{})
	for range 4 {
		writing.Go(func() {
			for i := range lines {
				c.Inc("event." + strconv.Itoa(i%names))
			}
		})
	}
	for _, reg := range regs {
		reading.Go(func() {
			for {
				select {
				case <-written:
					return
				default:
					if _, err := reg.Gather(t.Context()); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	writing.Wait()
	close(written)
	reading.Wait()
	for _, reg := range regs {
		var got float64
		for _, n := range errorsOn(t, reg) {
			got += n
		}
		if got != 4*lines {
			t.Errorf("a page has %v lines, want %d", got, 4*lines)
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
