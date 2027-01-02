# measure

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/measure/v3.svg)](https://pkg.go.dev/github.com/cplieger/go/measure/v3) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=measure%2Fgo.mod)](https://github.com/cplieger/go/blob/main/measure/go.mod)

measure gives your Go service a Prometheus `/metrics` endpoint with counters, gauges, histograms, state sets and process metrics. It declares each series once, with its unit and where it is served, so the same declaration feeds the page and your charts. It supports Linux only.

It has no dependencies outside the standard library, because no warning it writes carries caller text to sanitize. It is licensed under Apache-2.0.

## Why use it

measure is built for Go services whose set of metrics is fixed when the program starts.

- Every declaration states its unit, kind and labels, and whether `/metrics`, your charts or both serve it. Registration refuses a declaration that contradicts itself, such as `_total` on a gauge or a `_seconds` name in bytes.
- Counters, gauges and histograms each have a labeled variant, plus a timer and a `RecordHTTP` hook for middleware. A state set moves its one current state atomically, and an info series holds one label set at 1.
- Seeds put the label sets known at start on the page at 0, so an `increase()` rule sees the first failure. A labeled histogram seeds a label set added at run time.
- A label whose values your code fixes, such as a `result`, declares its list. An instrument panics on a value outside the list, and a collector drops and reports one.
- A counter, gauge, histogram or state set whose labels all declare their lists seeds every combination at 0. A state set's states count as its state label's list. Otherwise measure crosses the lists with the `WithSeed` sets of the other labels, and seeds nothing without them. An info series and a collector's families are never seeded.
- A bad declaration never panics at construction. `Register` returns the error, and `MustRegister` panics at startup naming the metric.
- The handler writes valid Prometheus text format 0.0.4, with invalid UTF-8 replaced by U+FFFD.
- Every registry adds the Go and process metrics that client_golang's default collectors serve, under the same names, so stock Go dashboards work. The process ones Linux gives a program without cgo appear when their reads succeed.
- A labeled metric logs one warning when it reaches 1,000 series, so a runaway label shows in your logs.
- A collector serves values your code reads when Prometheus scrapes, from a store, a file or a device. It serves them as gauges, counters, histograms, state sets or info series with any number of labels. A collector whose own read fails serves its last successful samples again, so no alert resolves on a scrape that told it nothing.
- A count read from somewhere else says how that read went. Its read has one of six states, and one rule folds the reads of a scope's parts. Each scope gets one series pair, its state and the time of its last whole read.
- `Gather` reads a registry as structured values, so a test can check a metric without parsing the page. `GatherOf` reads only the declarations you name.
- Recording and scraping are safe from many goroutines at once.

Consider [prometheus/client_golang](https://github.com/prometheus/client_golang), the Prometheus project's Go client, if you need summary instruments, exemplars, native histograms or a third-party `prometheus.Collector`. Consider [VictoriaMetrics/metrics](https://github.com/VictoriaMetrics/metrics) if you push metrics to remote storage.

## Install

```sh
go get github.com/cplieger/go/measure/v3@latest
```

## Usage

```go
package main

import (
	"log"
	"net/http"

	"github.com/cplieger/go/measure/v3"
)

var (
	reg  = measure.NewRegistry("myapp")
	reqs = measure.NewLabeledCounter("http_requests_total", "Total HTTP requests", measure.UnitCount,
		[]string{"method", "route", "code"})
	dur = measure.NewHistogram("http_request_duration_seconds", "Request latency", measure.UnitSeconds)
)

func main() {
	reg.MustRegister(reqs, dur) // panics here, at startup, on a bad metric

	reqs.Inc("GET", "/api/widget", "200")
	dur.Observe(0.042)

	http.Handle("/metrics", reg.Handler())
	log.Fatal(http.ListenAndServe(":8080", nil))
}
```

The registry prefixes every name it registers, so Prometheus sees `myapp_http_requests_total` and `myapp_http_request_duration_seconds`. Pass `""` for no prefix. `Register` returns the error instead of panicking.

To time a code path for one label set, start a timer from a labeled histogram. `APIBuckets` suits slow calls that the default buckets, which stop at 1 second, would put in `+Inf`:

```go
var scan = measure.NewLabeledHistogram("scan_seconds", "Scan duration", measure.UnitSeconds, []string{"kind"},
	measure.WithBuckets(measure.APIBuckets()))

func fullScan() {
	t := scan.NewTimer("full")
	defer t.ObserveDuration()
	// ... the work being timed ...
}
```

To record HTTP requests, call `RecordHTTP` from middleware once the status is known. `RecordHTTP` takes the elapsed time and the label values only. So your middleware measures the time and captures the status code to pass as a label:

```go
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// methodLabel maps the client's method onto the nine standard ones, or
// "other", since r.Method is whatever the client sent.
func methodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return m
	}
	return "other"
}

func instrument(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		measure.RecordHTTP(reqs, dur, time.Since(start), methodLabel(r.Method), route, strconv.Itoa(sw.status))
	})
}
```

Label by the route you registered, never by the raw request path. Name the labels `method`, `route` and `code`, as client_golang's promhttp middleware (`InstrumentHandlerCounter`) names `method` and `code`. `r.Method` is whatever the client sent, so map it onto the standard methods first, as httpserver's `WithRecordRouteMetric` hook does. Each distinct label combination is a series kept until `Delete` or `Reset`. The [HTTP instrumentation](docs/how-it-works.md#http-instrumentation) section covers the adapter for [httpserver](https://github.com/cplieger/go/tree/main/httpserver)'s route hook.

To serve values read when Prometheus scrapes, declare their families and register a collector. Every scrape calls the function with the request's context:

```go
var depth = measure.NewGaugeDesc("queue_depth", "Items waiting in each queue", measure.UnitCount, []string{"queue"})

func init() {
	reg.MustRegister(measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		depths, err := store.QueueDepths(ctx)
		if err != nil {
			return err
		}
		for name, n := range depths {
			e.Emit(depth, float64(n), name)
		}
		return nil
	}, depth))
}
```

To say how the read behind a count went, keep a `Read` per scope and export it beside the count. A read cut short keeps the time of the last whole read. A connection's read folds its repositories', and a count folds the signals it needs:

```go
var signal = measure.NewReadDescs("signal", "Each signal's read", []string{"connection", "signal"})

read := measure.Whole(time.Now())                      // a whole read
read = read.Cut(measure.ReadPartial, "rate_limited")   // a later read stopped early: same time
conn := measure.FoldParts(repoReads...)                // the connection's read from its repositories'
ready := measure.FoldNeeds(pullsRead, checksRead)      // a count that needs both signals
e.EmitRead(signal, conn, "github", "checks")           // in a collector: <prefix>_signal_state and _complete_timestamp_seconds
```

To declare a series only your charts read, export it to `chartdata` alone. The page never serves it, and only such a series may carry a label with no bound, such as a user's name:

```go
var turns = measure.NewLabeledCounter("turns_total", "Turns taken, by agent", measure.UnitCount, []string{"agent"},
	measure.WithExport(measure.ExportChartdata), measure.WithUnbounded("agent"))
```

## Patterns

The [package reference](https://pkg.go.dev/github.com/cplieger/go/measure/v3) has a runnable example of each pattern but two, and `go test` keeps them true. Tests check the other two, serving `Handler` alone and taking a series with no labels off the page.

- Count the app's own ERROR lines by their names with `NewErrorsLogged`, so that one alert covers every line that anybody ever writes at ERROR:

  ```go
  errorsLogged := measure.NewErrorsLogged()
  reg.MustRegister(errorsLogged)
  slogx.Setup(slogx.Options{Errors: func(event string) { errorsLogged.Inc(event) }})
  ```

  It registers in every registry you make, and each serves the same counts. So make it once, also in an app that starts anew inside its process, as after a restore, or that serves a page of its own while its database does not open.

- Seed a labeled counter at 0. A labeled counter has no series until its first record, so an alert on `increase()` cannot tell no failures from no series. Pass the label sets known at startup, from your configuration or an enum, with `WithSeed`. Record a value added later with `Add(0, labels...)` where your code adds it.

  A labeled histogram's label set added later, such as a profile created in the UI, takes `Seed(labels...)`. That serves every bucket, `_sum` and `_count` at 0 until its first observation.

  The HTTP request counter is the exception. Its status codes are not known at startup, so it stays unseeded. `increase()` misses the request that creates each of its series. So a rule that must see a single request adds the series that appeared within the window, as in `increase(c[15m]) > 0 or (c unless c offset 15m) > 0`. A rule on sustained volume can ignore the miss.
- Declare a label's fixed list with `WithValues`, such as a `result` that is `ok` or `failed`. A state set's states count as its state label's list. On a counter, gauge, histogram or state set, measure crosses the lists with the `WithSeed` sets of the labels that declare no list. It seeds each combination at 0, so the configured hosts and the results need no loop that pairs them. Without those sets it seeds nothing, unless every label declares a list.

  A value outside the list panics on an instrument, and a collector drops and reports it. Map a raw value onto the list before recording it. Declare no list for a label whose values come from the configuration or from another module.
- Remove a series with `Delete`. Never `Reset` and then set the survivors again: a scrape between the two sees an empty family, and every alert on it resolves.
- Serve `Handler` alone. Its page already includes the Go and process metrics.
- Time each route beside `RecordHTTP`. `RecordHTTP` takes an unlabeled histogram, so observe a `LabeledHistogram` keyed by route in the same middleware, and pass nil as `RecordHTTP`'s histogram.
- Publish build information as `build_info`, an `Info` series with a `version` label. The registry prefix makes it `<prefix>_build_info{version="..."} 1`, which a query joins onto any other series of the app.
- Declare a 1-of-n state, such as a mode or a health, as a `StateSet`, so a scrape never sees two states at 1 or none.
- Export a count read elsewhere at its last whole read's value, beside its scope's `NewReadDescs` pair. Key alert rules on the state and the time, never on the count alone. Before the first whole read, emit no count: its state reads `unread` and its time 0.
- Return the error from a collector whose own read failed. The scrape then serves the last successful run's samples, so a firing alert never resolves on a read that told it nothing. A collector that reports its own failure as a series, such as an `up` gauge at 0, emits it and returns nil.

  A collector may read several sources in one run, such as one folder per database. It emits the sources it read, calls `EmitLast` for each source that failed, and returns nil. One failed source then keeps its last good value without freezing the rest.
- Take a value that is unknown for a while off the page with `Delete` on its label set. For a series with no labels, declare a `LabeledGauge` with no labels, whose `Delete()` removes it until the next `Set`.

## API

- Metrics: `NewCounter`, `NewGauge`, `NewHistogram`, their labeled variants `NewLabeledCounter`, `NewLabeledGauge` and `NewLabeledHistogram`, `NewStateSet` and `NewInfo`.
- Run-time seeding: `(*LabeledHistogram).Seed`, and a labeled counter seeds with `Add(0, labels...)`.
- Declarations: `Unit`, `Kind`, `Export` and `Source` with their constants, and the `Option` functions `WithExport`, `WithUnbounded`, `WithValues`, `WithSeed` and `WithBuckets`. Every instrument and `Desc` returns a `Declaration` through the sealed `Declared` interface. `Declaration.Values` holds each declared label's list.
- Buckets: `DefaultBuckets` and `APIBuckets`.
- The app's own log: `NewErrorsLogged`, an `ErrorsLogged`, the counter `errors_logged_total` with the label `event`.
- Timing and HTTP: `NewTimer`, `(*LabeledHistogram).NewTimer` and `RecordHTTP`.
- Errors: `DeclarationError`, whose `Metric()` and `Value()` accessors hand back the declaration a refusal names. Neither its message nor any rendering of the error prints them. The two operands sit in unexported fields, so `json.Marshal`, a nested slog record, `%#v` and a copy of the struct are safe by default.
- Registry: `NewRegistry` with its `WithLogger` option (`RegistryOption`), `Register`, `MustRegister`, `Handler` and the `Metric` interface, which only this package can implement. An `ExportChartdata` `Desc` registers on its own too, reserving its name for a series only charts draw.
- Collectors: `NewGaugeDesc`, `NewCounterDesc`, `NewHistogramDesc`, `NewStateSetDesc`, `NewInfoDesc`, `NewCollector`, `(*Emitter).Emit`, `(*Emitter).EmitHistogram`, `(*Emitter).EmitState` and `(*Emitter).EmitLast`.
- Read state: `ReadState` with `ReadComplete`, `ReadPartial`, `ReadBlind`, `ReadUnread`, `ReadUnsupported` and `ReadExcluded`, `(ReadState).Values`, `ReadStates`, `Read`, `Whole`, `(Read).Cut`, `(Read).Under`, `FoldParts`, `FoldNeeds`, `ReadDescs`, `NewReadDescs` and `(*Emitter).EmitRead`.
- Reading: `Declarations` lists every registered `Declaration`. `Gather` and `GatherOf` return `Family` values with their `Type`, `Sample`, `Label`, `HistogramValue`, `Bucket`, `SummaryValue` and `Quantile`. `Find` and `(*Family).Sample` pick a family and a series.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/measure/v3). Its examples are runnable, and `go test` keeps them true. [How measure works](docs/how-it-works.md) gives the bucket values, the record and delete methods and the limits of each type.

## Errors surface at registration

A constructor never panics on these:

- An invalid metric name.
- An invalid, reserved or duplicate label name.
- More than 8 labels on an instrument.
- Bad histogram buckets.
- A declaration that contradicts itself:
  - A unit off the list.
  - A unit suffix the unit disagrees with.
  - `_total` on anything but a counter.
  - A label declared unbounded on a series `/metrics` serves.

[Declarations](docs/declarations.md#what-registration-refuses) lists every refusal. It captures the error into the metric, and the error surfaces when you register it. `Register` returns it, and `MustRegister` panics on the first one. Use `MustRegister` for metrics declared at package level, where no caller can take an error.

`Register` also rejects a metric that is already registered, a nil metric and a name that collides with another metric or with a process metric. When `Register` refuses a metric because its name collides, the metric stays unattached, and you can still register it with a different registry. A metric with a construction error stays broken, so build a new one with valid arguments. Every `Register` call reports an invalid registry prefix.

A metric that carries a construction error records nothing and never reaches the output. Its first dropped record logs one warning. Four mistakes panic at the call that makes them. A record on a labeled metric with the wrong number of label values panics. So do a label value outside the label's `WithValues` list, a negative `Add` on a counter and a state the state set does not declare.

## Output follows the Prometheus text format

`Handler` serves Prometheus text exposition format 0.0.4, the plain-text format every Prometheus server can scrape.

- Label values escape only `\`, `"` and newline. HELP text escapes only `\` and newline.
- Invalid UTF-8 in HELP text, or in the value of a label whose values are not declared, is replaced with U+FFFD and never panics. On an instrument, a label value logs one warning per new series, and HELP text one warning per metric. A collector logs it once when it appears and once when it clears. A `WithValues` list and a state set's states hold only valid UTF-8. An invalid value of a label whose values are declared is outside them, so an instrument panics on it and a collector drops the sample.
- Every histogram has a `+Inf` bucket equal to its `_count`.
- A state set and an info series render as gauges, since the format has no type for either.
- Whole numbers render as bare integers such as `42`, and other values in the shortest form that reads back exactly. Non-finite values render as `+Inf`, `-Inf` and `NaN`.

Every registry serves the families client_golang's default Go and process collectors serve, by the same names and types. They are the `go_memstats_*` families, `go_gc_duration_seconds` (a summary of recent GC pauses), the GOGC, GOMEMLIMIT and GOMAXPROCS settings, `go_goroutines`, `go_threads` and `go_info`.

On Linux the registry adds CPU time, resident and virtual memory, file descriptors and network traffic from `/proc` when their reads succeed. Two families are measure's own: `process_gc_pause_seconds_total` and `process_uptime_seconds`. [Process metrics](docs/how-it-works.md#process-metrics) lists them all.

## Unsupported by design

measure leaves these out on purpose. The [non-goals](docs/non-goals.md) page gives the reason for each.

- A store of past values. measure keeps current values only, and Prometheus keeps their history.
- Alert rules and thresholds, which live in the app's own rule files.
- Downsampling.
- Summary instruments. Use a histogram. The one summary on the page is the Go runtime's `go_gc_duration_seconds`.
- OpenMetrics and protobuf exposition, and the content negotiation between formats.
- Exemplars and native histograms.
- Pushing metrics or remote write.
- Removing a metric from a registry after it is registered.
- Third-party collectors. A collector is a function you give `NewCollector`, and only this package's types can be registered. Reading a registry opens no way into it.
- Float counter instruments, gzip compression of the response and `Gauge.SetToCurrentTime`.

## Moving from v2

- Change every import of `github.com/cplieger/go/measure/v2` to `github.com/cplieger/go/measure/v3`.
- Give every collect function an `error` result and end it with `return nil`.
- Replace each `e.Keep(err)` with `return err`.

[Upgrading](docs/migrating.md#collect-functions-return-an-error-in-measurev3) gives the details.

## Moving from v1

The page an unchanged declaration serves is byte for byte v1's, which a test checks against v1's own page on every release. Make these changes, then the ones in "Moving from v2".

- Change every import of `github.com/cplieger/go/measure` to `github.com/cplieger/go/measure/v3`.
- Pass a unit after the HELP text of every constructor, including the collector's `NewXDesc` ones. Pass the one the name's suffix states, `measure.UnitCount` for a count, `measure.UnitNone` otherwise.
- Replace `measure.HistogramOption` with `measure.Option`.
- A gauge whose name ends in `_total` is refused, since Prometheus naming keeps `_total` for counters. Declare it a counter if it only rises, or give it a name without the suffix.
- Optionally, replace hand-written seeding loops with `WithSeed`, a `build_info` gauge with `NewInfo`, and a hand-written 1-of-n gauge with `NewStateSet`. Each serves the same lines.

## Documentation

- [How measure works](docs/how-it-works.md) covers each metric type, the registry, collectors and read state. It also covers reading a registry with `Gather` and `GatherOf`, label values, HTTP instrumentation, process metrics, the events measure logs and the output format.
- [Declarations](docs/declarations.md) covers units, kinds, export, unbounded labels, declared label values, seeding, taking a series off the page and every refusal.
- [Non-goals](docs/non-goals.md) lists what the library leaves out and why.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Credits

Three designs follow [prometheus/client_golang](https://github.com/prometheus/client_golang). A construction error is captured into the metric value, and `MustRegister` panics on the first registration error. The Go and process families take its default collectors' names and value mappings. No code is taken from it.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).

Third-party attributions are in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
