package envx

import (
	"io/fs"
	"os"
	"strconv"
	"time"
)

// Source reads environment variables and secret files through an injected
// environment, so a run(os.Args, os.LookupEnv) test seam keeps every getter
// and the secret calls, as envx.Source{Lookup: lookupenv}. The zero Source
// reads the process environment and the operating system's files, and every
// package-level function is its method. A panic in Lookup, Open, a method of
// the file or FileInfo they return, or an Is, As or Unwrap method of their errors
// is recovered and raised again as envx's own fixed text naming the
// callback, such as "envx: Source.Open panicked", so the payload, which can
// hold a value, is never printed; the crash output then lacks the callback's
// own stack. [ErrSecretFileUnreadable] says what envx keeps of those errors.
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
	// caller. A syscall.Errno is kept as its value and shown in the message,
	// and envx cannot tell a genuine one from a made-up one, so Open and its
	// file must return only reason codes the operating system gave, never one
	// derived from the path or the content.
	Open func(string) (fs.File, error)
}

// lookup is every Source method's one read path, so none skips key validation
// or the os.LookupEnv contract, whose ok false comes with an empty value
// (https://pkg.go.dev/os#LookupEnv): a secret call would otherwise read a
// KEY_FILE so reported as absent and fall through to KEY.
func (s Source) lookup(key Key) (v string, ok bool) {
	key.validate()
	if s.Lookup == nil {
		return os.LookupEnv(key.name)
	}
	guard("Source.Lookup", func() { v, ok = s.Lookup(key.name) })
	if !ok && v != "" {
		panic("envx: Source.Lookup answered " + key.name + " with a value and ok false; answer ok true for a present variable, as os.LookupEnv does")
	}
	return v, ok
}

// guard runs call, an app callback, and turns its panic into envx's own
// fixed one naming callback, raised once call's frame has unwound, so
// neither the payload nor a "[recovered]" chain holding it is printed.
func guard(callback string, call func()) {
	if panicked(call) {
		panic("envx: " + callback + " panicked")
	}
}

// panicked runs call and reports whether it panicked. returned is set only
// once call returns, so a panic(nil), which recover answers as nil under
// GODEBUG=panicnil=1, still counts; a runtime.Goexit in call runs the
// deferred recover and never returns here.
func panicked(call func()) bool {
	returned := false
	func() {
		defer func() { _ = recover() }()
		call()
		returned = true
	}()
	return !returned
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
	b, ok, err := s.parseEnv(key, parseBool)
	if err != nil {
		warnMalformed(key, boolForm, err)
		return fallback
	}
	if !ok {
		return fallback
	}
	return b
}

// Int is the package-level [Int] over s.
func (s Source) Int(key Key, fallback int) int {
	n, ok, err := s.parseEnv(key, strconv.Atoi)
	if err != nil {
		warnMalformed(key, intForm, err)
		return fallback
	}
	if !ok {
		return fallback
	}
	return n
}

// Duration is the package-level [Duration] over s.
func (s Source) Duration(key Key, fallback time.Duration) time.Duration {
	d, ok, err := s.parseEnv(key, time.ParseDuration)
	if err != nil {
		warnMalformed(key, durationForm, err)
		return fallback
	}
	if !ok {
		return fallback
	}
	return d
}

// BoolStrict is the package-level [BoolStrict] over s.
func (s Source) BoolStrict(key Key) (value, ok bool, err error) {
	b, ok, err := s.parseEnv(key, parseBool)
	if err != nil {
		return false, false, malformed(key, boolForm, err)
	}
	return b, ok, nil
}

// IntStrict is the package-level [IntStrict] over s.
func (s Source) IntStrict(key Key) (value int, ok bool, err error) {
	n, ok, err := s.parseEnv(key, strconv.Atoi)
	if err != nil {
		return 0, false, malformed(key, intForm, err)
	}
	return n, ok, nil
}

// DurationStrict is the package-level [DurationStrict] over s.
func (s Source) DurationStrict(key Key) (value time.Duration, ok bool, err error) {
	d, ok, err := s.parseEnv(key, time.ParseDuration)
	if err != nil {
		return 0, false, malformed(key, durationForm, err)
	}
	return d, ok, nil
}
