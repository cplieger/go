# Declarations

This page is for a Go developer declaring the series a service exports. It covers what every declaration states, the units and kinds, where a series is served and which labels may be unbounded. It then covers a label's declared values, seeding, taking a series off the page, what registration refuses, and how other code reads a declaration.

Declare each series once, at startup, in the package that records it, and register it into the service's one registry. Series with no chart and charts with no `/metrics` series are both normal.

## What a declaration states

| Part | Where it comes from |
| --- | --- |
| Name and HELP text | The constructor's first two arguments. The registry prefixes the name. |
| Unit | The constructor's third argument, from the closed list below. A state set and an info series are always `UnitNone`. |
| Kind | The constructor: a counter, gauge, histogram, state set or info series. |
| Labels | The label names, in order. A collector family takes any number. An instrument takes at most 8. |
| Source | An instrument is recorded by your code. A collector's `Desc` is read by the collector's function at each scrape and each `GatherOf`. |
| Export | `WithExport`, which defaults to `ExportMetric`. |
| Unbounded labels | `WithUnbounded`, for a series only charts read. |
| Declared values | `WithValues`, for a label whose values your code fixes. |
| Seeds | `WithSeed`, for a labeled instrument. A labeled histogram also takes `Seed` at run time. |

`Declaration()` returns all of it as a `Declaration` value, whose slices and map are copies. Its `Values` maps each declared label to its list, in the order given, and is nil when no label declares one. Its `Name` is the registered name, prefix included, once the declaration is registered.

## Units

A unit is one of `UnitSeconds`, `UnitBytes`, `UnitRatio` (a share from 0 to 1), `UnitCount` and `UnitNone`. Values are in the base unit: seconds, never milliseconds.

- A counter of events is `UnitCount`, and so is a gauge of a count, such as `jobs_queued`, whose name carries no suffix.
- A rate has no unit of its own. A chart derives it from a `UnitCount` counter and its time axis.
- A 0/1 condition gauge, a state set and an info series are `UnitNone`.
- A value in a unit the list does not hold is `UnitNone`. An example is a name ending in `_milliseconds` or `_kbps` that was released before this rule. A chart draws it as a plain number.

## Kinds

| Kind | Instrument | Collector family | On the page |
| --- | --- | --- | --- |
| Counter | `NewCounter`, `NewLabeledCounter` | `NewCounterDesc` | `counter` |
| Gauge | `NewGauge`, `NewLabeledGauge` | `NewGaugeDesc` | `gauge` |
| Histogram | `NewHistogram`, `NewLabeledHistogram` | `NewHistogramDesc` | `histogram` |
| State set | `NewStateSet` | `NewStateSetDesc` | `gauge` |
| Info | `NewInfo` | `NewInfoDesc` | `gauge` |

Text format 0.0.4 has no type for a state set or an info series. So both render as gauges, with the same lines a gauge set by hand writes.

A state set's last label is its state label, whose values are the states you declare. Each combination of the labels before it is one state set, such as one per provider for a `provider_health{provider,health}` family. `Set(state, labels...)` makes one state current: a scrape sees the old state or the new one at 1, never both and never neither. A state set with only the state label starts with every state at 0. A collector emits a state set with `Emitter.EmitState`.

An info series holds one label set at 1. `Set(labels...)` replaces it and `Delete()` takes it off the page. A collector emits an info family with `Emit(d, 1, labels...)`.

## Where a series is served

| Export | `/metrics` | `Gather` and `GatherOf` |
| --- | --- | --- |
| `ExportMetric`, the default | yes | yes |
| `ExportChartdata` | no | yes |
| `ExportBoth` | yes | yes |

`ExportChartdata` is for a series only charts read, through the `chartdata` module. Its name is still reserved in the registry, so it cannot collide with a series on the page.

A series that only charts built from your own data draw, such as runs counted in your store, needs no instrument and no collector. Declare it as a `Desc` with `ExportChartdata` and register the `Desc` on its own. It reserves its name and serves nothing. `Gather` and `GatherOf` list it with no samples, and you pass it to the `chartdata` constructors that build its frames. Registration refuses such a `Desc` with any other export, and one a collector holds.

```go
var runs = measure.NewCounterDesc("runs_total", "Runs by result and host.", measure.UnitCount,
	[]string{"result", "host"}, measure.WithExport(measure.ExportChartdata))

reg.MustRegister(runs)
```

## Labels

Every label is bounded unless you declare it unbounded. A bounded label's values come from a fixed list in the code (`op`, `reason`), from the service's configuration (hosts, profiles), or from the process (`version`).

`WithValues(label, values...)` declares the list of a label whose values your own code fixes, such as a `result` that is `ok` or `failed`. Give it once per label. `""` is a value like any other. Map a raw value onto the list before you record it. Leave a label undeclared when its values come from the configuration, from the process or from a set another module owns.

On an instrument, a record, `Seed` or `Delete` with a value outside the list panics, as a wrong number of label values does. A collector drops such a sample, and `Gather` reports the drop. The value is compared as written, before invalid UTF-8 is repaired, so a list holds only valid UTF-8. Any other label takes any value, except a state set's state label, which takes only its states.

`WithUnbounded(labels...)` declares labels whose values no part of the program bounds, such as an agent's or a thread's name. Only an `ExportChartdata` declaration may carry one. Prometheus keeps every label set as its own series, so an unbounded label on `/metrics` grows its storage without end.

On every labeled family, reaching 1,000 series logs one warning carrying the series count, whatever its labels.

## Seeding

A labeled counter has no series until its first record, so an `increase()` rule cannot tell "no failures" from "no series". Seed the label sets known at start at 0:

```go
failures := measure.NewLabeledCounter("sync_failures_total", "Sync failures by source.", measure.UnitCount,
	[]string{"source"}, measure.WithSeed([]string{"plex"}, []string{"sonarr"}))
```

- Seed values from the configuration or from an enum, when the instrument is built.
- A value may appear while the program runs, such as a source the operator adds. The code that adds it records it, or it is recorded with its first real value. A counter takes `Add(0, ...)`, a gauge or a state set `Set`, and a labeled histogram `Seed(...)`, which serves every bucket, `_sum` and `_count` at 0. `Seed` on a label set that already has a series changes nothing. The code that removes the value calls `Delete`.
- A seeded label set is a series like any other: it counts toward the 1,000-series warning. A histogram with a construction error, such as more than 8 labels, seeds nothing, and registration refuses it.
- Leave the HTTP request counter unseeded: its route and status pairs are not known in advance. A rule that must see a single request also counts the series new in its window.
- A state set's seeds leave out the state label and start every state at 0.
- A collector's families are never seeded. They serve what the function reads at each scrape, so a series absent by design stays absent for `absent()` and `unless`.
- A counter, gauge, histogram or state set whose labels all declare their values with `WithValues` seeds every combination of the lists at 0. It takes no `WithSeed`.
- When only some labels declare their values, each `WithSeed` set holds the values of the other labels, in declared label order. Then measure crosses it with every combination of the lists. Without `WithSeed`, it seeds nothing.
- On a state set, both rules above cover the labels before its state label, and every state starts at 0. A state set with only its state label declares no list, and `WithSeed` adds nothing.

`WithSeed` works on `NewLabeledCounter`, `NewLabeledGauge`, `NewLabeledHistogram` and `NewStateSet`. `WithValues` works on the same four, on the labels before a state set's state label. It also works on `NewInfo` and every collector `Desc`, neither of which it seeds.

### Declaring a label's values

A list your code fixes is often written as seed sets, one per value:

```go
runs := measure.NewLabeledCounter("sync_runs_total", "Sync runs by result.", measure.UnitCount,
	[]string{"result"}, measure.WithSeed([]string{"ok"}, []string{"failed"}))
```

Declare it with `WithValues` instead. The declaration seeds the same two series at 0, and `runs.Inc("skipped")` panics:

```go
runs := measure.NewLabeledCounter("sync_runs_total", "Sync runs by result.", measure.UnitCount,
	[]string{"result"}, measure.WithValues("result", "ok", "failed"))
```

When the other labels come from the configuration, seed their sets and declare the fixed label. Each configured server and database pair is seeded once for each result:

```go
var seeds [][]string
for _, srv := range cfg.Servers {
	for _, db := range srv.Databases {
		seeds = append(seeds, []string{srv.Name, db}) // server and db only
	}
}
backups := measure.NewLabeledCounter("backup_runs_total", "Backup runs by server, database and result.",
	measure.UnitCount, []string{"server", "db", "result"},
	measure.WithSeed(seeds...), measure.WithValues("result", "ok", "failed"))
```

## Taking a series off the page

`Delete(labels...)` removes one label set. A `LabeledGauge` with no labels holds at most one series. For a value that is unknown for a while, `Delete()` takes it off the page until the next `Set`.

Never `Reset` a family and then set its survivors again: a scrape between the two sees an empty family, and every alert on it resolves.

## What registration refuses

A constructor never panics on a bad declaration. It captures the error, and `Register` returns it. Every refusal of a declaration, which is every row of the table below, is a `*measure.DeclarationError`. Its message joins `measure:` and its fixed `Problem` with a space, naming neither the metric nor the operand. Read those with `errors.As` and the `Metric()` and `Value()` accessors.

Two refusals are about how a collector was built or registered rather than about a declaration. Those are ordinary errors carrying no operand:

- `NewCollector` called with a nil collect function, no descs or a nil desc.
- A collector or metric registered a second time.

Registration refuses only a declaration that contradicts itself or that cannot be served safely:

| Declaration | `Problem` |
| --- | --- |
| No unit, or a unit off the list | `metric declares no unit`, `metric declares a unit that is not seconds, bytes, ratio, count or none` |
| A name ending in `_seconds`, `_bytes` or `_ratio`, before any `_total`, with another unit | `metric name ends in a base-unit suffix that contradicts its declared unit` |
| A name ending in `_timestamp_seconds` with a unit other than seconds | `metric name ends in "_timestamp_seconds" but declares a unit other than seconds; a timestamp is in seconds` |
| `_total` on anything but a counter | `metric name ends in "_total" but declares a kind other than counter` |
| An unbounded label on a series served on `/metrics` | `metric declares an unbounded label and is served on /metrics; only an ExportChartdata series may carry an unbounded label` |
| An unbounded label the declaration does not have | `metric declares an unbounded label that is not one of its labels` |
| An export off the list | `metric declares an export that is not metric, chartdata or both` |
| `WithBuckets` on anything but a histogram instrument | `WithBuckets on a metric that is not a histogram instrument` |
| `WithSeed` on an unlabeled instrument, an info series or a collector family, or with the wrong number of values, which leaves out every label `WithValues` declares | `WithSeed on a metric that takes no seed`, `WithSeed gives 1 label values, want 2` |
| `WithSeed` on a counter, gauge, histogram or state set whose `WithValues` lists leave each seed set empty | `WithSeed on a metric whose labels all declare their values` |
| `WithValues` for a label the declaration does not have, as on every unlabeled instrument | `metric declares values for a label that is not one of its labels` |
| `WithValues` for a state set's state label | `metric declares values for its state label, whose values are its states` |
| `WithValues` twice for one label, with no values, with a repeated value or with a value that is not valid UTF-8 | `metric declares one label's values twice`, `metric declares a label with an empty list of values`, `metric declares a label value twice`, `metric declares a label value that is not valid UTF-8` |
| A label declared both `WithUnbounded` and `WithValues` | `metric declares a label both unbounded and with a list of values` |
| A state set with no labels, no states, an empty state, a repeated state or a state that is not valid UTF-8 | `has no state label`, `declares no states`, `declares an empty state`, `declares a state twice`, `not valid UTF-8` |

A name with no suffix contradicts nothing: `jobs_queued` may be `UnitCount`, and a counter may leave out `_total`. A gauge whose name ends in `_count` or `_info` is a valid Prometheus name and is accepted. Every series the cplieger apps export under measure v1 passes these rules, which a test checks on every release.

The checks of v1 stay:

- An invalid metric or label name.
- A reserved or repeated label name.
- More than 8 labels on an instrument.
- Bad histogram buckets.
- A name another family holds.

## Reading declarations

- `Declaration()` on any instrument or `Desc` returns its metadata. Each implements the sealed `Declared` interface.
- `Registry.Declarations()` returns every declaration the registry holds, in registration order, each with its registered name, whether or not it has a series yet. The Go and process families have no declaration and are not listed. The slices and maps are copies.
- `Registry.Gather(ctx)` reads every family, `ExportChartdata` ones included, and runs every collector.
- `Registry.GatherOf(ctx, decls...)` reads only the named declarations, one `Family` each in the order given. It runs each collector they need once, and no other, and reads no Go or process family. It refuses a declaration the registry does not hold.
- `Find(fams, name)` picks a family by name. `Family.Sample(labels...)` picks a series by its label values in declared order, so a test reads a value without parsing the page.

A collector's function must be safe to call concurrently: a scrape and a `GatherOf` can overlap.
