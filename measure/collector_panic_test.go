package measure

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// One collector whose function crashes serves its last good read, and every
// other family of the page is served as before.
func TestACollectorThatPanicsCostsNoOtherFamily(t *testing.T) {
	var log strings.Builder
	r := NewRegistry("", WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	jobs := NewGaugeDesc("jobs", "Jobs.", UnitCount, nil)
	crash := false
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		if crash {
			panic("https://example.com/?key=SECRET")
		}
		e.Emit(jobs, 7)
		return nil
	}, jobs))
	disk := NewGaugeDesc("disk_free", "Free space.", UnitBytes, nil)
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error { e.Emit(disk, 42); return nil }, disk))

	scrape := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		r.Handler()(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
		return rec.Body.String()
	}
	scrape()
	crash = true
	for range 2 {
		page := scrape()
		for _, want := range []string{"\njobs 7\n", "\ndisk_free 42\n", "\ngo_goroutines "} {
			if !strings.Contains(page, want) {
				t.Errorf("the page after a crash lacks %q", want)
			}
		}
	}
	if fams, err := r.GatherOf(t.Context(), jobs); err != nil || len(fams) != 1 || len(fams[0].Samples) != 1 || fams[0].Samples[0].Value != 7 {
		t.Errorf("GatherOf(jobs) after a crash = %v, %v; want its last value 7", fams, err)
	}
	line := log.String()
	if strings.Count(line, "measure.collector.read_failed") != 1 || strings.Contains(line, "SECRET") {
		t.Errorf("the log = %q, want one read_failed line without the panic's value", line)
	}
	for _, want := range []string{"error_type=panic", "panic_type=string", "TestACollectorThatPanicsCostsNoOtherFamily", "collector_panic_test.go:"} {
		if !strings.Contains(line, want) {
			t.Errorf("the log %q lacks %q", line, want)
		}
	}
}

// askedError is an error with an Is method of the app's own.
type askedError struct{ is func() bool }

func (askedError) Error() string     { return "the source is gone" }
func (e askedError) Is(_ error) bool { return e.is() }

// A failed read's error is the app's code too: its methods may crash, or read
// the same registry, and neither costs another family or blocks a later read.
func TestACollectorsErrorCostsNoOtherFamily(t *testing.T) {
	for name, tc := range map[string]struct {
		is    func(r *Registry, jobs *Desc)
		class string
	}{
		"an error whose method crashes":           {func(*Registry, *Desc) { panic("no") }, "panic"},
		"an error whose method reads the metrics": {func(r *Registry, jobs *Desc) { _, _ = r.GatherOf(t.Context(), jobs) }, "other"},
	} {
		t.Run(name, func(t *testing.T) {
			var log strings.Builder
			r := NewRegistry("", WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
			up := NewGaugeDesc("up", "Up.", UnitNone, nil)
			r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error { e.Emit(up, 1); return nil }, up))
			jobs := NewGaugeDesc("jobs", "Jobs.", UnitCount, nil)
			asked := false // the read the error's method makes finds the source well
			r.MustRegister(NewCollector(func(context.Context, *Emitter) error {
				if asked {
					return nil
				}
				return askedError{func() bool {
					asked = true
					defer func() { asked = false }()
					tc.is(r, jobs)
					return false
				}}
			}, jobs))
			for range 2 {
				page := make(chan string, 1)
				go func() {
					rec := httptest.NewRecorder()
					r.Handler()(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
					page <- rec.Body.String()
				}()
				select {
				case got := <-page:
					if !strings.Contains(got, "\nup 1\n") {
						t.Errorf("the page = %q, want the other family on it", got)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the page still waits after 10 s")
				}
			}
			if want := "error_type=" + tc.class; !strings.Contains(log.String(), want) {
				t.Errorf("the log = %q, want %q", log.String(), want)
			}
		})
	}
}
