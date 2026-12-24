package measure_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/process/measure"
)

func Example() {
	r := measure.NewRegistry("myapp") // prefixes every registered metric name with "myapp_"
	reqs := measure.NewLabeledCounter("http_requests_total", "Total HTTP requests", measure.UnitCount, []string{"method", "route", "code"})
	dur := measure.NewHistogram("http_request_duration_seconds", "Request latency", measure.UnitSeconds, measure.WithBuckets([]float64{0.01, 0.05, 0.1, 0.5, 1, 5}))
	// Exposed as myapp_http_requests_total and myapp_http_request_duration_seconds.
	// MustRegister panics on a bad metric; Register returns the error instead.
	r.MustRegister(reqs, dur)

	reqs.Inc("GET", "/api/widget", "200")
	timer := measure.NewTimer(dur)
	timer.ObserveDuration()

	http.Handle("/metrics", r.Handler())
	// Output:
}

// A labeled counter has no series until its first record, so increase() over a
// failure that has never happened reads as no data, and an alert on it cannot
// tell "no failures" from "no series". Seed each label set known at start,
// from configuration or an enum, so the first failure shows as an increase.
// A source added while the program runs is recorded by the code that adds
// it, with Add(0, ...).
func ExampleWithSeed() {
	sources := []string{"plex", "sonarr"} // from the configuration
	var seeds [][]string
	for _, source := range sources {
		seeds = append(seeds, []string{source})
	}
	failures := measure.NewLabeledCounter("sync_failures_total", "Sync failures by source.", measure.UnitCount,
		[]string{"source"}, measure.WithSeed(seeds...))

	r := measure.NewRegistry("")
	r.MustRegister(failures)
	failures.Add(0, "radarr") // a source the operator added at run time
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP sync_failures_total Sync failures by source.
	// # TYPE sync_failures_total counter
	// sync_failures_total{source="plex"} 0
	// sync_failures_total{source="radarr"} 0
	// sync_failures_total{source="sonarr"} 0
}

// A label whose values the code fixes, such as a run's result, declares its
// list. Each seed set then holds only the configured labels, and measure
// seeds it once for each declared value, so a failure that has never
// happened still has a series at 0.
func ExampleWithValues() {
	seeds := [][]string{{"main", "app"}, {"main", "logs"}} // server and db, from the configuration
	backups := measure.NewLabeledCounter("backup_runs_total", "Backup runs by server, database and result.",
		measure.UnitCount, []string{"server", "db", "result"},
		measure.WithSeed(seeds...), measure.WithValues("result", "ok", "failed"))

	r := measure.NewRegistry("")
	r.MustRegister(backups)
	backups.Inc("main", "app", "ok")
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP backup_runs_total Backup runs by server, database and result.
	// # TYPE backup_runs_total counter
	// backup_runs_total{db="app",result="failed",server="main"} 0
	// backup_runs_total{db="app",result="ok",server="main"} 1
	// backup_runs_total{db="logs",result="failed",server="main"} 0
	// backup_runs_total{db="logs",result="ok",server="main"} 0
}

// A label set added while the program runs, such as a profile created in the
// UI, is seeded by the code that adds it, so its histogram shows before the
// first observation.
func ExampleLabeledHistogram_Seed() {
	wait := measure.NewLabeledHistogram("render_seconds", "Render time by profile.", measure.UnitSeconds,
		[]string{"profile"}, measure.WithBuckets([]float64{0.1, 1}))

	r := measure.NewRegistry("")
	r.MustRegister(wait)
	wait.Seed("films") // a profile the operator created
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP render_seconds Render time by profile.
	// # TYPE render_seconds histogram
	// render_seconds_bucket{profile="films",le="0.1"} 0
	// render_seconds_bucket{profile="films",le="1"} 0
	// render_seconds_bucket{profile="films",le="+Inf"} 0
	// render_seconds_sum{profile="films"} 0
	// render_seconds_count{profile="films"} 0
}

// A state set's Set makes one state current, so a scrape never sees two
// states at 1 or none. The page shows a gauge per state.
func ExampleStateSet() {
	mode := measure.NewStateSet("config_mode", "1 for the configuration's current mode, 0 for the others.",
		[]string{"mode"}, []string{"live", "dry_run"})
	mode.Set("dry_run")

	r := measure.NewRegistry("")
	r.MustRegister(mode)
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP config_mode 1 for the configuration's current mode, 0 for the others.
	// # TYPE config_mode gauge
	// config_mode{mode="dry_run"} 1
	// config_mode{mode="live"} 0
}

// Refresh a labeled gauge from each new snapshot by setting what is there and
// deleting what is gone. Never Reset and then set the survivors again: a
// scrape between the two sees an empty family, and every alert on it
// resolves. A gauge cannot list its series, so keep the previous keys.
func ExampleLabeledGauge_Delete() {
	active := measure.NewLabeledGauge("alerts_active", "Open alerts by source.", measure.UnitNone, []string{"source"})
	prev := map[string]bool{}
	refresh := func(open map[string]float64) {
		for source, n := range open {
			active.Set(n, source)
		}
		for source := range prev {
			if _, ok := open[source]; !ok {
				active.Delete(source)
			}
		}
		clear(prev)
		for source := range open {
			prev[source] = true
		}
	}

	refresh(map[string]float64{"plex": 1, "sonarr": 2})
	refresh(map[string]float64{"plex": 1}) // sonarr's alerts are all resolved

	r := measure.NewRegistry("")
	r.MustRegister(active)
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP alerts_active Open alerts by source.
	// # TYPE alerts_active gauge
	// alerts_active{source="plex"} 1
}

// RecordHTTP takes an unlabeled histogram. For a duration per route, observe a
// labeled histogram in the same middleware, beside RecordHTTP, and pass nil for
// RecordHTTP's histogram.
func ExampleRecordHTTP_routeDuration() {
	reqs := measure.NewLabeledCounter("http_requests_total", "HTTP requests by method, route and code.", measure.UnitCount, []string{"method", "route", "code"})
	byRoute := measure.NewLabeledHistogram("http_request_duration_seconds", "Request latency by route.", measure.UnitSeconds,
		[]string{"route"}, measure.WithBuckets([]float64{0.1, 1}))
	record := func(method, route string, code int, elapsed time.Duration) {
		measure.RecordHTTP(reqs, nil, elapsed, method, route, strconv.Itoa(code))
		byRoute.Observe(elapsed.Seconds(), route)
	}

	record("GET", "/api/items", 200, 40*time.Millisecond)
	record("GET", "/api/items", 500, 2*time.Second)

	r := measure.NewRegistry("")
	r.MustRegister(reqs, byRoute)
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP http_requests_total HTTP requests by method, route and code.
	// # TYPE http_requests_total counter
	// http_requests_total{code="200",method="GET",route="/api/items"} 1
	// http_requests_total{code="500",method="GET",route="/api/items"} 1
	// # HELP http_request_duration_seconds Request latency by route.
	// # TYPE http_request_duration_seconds histogram
	// http_request_duration_seconds_bucket{route="/api/items",le="0.1"} 1
	// http_request_duration_seconds_bucket{route="/api/items",le="1"} 1
	// http_request_duration_seconds_bucket{route="/api/items",le="+Inf"} 2
	// http_request_duration_seconds_sum{route="/api/items"} 2.04
	// http_request_duration_seconds_count{route="/api/items"} 2
}

// A build-info series carries the version as a label and the value 1, so a
// query can join it onto any other series of the app.
func ExampleInfo() {
	version := "v1.4.0" // in an app, set at build time with -ldflags "-X main.version=..."
	info := measure.NewInfo("build_info", "Build information, always 1.", []string{"version"})
	info.Set(version)

	r := measure.NewRegistry("")
	r.MustRegister(info)
	rec := httptest.NewRecorder()
	r.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	page, _, _ := strings.Cut(rec.Body.String(), "# HELP go_") // the runtime and process families follow
	fmt.Print(page)
	// Output:
	// # HELP build_info Build information, always 1.
	// # TYPE build_info gauge
	// build_info{version="v1.4.0"} 1
}

// A series only a chart reads is declared ExportChartdata: the page never
// serves it, and GatherOf reads it with the other declarations a chart
// draws. Only such a series may carry an unbounded label.
func ExampleRegistry_GatherOf() {
	turns := measure.NewLabeledCounter("turns_total", "Turns taken, by agent.", measure.UnitCount, []string{"agent"},
		measure.WithExport(measure.ExportChartdata), measure.WithUnbounded("agent"))
	r := measure.NewRegistry("myapp")
	r.MustRegister(turns)
	turns.Add(3, "reviewer")

	fams, err := r.GatherOf(context.Background(), turns)
	if err != nil {
		fmt.Println(err)
		return
	}
	s, _ := fams[0].Sample("reviewer")
	d := turns.Declaration()
	fmt.Println(fams[0].Name, d.Unit, d.Export, s.Value)
	// Output:
	// myapp_turns_total count chartdata 3
}
