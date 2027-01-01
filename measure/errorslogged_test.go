package measure_test

import (
	"testing"

	"github.com/cplieger/go/measure/v3"
)

func TestNewErrorsLogged(t *testing.T) {
	reg := measure.NewRegistry("myapp")
	c := measure.NewErrorsLogged()
	reg.MustRegister(c)
	value := func(event string) (float64, bool) {
		t.Helper()
		all, err := reg.GatherOf(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		f, ok := measure.Find(all, "myapp_errors_logged_total")
		if !ok {
			t.Fatal("myapp_errors_logged_total is not on the page")
		}
		s, ok := f.Sample(event)
		return s.Value, ok
	}
	if v, ok := value("other"); v != 0 || !ok {
		t.Errorf("before the first error, other = %v, %v, want 0 on the page", v, ok)
	}
	c.Inc("store.export.failed")
	if v, ok := value("store.export.failed"); v != 1 || !ok {
		t.Errorf("after one error = %v, %v, want 1", v, ok)
	}
}
