# Upgrading

This page lists, newest first, what each breaking release of chartdata asks you to change. Do the edits of every release between your version and the new one, oldest first. To see the sections added between your tag and a newer one, run `git diff chartdata/<your tag>..chartdata/<new tag> -- chartdata/docs/migrating.md` in a clone of `cplieger/go`.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `chartdata: a sampled frame was refused, so its set event was not sent` | `chartdata.frame.refused` |
| `chartdata: a sampled track has more label sets or series than the sampler holds; new ones are dropped, or old baselines forgotten` | `chartdata.track.full` |

The cause of `chartdata.frame.refused` stands in the field `error` now. It was `err`.

## chartdata builds on `measure/v3`

chartdata now builds on `measure/v3`. Its constructors, its `Sampler` and its reading functions take `measure/v3` declarations and a `measure/v3` registry, so your service moves both modules in one change. Frames, events and the wire do not change.

1. Make `measure`'s own edits first: follow the [measure upgrade guide](../../measure/docs/migrating.md) to move every import to `github.com/cplieger/go/measure/v3` and give each collect function its `error` return.
2. Run `go get github.com/cplieger/go/chartdata/v2@v2.0.0-dev.7` and `go mod tidy`. Your chartdata imports keep their path.

The compiler reports every place your code still passes a `measure/v2` declaration or registry to chartdata.

## chartdata moves to `/v2`, types its instant fields as `UnixMilli` and renames `contract/frame.ts`

v2 types the six fields that hold an instant as an integer, so a wiregen run can prove each one fits a JavaScript number. The wire, the generated TypeScript types and the constructors' arguments do not change, so a page decoding frames needs no edit. A tool that resolves chartdata by its Go module path, such as a script vendoring the contract through the Go module proxy, names `github.com/cplieger/go/chartdata/v2` from v2 on. A copy of `contract/` finds those types in `contract/types.gen.ts`, where v1 shipped them as `contract/frame.ts`, so its imports name the new file. A Go caller makes these edits:

1. Change every import of `github.com/cplieger/go/chartdata` to `github.com/cplieger/go/chartdata/v2`, then run `go get github.com/cplieger/go/chartdata/v2@latest` and `go mod tidy`.
2. Read and set these fields as `chartdata.UnixMilli`, where they were `int64`:
   - `FrameEvent.At`, now `*UnixMilli`;
   - `SeriesFrame.Resets`, `BinsFrame.Resets`, `FrameTimes.At` and `StatesFrame.At`, now `[]UnixMilli`;
   - `CalendarFrame.Start`, now `UnixMilli`.

   Convert where your code meets an `int64`: `chartdata.UnixMilli(t.UnixMilli())` to set one, `int64(f.Start)` or `time.UnixMilli(int64(f.Start))` to read one. The compiler reports every statically typed mismatch. Code that reads one of these fields through a type assertion, a type switch or reflection still compiles, so check it for `chartdata.UnixMilli` where it looked for `int64`. A caller that only builds frames and events with the constructors, `WithResets` and `ResetAt` passes `time.Time` as before and needs no edit here.

A `UnixMilli`'s range is ±(2^53−1), about 285,000 years either side of 1970. A decoder generated from `WireTypes` refuses an instant past it, and the constructors do not check it.
