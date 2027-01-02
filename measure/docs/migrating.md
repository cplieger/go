# Upgrading

This page lists, newest first, each change of measure that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff measure/<old tag>..measure/<new tag> -- measure/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## The counter of ERROR lines registers in every registry

`NewErrorsLogged` returns an `*ErrorsLogged`, where it was a `*LabeledCounter`. `Inc` and `MustRegister` are called as before.

1. If you keep the counter in a variable or a field of the type `*measure.LabeledCounter`, write `*measure.ErrorsLogged`.
2. If you made a counter for each registry, make one for the process, and register it in each.
3. If a test reads it with `GatherOf`, let it use `Gather`.
4. Remove calls of `Add`, `Delete`, `Reset` and `Declaration` on it. `Inc` alone is left, and `other` is on the page at 0 by itself.

## measure builds for Linux only

measure supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## Log messages use event names, and fields and failure reporting change

Every line measure logs has a new message, the event name listed in [Log events](how-it-works.md#log-events). Make these edits:

1. Update a log query, alert, test or doc that matches an old message to match its event.

   | Old message | Event |
   | --- | --- |
   | `measure: collector problem`, with `count` | `measure.collector.problem_found` |
   | `measure: collector problem cleared`, after a `count` warning | `measure.collector.problem_cleared` |
   | `measure: collector problem`, with `cause` | `measure.collector.read_failed`, with `error_type` |
   | `measure: collector problem cleared`, after a `cause` warning | `measure.collector.read_recovered` |
   | `measure: record dropped, metric carries a construction error` | `measure.metric.record_dropped` |
   | `measure: label value contained invalid UTF-8; sanitized with U+FFFD` | `measure.label_value.sanitized` |
   | `measure: labeled metric series count crossed threshold; possible label-cardinality explosion` | `measure.series.threshold_reached` |
   | `measure: help text contained invalid UTF-8; sanitized with U+FFFD` | `measure.help.sanitized` |
   | `process metric collection partially failed; some process_* metrics will be omitted` | `measure.process.collection_degraded` |
   | `process metric collection recovered; process_* metrics restored` | `measure.process.collection_recovered` |
   | `measure: opening <dir> failed`, `measure: reading <dir> entries failed` and `measure: reading <path> failed` | `measure.process.read_failed` |
   | `measure: writing prometheus exposition failed` | `measure.exposition.write_failed` |

2. Update a query that reads a changed field. `measure.collector.read_failed` and `measure.collector.read_recovered` carry no `problem` or `family_index`, and `measure.collector.read_failed` carries the error's class as `error_type` in place of `cause`. The three recovery and cleared events add `duration`. Each `error_type` is `not_exist`, `permission`, `deadline`, `canceled` or `other`, so a collector failure that `cause` called `other` can now read any of the first three. The two Debug events carry `error_type` in place of `error`, and `measure.process.read_failed` carries the file as `path` and the step as `op`.
3. Update a query or alert that counts `measure.collector.read_failed` lines as failures. A failure that stands logs the event again each time its error's class changes, such as from `deadline` to `other`.

## Collect functions return an error in measure/v3

These changes ship first in `measure/v3.0.0-dev.1`. A collect function now returns an error, and a failed read is said only by returning it. So a collector can no longer forget to keep its last good series. The registry also lists its declarations.

1. Change every import of `github.com/cplieger/go/measure/v2` to `github.com/cplieger/go/measure/v3`, and the `require` line in your `go.mod` to `github.com/cplieger/go/measure/v3 v3.0.0-dev.1`.
2. Give every function you pass to `NewCollector` the signature `func(ctx context.Context, e *measure.Emitter) error`, and end it with `return nil`. A run that returns nil serves what it emitted, as a run that did not call `Keep` did before.
3. Replace each `e.Keep(err)` with `return err`. A run that returns an error serves the collector's last successful run again, or nothing before its first, exactly as `Keep` did. `Emitter.Keep` is gone.
4. Where a collect function's read can fail and it emitted nothing or a partial run on that error, decide which you mean. Return the error to keep serving the last good run, which keeps a firing alert from resolving on a read that told it nothing. When a series that reports the failure itself is what your alerts read, return nil after emitting it. An example is an `up` gauge at 0.
5. The failed-read warning's `cause` attribute is `deadline`, `canceled` or `other`. The `none` class is gone, since a nil error is a successful run.
6. New: `Registry.Declarations()` returns every registered declaration in registration order, each with its registered name and label names, whether or not it has a series yet. It needs no change on your side.

## Declaration errors use `DeclarationError`, and warnings omit declaration text

These changes ship first in `measure/v2.2.0-dev.1`, the next dev tag above the highest stable tag, `measure/v2.1.0`.

1. Every refused declaration returns the new type `*measure.DeclarationError`, carrying the exported field `Problem` and the accessors `Metric()` and `Value()`. That is every refusal `docs/declarations.md` lists, plus these:
   - An invalid metric or label name, a reserved prefix or a duplicate label.
   - An empty, invalid or duplicate state.
   - An invalid registry prefix.
   - A bad histogram bucket bound, the reserved `le` label or more than 8 labels.
   - A family-name collision, or a desc declared twice or owned elsewhere.
   - `GatherOf` on an unregistered declaration.

   Its message is `measure: <problem>` and names neither the metric nor the value. Neither does any default rendering of the error, because both operands sit in unexported fields. Reach them with `errors.As` and then the accessors. `MustRegister` panics with the same value. Update a test that matches the old message text.
2. The label-sanitisation warning carries `label_index`, the repaired value's position in the declared label list. It replaces `metric` and `value`, which held the metric's name and the repaired value. No warning carries a metric name, a label name or a help string: all three are declaration text.
3. The help-sanitisation warning carries no attribute.
4. The `Emitter.Keep` warning carries `cause`, the cause's class, in place of `error`, which held the cause itself. The class is `deadline`, `canceled`, `other` or `none`, and the cause's text is never logged.
5. The dropped-record warning carries `problem`, the refusal's fixed text, in place of `metric` and `error`.
6. The cardinality warning carries `series` alone.
7. A collector problem is logged with `family_index`, the family's position in the collector's declaration order, in place of `family`. A problem no declared family owns, a sample emitted for a desc the collector does not declare, carries no position. The error `Gather` and `GatherOf` return reports a family the same way, as in `measure: collector family 2: 3 sample(s) dropped for <problem>`. It names the family by position in the descs you passed to `NewCollector`, no longer by registered name. A problem no declared family owns shows `an undeclared family` in place of a position.

   Update a test that matches a quoted family name.
8. No warning truncates a value any more. The 256-byte cap on a repaired label value or help string in a warning is gone, because no warning carries either. As before, measure requires nothing outside the standard library.
