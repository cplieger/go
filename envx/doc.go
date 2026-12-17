// Package envx reads typed configuration from environment variables.
//
// A [Key] names a variable: [K] takes a constant name and [KeyOf] a constant
// prefix and a short configuration name, and Key says when errors, panics
// and logs then name only those. [Bool], [Int] and [Duration] take a Key and
// a fallback and never fail on the environment's content: an unset or empty
// variable returns the fallback, and a malformed value returns it with one
// Warn through slog's default logger, naming the variable and the accepted
// form, never the value. [String] takes no fallback; compose one with cmp.Or.
//
// Require errors on a missing variable; Secret also reads a KEY_FILE secret
// file and returns a masked.Secret, OptionalSecret one that may be absent;
// errors name a sentinel and the fix, never the path. FileOnly reads
// KEY_FILE alone and refuses a non-empty KEY.
// BoolStrict, IntStrict and DurationStrict return (value, ok, error) and
// never log; their errors name the variable and the accepted form, never the
// value. A Source carries every getter and secret call over an injected
// environment and file opener. envx holds no state and starts no goroutines.
package envx
