package envx

import (
	"errors"
	"log/slog"
	"strings"
	"time"
)

// String returns the value of the environment variable key, empty when it is
// unset or empty; use os.LookupEnv to tell those apart. It does not trim, so a
// whitespace-only value counts as set.
//
// String takes no fallback because a (key, fallback) pair of strings can be
// transposed silently. Compose the default with [cmp.Or]:
//
//	addr := cmp.Or(envx.String(listenKey), ":8080")
func String(key Key) string {
	return Source{}.String(key)
}

// Bool returns the boolean value of the environment variable key, or fallback
// when it is unset, empty or whitespace only. It accepts true/1/yes/on and
// false/0/no/off, case-insensitive, with surrounding whitespace ignored. Any
// other value logs one Warn through slog's default logger, naming the key and
// the accepted spellings but never the value or the fallback, and returns
// fallback.
func Bool(key Key, fallback bool) bool {
	return Source{}.Bool(key, fallback)
}

// Int returns the integer value of the environment variable key, or fallback
// when the variable is unset, empty or whitespace only. A set-but-unparseable
// value logs one Warn through slog's default logger, never carrying the
// value, and returns fallback.
func Int(key Key, fallback int) int {
	return Source{}.Int(key, fallback)
}

// Duration returns the value of the environment variable key, trimmed and
// parsed with time.ParseDuration ("30s", "6h", "1h30m"), or fallback when it
// is unset, empty or whitespace only. The only accepted unitless spellings
// are "0", "+0" and "-0", so a bare "30" is malformed. A malformed value logs
// one Warn through slog's default logger, never carrying the value, and
// returns fallback.
func Duration(key Key, fallback time.Duration) time.Duration {
	return Source{}.Duration(key, fallback)
}

// parseEnv is the one trim-and-parse core of every parsing getter, tolerant and
// strict, package-level and on Source, so their rules cannot drift. Empty after
// trimming is unset (ok false, no error).
func (s Source) parseEnv[T any](key Key, parse func(string) (T, error)) (value T, ok bool, err error) {
	raw := strings.TrimSpace(s.getenv(key))
	if raw == "" {
		return value, false, nil
	}
	v, err := parse(raw)
	if err != nil {
		return value, false, err
	}
	return v, true, nil
}

// errNotBool is parseBool's refusal; callers render boolForm instead.
var errNotBool = errors.New("not a boolean")

// parseBool decides the boolean spelling of an already-trimmed value.
func parseBool(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	default:
		return false, errNotBool
	}
}

// warnMalformed logs key's malformed value of form f by its key and the
// reason in fixed words, never the value, which may be a secret wired to the
// wrong key, nor the fallback, which the app may have built from data; the
// operator reads the variable where it is set, and the app's docs give the
// default.
func warnMalformed(key Key, f form, err error) {
	slog.Warn("envx.value.malformed", "key", key.name, "reason", f.reason(err))
}
