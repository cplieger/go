# Upgrading

This page lists, newest first, what each breaking release of chartdata asks you to change. Do the edits of every release between your version and the new one, oldest first.

## Moving from v1 to v2

v2 types the six fields that hold an instant as an integer, so a wiregen run can prove each one fits a JavaScript number. The wire, the generated TypeScript types and the constructors' arguments do not change, so a page or chart library needs no edit. A Go caller makes these edits:

1. Change every import of `github.com/cplieger/go/chartdata` to `github.com/cplieger/go/chartdata/v2`, then run `go get github.com/cplieger/go/chartdata/v2@latest` and `go mod tidy`.
2. Read and set these fields as `chartdata.UnixMilli`, where they were `int64`:
   - `FrameEvent.At`, now `*UnixMilli`;
   - `SeriesFrame.Resets`, `BinsFrame.Resets`, `FrameTimes.At` and `StatesFrame.At`, now `[]UnixMilli`;
   - `CalendarFrame.Start`, now `UnixMilli`.

   Convert where your code meets an `int64`: `chartdata.UnixMilli(t.UnixMilli())` to set one, `int64(f.Start)` or `time.UnixMilli(int64(f.Start))` to read one. The compiler reports every site. A caller that only builds frames and events with the constructors, `WithResets` and `ResetAt` passes `time.Time` as before and needs no edit here.

A `UnixMilli` holds ±(2^53−1) at most, about 285,000 years either side of 1970. A decoder generated from `WireTypes` refuses an instant past that bound, and the constructors do not check it.
