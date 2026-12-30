# Upgrading

This page lists, newest first, each change of health that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff health/<old tag>..health/<new tag> -- health/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## The probe gives up before Docker does

`probe.DefaultTimeout` is 5 seconds, the same as the `--timeout=5s` of a usual `HEALTHCHECK`. So Docker often stopped the check first, and its reason was never written. `probe.Budget` is 4 seconds, and the `probe` binary takes it without a `-timeout`.

1. Pass `probe.Budget` to `probe.Check`, `probe.CheckSetting` or `probe.Run` in place of `probe.DefaultTimeout`.
2. If your app needs more than four seconds for its own health check, pass a longer time, and give Docker a `--timeout` that is longer still. For the binary set `-timeout`.

## health builds for Linux only

health supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## Status lines of overlapping calls can arrive out of order

A `Status` now releases its lock before it sends `health state changed` messages and marker diagnostics to the logger. The verdict is available before logging starts, and other calls can still update the verdict and the marker. Calls that share a log handler can wait for one another's writes. When two calls overlap, their lines can reach the log in either order. Where an alert or a script takes the newest `health state changed` line by arrival as the current verdict, make these edits:

1. For the current verdict, query `/healthz` served by `CheckHandler` over the Status. Do not read it from the marker file: in degraded mode, or after a failed removal, the marker reads healthy while the verdict is not.
2. For the history of changes, use a handler that writes each record's own time, as `slog.NewJSONHandler` and `slog.NewTextHandler` do in `time`. The default logger before `slog.SetDefault` stamps a line when it writes it, so its times follow arrival.
3. Have your log pipeline keep that `time` as the entry's timestamp, and order the lines by it. Two lines can carry the same time, and a wall clock that steps back can reverse two, so treat a tie or a reversal as unordered.

## `Fresh` returns its own `Signal` type

`Status.Fresh` returns a `Signal` of an unexported type, no longer a `SignalFunc`, so `CheckHandler` can read a Status and its `Fresh` from one verdict. Calling `Healthy` on it, or listing it in a `Check`, works as before. Make this edit:

1. Where your code asserts `st.Fresh(d).(health.SignalFunc)`, keep the `Signal` instead, or wrap its method where a function value is needed: `health.SignalFunc(st.Fresh(d).Healthy)`.

## Every condition id follows one grammar

`Codes.Check` now refuses an id outside 1 to 128 bytes of `[a-z0-9._:-]` on every code with a subject. It used to hold only `data_reach_wide` to that grammar. `Codes.Series` emits such an id as `INVALID` and logs `health.series.invalid_id` at WARN once per call for each code that has one. `health.ValidID` is new. Make these edits:

1. Run your derive tests. Where `Check` now refuses an id, change the id your code derives to a fixed name in the grammar, such as a lowercase slug, and update any alert or dashboard that matches the old id.
2. Where a setting names the ids your conditions carry, check each one with `health.ValidID` where the setting is read, and refuse the setting with its fix named. Your derive tests never see the ids an operator configures, so `Check` alone does not catch them.

## Loops.Add words its refusals anew, beside AddAll

`Add` is now `AddAll` of one spec, so its refusals read as `AddAll`'s. A test or a match that reads the old text no longer matches. Update each to the new text:

- `health: Add with a loop id outside a-z, 0-9 and _` becomes `health: loop id "<id>" outside a-z, 0-9 and _`.
- `health: Add <id> with a lease whose Duration is not positive` becomes `health: loop <id> with a lease whose Duration is not positive`.
- `health: Add <id> with a lease no longer than its Interval` becomes `health: loop <id> with a lease no longer than its Interval`.
- `health: Add <id> after Run began` becomes `health: a loop registered after Run began`. It names no loop, because it refuses the whole batch.
- `health: Add <id> twice` becomes `health: loop <id> registered twice`.

## Marker and probe lines drop paths, and the probe refuses other origins, 1xx and bad URLs

These changes ship first in `health/v2.1.0-dev.1`, the next dev tag above the highest stable tag, `health/v2.0.0`.

1. The probe's unreadable-marker line is now `unhealthy: marker stat failed: <reason>`, with the operating system's reason and no path. Update a monitor that matches the old text.
2. The marker's warning and information lines no longer carry `path`, `dir` or `error`. A line that reports a failure carries `reason`, with `effect` and `hint` unchanged. The two recovery lines carry what recovered instead: `health marker writable again, leaving degraded mode` carries `duration`, and `health marker write recovered` carries `healthy` and `duration`. Update a log query on those attributes.
3. A marker path that is not a regular file, such as a FIFO a reader holds open, now logs `reason="not a regular file"` instead of an empty reason.
4. `MarkerPath`'s panic on an invalid name is fixed text and no longer quotes the argument. Update a test that matches the old text.
5. The probe's stale-marker line is now `unhealthy: marker stale: <age> old`, with the marker's age alone. The deadline is the `WithMaxAge` you armed, so the line no longer repeats it. Update a monitor that matches the old text.
6. A `probe.Check` failure line, which the `probe` binary and `probe.Run` write too, is now `unhealthy: URL <n>: <reason>`. It holds the URL's position counted from 1 and a fixed reason. It used to be `unhealthy: probe <url>: <error>`. Update a monitor that matches the old text, and read the URL from your healthcheck command.
7. `probe.LocalURL`'s errors are fixed text that wraps no cause, so `errors.As` into `*net.AddrError` or `*url.Error` no longer matches. Report the returned text instead.
8. On a native build, a redirect to another scheme, host or port now fails with `redirected to another origin`, where it used to be followed. This includes a redirect from HTTP to HTTPS on the same host. Probe the final URL directly.
9. On a native build, an informational (`1xx`) response now fails with `answered an informational status code`, where it used to be skipped. Serve the health route without Early Hints or a protocol switch.
10. A target that is not an absolute `http` or `https` URL with a host now reads `the URL is not valid`, reported before any request. Update a monitor that matches the old error text.
