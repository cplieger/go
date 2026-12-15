// Package envx reads typed configuration from environment variables.
//
// Every parsing getter takes a Key and a fallback and never fails on the
// environment's content: an unset or empty variable returns the fallback, and
// a malformed value returns it with one Warn through slog's default logger,
// naming the variable and the accepted form, never the value.
// A Key that is not a valid variable name panics on first use (see [Key]).
// [String] takes no fallback; compose one with cmp.Or.
//
// Require errors on a missing mandatory variable; Secret also reads a
// Docker-style KEY_FILE secret file, refuses a blank KEY_FILE and a secret
// with no visible character, names each failure with a sentinel and its fix
// and never the path, and returns a masked.Secret. OptionalSecret reads a
// secret that may be absent, and FileOnly reads KEY_FILE alone. A set KEY
// ignored for KEY_FILE logs one Warn naming both variables.
// BoolStrict, IntStrict and DurationStrict return (value, ok, error) and
// never log; their errors name the variable and the accepted form, never the
// value. A Source carries every getter and secret call over an injected
// environment and file opener. envx holds no state and starts no goroutines.
package envx
