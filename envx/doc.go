// Package envx reads typed configuration from environment variables.
//
// A [Key] names a variable: [K] takes a constant name and [KeyOf] a constant
// prefix and a short configuration name. Key says what a diagnostic can then
// name. [Bool], [Int] and [Duration] take a Key and a fallback and never fail
// on the environment's content: an unset, empty or whitespace-only variable
// returns the fallback, and a malformed value returns it with one
// Warn through slog's default logger, naming the variable and the accepted
// form, never the value. [String] takes no fallback; compose one with cmp.Or.
//
// Require errors on a missing variable. Secret also reads a KEY_FILE secret
// file and returns a masked.Secret, and OptionalSecret one that may be
// absent. Secret errors name the variable and the fix, never the path.
// FileOnly reads KEY_FILE alone.
// BoolStrict, IntStrict and DurationStrict return (value, ok, error) and
// never log; their errors name the variable and the accepted form, never the
// value. A Source carries every getter and secret call over an injected
// environment and file opener. envx holds no state and starts no goroutines.
package envx
