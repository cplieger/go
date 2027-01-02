// Package slogx is a standard structured-logging setup for log/slog.
//
// It is a thin helper around log/slog, not a logging framework and not a
// replacement handler:
//
//   - Setup installs slog's default logger the standard way: a leveled JSON
//     or text (logfmt) handler with UTC-normalized timestamps, returning the
//     *slog.LevelVar and the *FormatVar, so the level and the form can be set after
//     config is read or changed at runtime. NewHandler is the same without the SetDefault, for composition.
//     The handler writes the byte count in place of the server's bytes in
//     net/http's unsolicited-response line, which reaches the log package only.
//   - ParseLevel maps a LOG_LEVEL string to an slog.Level, adding the long-form
//     "warning" alias slog lacks and reporting whether the value was recognized.
//   - ParseFormat is its format sibling, mapping a log-format string ("json" or
//     "text") to a Format under the same trim/lower/ok contract. Without one it
//     is JSON.
//   - UTCTime is the exported ReplaceAttr that renders timestamps in UTC, for
//     consumers that build their own slog.HandlerOptions.
//   - PanicAttrs returns what a recovery logs about a recovered value: its Go
//     type and the stack from the caller outwards as Frames renders it, never
//     the value itself.
//   - Frames renders the calling goroutine's frames one "function file:line"
//     line each, with base file names, no argument words and no runtime frames.
//   - Reason returns the operating system's errno text from an error's tree,
//     never the error's own text, for a log line's reason.
//   - Limited logs a repeating line at most once per window for each key and
//     counts the rest, under a cap on how many keys it holds.
//
// The capture subpackage is the matching test-support recorder: a slog.Handler
// that records emitted log records so tests can assert on them.
//
// It does not own log-level environment-variable names, secret redaction,
// audit-event schemas or per-app attribute conventions, which stay in the
// consuming app. It carries no dependencies beyond the standard library.
package slogx
