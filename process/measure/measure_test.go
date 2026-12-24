package measure

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// page is what r answers, without the process's own numbers.
func page(t *testing.T, r *Registry) string {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if got := w.Header().Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	own, _, ok := strings.Cut(w.Body.String(), "# HELP process_start_time_seconds")
	if !ok {
		t.Error("the process's own numbers are missing")
	}
	return own
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestPage(t *testing.T) {
	r := New("app", "1.2", quiet())
	saved := r.Counter("saved_total", "Saved.\nBy \\ site.", Label{Name: "site", Values: []string{"a", "b"}}, Label{Name: "ok", Values: []string{"no", "yes"}})
	saved.Add(2, "b", "yes")
	saved.Add(0.5, "b", "yes")
	saved.Add(-1, "b", "yes")
	saved.Add(1, "new", "no")
	r.Counter("plain_total", "Plain.").Set(7)
	r.Gauge("never_set", "Never set.")
	odd := r.Gauge("odd", "Odd.", Label{Name: "text"})
	odd.Set(math.Inf(1), "a\"b\\c\nd\xff")
	odd.Set(math.NaN(), "")
	mode := r.Gauge("mode", "Mode.", Label{Name: "mode", Values: []string{"on", "off"}})
	mode.Only("on")
	mode.Only("off")
	r.Gauge("seen_timestamp_seconds", "Seen.").SetTime(time.UnixMilli(1798124400250))
	wait := r.Histogram("wait_seconds", "Wait.", []float64{0.1, 1}, Label{Name: "class"})
	for _, v := range []float64{0.1, 0.5, 7} {
		wait.Observe(v, "jobs")
	}
	const want = `# HELP app_build_info The running version.
# TYPE app_build_info gauge
app_build_info{version="1.2"} 1
# HELP app_saved_total Saved.\nBy \\ site.
# TYPE app_saved_total counter
app_saved_total{site="a",ok="no"} 0
app_saved_total{site="a",ok="yes"} 0
app_saved_total{site="b",ok="no"} 0
app_saved_total{site="b",ok="yes"} 2.5
app_saved_total{site="new",ok="no"} 1
# HELP app_plain_total Plain.
# TYPE app_plain_total counter
app_plain_total 7
# HELP app_odd Odd.
# TYPE app_odd gauge
app_odd{text=""} NaN
app_odd{text="a\"b\\c\nd` + "\uFFFD" + `"} +Inf
# HELP app_mode Mode.
# TYPE app_mode gauge
app_mode{mode="off"} 1
app_mode{mode="on"} 0
# HELP app_seen_timestamp_seconds Seen.
# TYPE app_seen_timestamp_seconds gauge
app_seen_timestamp_seconds 1.79812440025e+09
# HELP app_wait_seconds Wait.
# TYPE app_wait_seconds histogram
app_wait_seconds_bucket{class="jobs",le="0.1"} 1
app_wait_seconds_bucket{class="jobs",le="1"} 2
app_wait_seconds_bucket{class="jobs",le="+Inf"} 3
app_wait_seconds_sum{class="jobs"} 7.6
app_wait_seconds_count{class="jobs"} 3
`
	if got := page(t, r); got != want {
		t.Errorf("page:\n%s\nwant:\n%s", got, want)
	}
}

// Numbers read when asked: what is gone is gone, what cannot be read stays
// and says so, and a crash takes nothing else away.
func TestRead(t *testing.T) {
	r := New("app", "1", quiet())
	open := r.Gauge("problem", "Open problems.", Label{Name: "id"})
	now, fail := []string{"1", "2"}, ""
	r.Read("problems", func(context.Context) error {
		switch fail {
		case "error":
			return errors.New("the disk is away")
		case "crash":
			panic("oh")
		}
		open.Replace(func(set func(float64, ...string)) {
			for _, id := range now {
				set(1, id)
			}
		})
		return nil
	})
	check := func(want ...string) {
		t.Helper()
		got := page(t, r)
		for _, w := range want {
			if !strings.Contains(got, w+"\n") {
				t.Errorf("the page misses %q:\n%s", w, got)
			}
		}
		if n := strings.Count(got, "app_problem{"); n != len(want)-1 {
			t.Errorf("%d problems on the page, want %d", n, len(want)-1)
		}
	}
	check(`app_read_ok{numbers="problems"} 1`, `app_problem{id="1"} 1`, `app_problem{id="2"} 1`)
	now = []string{"3"}
	check(`app_read_ok{numbers="problems"} 1`, `app_problem{id="3"} 1`)
	for _, fail = range []string{"error", "crash"} {
		check(`app_read_ok{numbers="problems"} 0`, `app_problem{id="3"} 1`)
	}
}

func TestRequests(t *testing.T) {
	r := New("app", "1", quiet())
	count := r.Requests()
	count("GET", "/api/people/{id}", 404, 30*time.Millisecond)
	count("SECRET-1", "/", 405, 0)
	count("SECRET-2", "/", 405, 0)
	got := page(t, r)
	for _, want := range []string{
		`app_http_requests_total{method="GET",path="/api/people/{id}",status="404"} 1`,
		`app_http_requests_total{method="other",path="/",status="405"} 2`,
		`app_http_request_duration_seconds_bucket{le="0.025"} 2`,
		`app_http_request_duration_seconds_bucket{le="0.05"} 3`,
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("the page misses %q:\n%s", want, got)
		}
	}
}

func TestMistakes(t *testing.T) {
	r := New("app", "1", quiet())
	c := r.Counter("a_total", "A.", Label{Name: "x"})
	for name, wrong := range map[string]func(){
		"a name twice":     func() { r.Gauge("a_total", "A.") },
		"a bad name":       func() { r.Gauge("a-b", "A.") },
		"a bad label":      func() { r.Gauge("b", "B.", Label{Name: "a b"}) },
		"a label too few":  func() { c.Add(1) },
		"a label too many": func() { c.Add(1, "x", "y") },
		"a reserved label": func() { r.Histogram("h", "H.", nil, Label{Name: "le"}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			wrong()
		}()
	}
}

func TestManySeries(t *testing.T) {
	var out bytes.Buffer
	r := New("app", "1", slog.New(slog.NewTextHandler(&out, nil)))
	c := r.Counter("a_total", "A.", Label{Name: "x"})
	for i := range many + 10 {
		c.Add(1, strconv.Itoa(i))
	}
	if n := strings.Count(out.String(), "name=app_a_total"); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, out.String())
	}
}

// Of many states one is on at any moment, whoever asks and whoever changes it.
func TestOnlyOne(t *testing.T) {
	r := New("app", "1", quiet())
	states := []string{"a", "b", "c"}
	g := r.Gauge("state", "S.", Label{Name: "s", Values: states})
	g.Only("a")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			for range 300 {
				g.Only(states[i%3])
			}
		})
	}
	for range 50 {
		if got := page(t, r); strings.Count(got, `"} 1`) != 2 { // this one and the version
			t.Errorf("not one state is on:\n%s", got)
			break
		}
	}
	wg.Wait()
}

func TestTogether(t *testing.T) {
	r := New("app", "1", quiet())
	c := r.Counter("a_total", "A.", Label{Name: "x"})
	g := r.Gauge("g", "G.", Label{Name: "x"})
	r.Read("g", func(context.Context) error {
		g.Replace(func(set func(float64, ...string)) { set(1, "a") })
		return nil
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				c.Add(1, "a")
			}
			page(t, r)
		})
	}
	wg.Wait()
	if got := page(t, r); !strings.Contains(got, `app_a_total{x="a"} 1600`) {
		t.Errorf("lost some:\n%s", got)
	}
}

// What the process says about itself must be plausible.
func TestProcess(t *testing.T) {
	values := map[string]float64{}
	for l := range strings.Lines(string(process(nil))) {
		if name, v, ok := strings.Cut(strings.TrimSpace(l), " "); ok && name != "#" {
			values[name], _ = strconv.ParseFloat(v, 64)
		}
	}
	now := float64(time.Now().Unix())
	for name, between := range map[string][2]float64{
		"process_start_time_seconds":    {now - 600, now + 1},
		"process_resident_memory_bytes": {1 << 20, 1 << 32},
		"process_cpu_seconds_total":     {0.0001, 600},
		"process_open_fds":              {3, 1000},
		"go_goroutines":                 {1, 1000},
		"go_memstats_heap_alloc_bytes":  {1 << 14, 1 << 32},
	} {
		if v, ok := values[name]; !ok || v < between[0] || v > between[1] {
			t.Errorf("%s = %v, %v; want between %v", name, v, ok, between)
		}
	}
	if path := os.Getenv("MEASURE_PAGE"); path != "" { // for promtool check metrics
		w := httptest.NewRecorder()
		r := New("app", "1", quiet())
		r.Requests()("GET", "/", 200, time.Second)
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if err := os.WriteFile(path, w.Body.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func BenchmarkAdd(b *testing.B) {
	c := New("app", "1", quiet()).Counter("a_total", "A.", Label{Name: "x"}, Label{Name: "y"})
	for b.Loop() {
		c.Add(1, "some", "thing")
	}
}
