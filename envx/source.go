package envx

import (
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"time"
)

// Source reads environment variables and secret files through an injected
// environment, so a run(os.Args, os.LookupEnv) test seam keeps every getter
// and the secret calls, as envx.Source{Lookup: lookupenv}. The zero Source
// reads the process environment and the operating system's files, and every
// package-level function is its method. A panic in Lookup, Open or the file
// Open returns propagates, as does one in an Is or Unwrap method of their
// errors, such as a nil *fs.PathError's; [ErrSecretFileUnreadable] says what
// envx keeps of those errors.
type Source struct {
	// Lookup returns the named variable's value and whether it is present, as
	// os.LookupEnv does; a value with ok false panics. nil means os.LookupEnv.
	// A secret call reads KEY and KEY_FILE once each before it decides, so
	// Lookup answers from one stable environment for the call, as the process
	// does unless the app calls os.Setenv meanwhile. A map fits as
	// func(k string) (string, bool) { v, ok := m[k]; return v, ok }.
	Lookup func(string) (string, bool)
	// Open opens the file KEY_FILE names, once the path has passed
	// SecretFilePath's checks, and returns a file or an error, as fs.FS.Open
	// does. nil opens it read-only without blocking on a FIFO. Of an error
	// from Open or the file, envx keeps only what ErrSecretFileUnreadable
	// lists, so no path or file byte in its text, fields or type reaches the
	// caller. A syscall.Errno is kept as its value, so Open must return only
	// genuine reason codes, never one derived from the path or the content.
	Open func(string) (fs.File, error)
}

// lookup is every Source method's one read path, so none skips key validation
// or the os.LookupEnv contract, whose ok false comes with an empty value
// (https://pkg.go.dev/os#LookupEnv): a secret call would otherwise read a
// KEY_FILE so reported as absent and fall through to KEY.
func (s Source) lookup(key Key) (string, bool) {
	key.validate()
	if s.Lookup == nil {
		return os.LookupEnv(string(key))
	}
	v, ok := s.Lookup(string(key))
	if !ok && v != "" {
		panic("envx: Source.Lookup answered " + string(key) + " with a value and ok false; answer ok true for a present variable, as os.LookupEnv does")
	}
	return v, ok
}

// getenv is lookup without presence, for the getters where empty is unset.
func (s Source) getenv(key Key) string {
	v, _ := s.lookup(key)
	return v
}

// String is the package-level [String] over s.
func (s Source) String(key Key) string {
	return s.getenv(key)
}

// Require is the package-level [Require] over s.
func (s Source) Require(key Key) (string, error) {
	v := s.getenv(key)
	if v == "" {
		return "", &MissingError{Key: key}
	}
	return v, nil
}

// Bool is the package-level [Bool] over s.
func (s Source) Bool(key Key, fallback bool) bool {
	b, raw, ok, err := s.parseEnv(key, parseBool)
	if err != nil {
		warnMalformed(key, raw, "boolean", fallback)
		return fallback
	}
	if !ok {
		return fallback
	}
	return b
}

// Int is the package-level [Int] over s.
func (s Source) Int(key Key, fallback int) int {
	n, raw, ok, err := s.parseEnv(key, strconv.Atoi)
	if err != nil {
		warnMalformed(key, raw, "integer", fallback)
		return fallback
	}
	if !ok {
		return fallback
	}
	return n
}

// Duration is the package-level [Duration] over s.
func (s Source) Duration(key Key, fallback time.Duration) time.Duration {
	d, raw, ok, err := s.parseEnv(key, time.ParseDuration)
	if err != nil {
		warnMalformed(key, raw, "duration", fallback)
		return fallback
	}
	if !ok {
		return fallback
	}
	return d
}

// BoolStrict is the package-level [BoolStrict] over s.
func (s Source) BoolStrict(key Key) (value, ok bool, err error) {
	b, _, ok, err := s.parseEnv(key, parseBool)
	if err != nil {
		return false, false, fmt.Errorf("environment variable %s: %w", key, err)
	}
	return b, ok, nil
}

// IntStrict is the package-level [IntStrict] over s.
func (s Source) IntStrict(key Key) (value int, ok bool, err error) {
	n, raw, ok, err := s.parseEnv(key, strconv.Atoi)
	if err != nil {
		return 0, false, &ParseError{Key: key, Value: raw, Err: err}
	}
	return n, ok, nil
}

// DurationStrict is the package-level [DurationStrict] over s.
func (s Source) DurationStrict(key Key) (value time.Duration, ok bool, err error) {
	d, raw, ok, err := s.parseEnv(key, time.ParseDuration)
	if err != nil {
		return 0, false, &ParseError{Key: key, Value: raw, Err: err}
	}
	return d, ok, nil
}
