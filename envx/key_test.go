package envx

import (
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// wantKeyPanic is the exact message validate emits for a malformed key; the
// tests build it the same way so a wording change is a deliberate edit here,
// not an accident there.
func wantKeyPanic(k Key) string {
	return "envx: " + strconv.Quote(string(k)) + " is not an environment variable name"
}

// mustPanicWith asserts fn panics with exactly the wanted message. The exact
// match matters: the message IS the diagnostic contract, so it must name the
// offending string.
func mustPanicWith(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Errorf("no panic, want one with %q", want)
			return
		}
		got, ok := r.(string)
		if !ok {
			t.Errorf("panic value = %v (%T), want a string message", r, r)
			return
		}
		if got != want {
			t.Errorf("panic message = %q, want %q", got, want)
		}
	}()
	fn()
}

// TestMalformedKeyPanicMessage pins the diagnostic for a key that is not a
// variable name: a typo, or a dynamically built name that came out wrong.
// Without the panic such a key reads as permanently unset and the caller gets
// its default forever, which is the silent failure the validation exists to
// convert into a deterministic one.
func TestMalformedKeyPanicMessage(t *testing.T) {
	const want = `envx: "127.0.0.1:7681" is not an environment variable name`
	mustPanicWith(t, want, func() { String("127.0.0.1:7681") })
}

// TestMalformedKeyPanicEchoIsBounded checks both echo rules where they meet: a
// key whose quote fits keyEchoMax exactly is named in full, and a longer one by
// the longest quoted prefix that fits with the ellipsis, so both echoes are
// keyEchoMax bytes wide.
func TestMalformedKeyPanicEchoIsBounded(t *testing.T) {
	for name, tc := range map[string]struct {
		key  Key
		want string
	}{
		"quoted_form_exactly_fills_the_budget": {
			key:  "/run/secrets/production/postgres/appdb/password/current/tokens",
			want: `envx: "/run/secrets/production/postgres/appdb/password/current/tokens" is not an environment variable name`,
		},
		"quoted_form_over_the_budget": {
			key:  "postgres://user:password@db.internal.example.com:5432/appdb?sslmode=require",
			want: `envx: "postgres://user:password@db.internal.example.com:5432/appdb..." is not an environment variable name`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			mustPanicWith(t, tc.want, func() { String(tc.key) })
		})
	}
}

// TestStringTakesNoFallback fails to compile if String gains a fallback string,
// which a caller could transpose with the key. Passing each getter as a
// func(Key) string argument pins the exact signature; a `var _ func(Key)
// string = String` declaration would not, because inference can drop its type.
func TestStringTakesNoFallback(t *testing.T) {
	pin := func(func(Key) string) {}
	pin(String)
	pin(Source{}.String)
}

// TestMalformedKeyPanicsInEveryGetter sweeps the panic across the whole
// getter surface (the fallback-taking family, the strict family, the
// require/secret family, and every Source method) for the two swap shapes
// every getter can receive (a non-name value and the empty string). No getter
// may read anything, log anything, or fall back on a malformed key.
func TestMalformedKeyPanicsInEveryGetter(t *testing.T) {
	getters := map[string]func(Key){
		"String":                func(k Key) { String(k) },
		"Bool":                  func(k Key) { Bool(k, false) },
		"Int":                   func(k Key) { Int(k, 0) },
		"Duration":              func(k Key) { Duration(k, time.Second) },
		"BoolStrict":            func(k Key) { _, _, _ = BoolStrict(k) },
		"IntStrict":             func(k Key) { _, _, _ = IntStrict(k) },
		"DurationStrict":        func(k Key) { _, _, _ = DurationStrict(k) },
		"Require":               func(k Key) { _, _ = Require(k) },
		"Secret":                func(k Key) { _, _ = Secret(k) },
		"SecretWithSource":      func(k Key) { _, _, _, _ = SecretWithSource(k) },
		"SecretFilePath":        func(k Key) { _, _, _ = SecretFilePath(k) },
		"Source.String":         func(k Key) { Source{}.String(k) },
		"Source.Bool":           func(k Key) { Source{}.Bool(k, false) },
		"Source.Int":            func(k Key) { Source{}.Int(k, 0) },
		"Source.Duration":       func(k Key) { Source{}.Duration(k, time.Second) },
		"Source.BoolStrict":     func(k Key) { _, _, _ = Source{}.BoolStrict(k) },
		"Source.IntStrict":      func(k Key) { _, _, _ = Source{}.IntStrict(k) },
		"Source.DurationStrict": func(k Key) { _, _, _ = Source{}.DurationStrict(k) },
		"Source.Secret":         func(k Key) { _, _ = Source{}.Secret(k) },
		"Source.SecretWithSource": func(k Key) {
			_, _, _, _ = Source{}.SecretWithSource(k)
		},
		"Source.SecretFilePath": func(k Key) { _, _, _ = Source{}.SecretFilePath(k) },
	}
	for name, get := range getters {
		for _, k := range []Key{"127.0.0.1:7681", ""} {
			t.Run(name+" "+strconv.Quote(string(k)), func(t *testing.T) {
				rec := captureWarns(t)
				mustPanicWith(t, wantKeyPanic(k), func() { get(k) })
				if len(rec.msgs) != 0 {
					t.Errorf("getter logged before panicking: %v", rec.msgs)
				}
			})
		}
	}
}

// TestKeyNameGrammar pins the boundary of the name rule
// ([A-Za-z_][A-Za-z0-9_]*) on the shapes a mistyped or mis-built key actually
// takes (addresses, paths, durations, flags) plus the grammar's own edges.
// String carries the sweep: it is the widest-used getter and the only one with
// no parse and no Warn, so a non-panic outcome asserts exactly one thing.
func TestKeyNameGrammar(t *testing.T) {
	invalid := map[string]Key{
		"a space":          " ",
		"leading padding":  "  APP_KEY", // a name is never trimmed into validity
		"trailing padding": "APP_KEY ",
		"an address":       ":8080",
		"a secret path":    "/run/secrets/token",
		"a duration":       "6h",
		"a leading digit":  "1PORT",
		"a hyphen":         "APP-KEY",
		"an inner space":   "APP KEY",
		"a dot":            "APP.KEY",
		"an interpolation": "${APP_KEY}",
		"an assignment":    "APP=1",
		"an emoji":         "🚀",
		"a line break":     "APP\nKEY",
		"a NUL":            "pas\x00nul",
	}
	for name, k := range invalid {
		t.Run("invalid: "+name, func(t *testing.T) {
			mustPanicWith(t, wantKeyPanic(k), func() { String(k) })
		})
	}

	valid := []Key{
		"A", "a", "_", "_A", "_9", "lower_case", "APP_PORT_2", "ENVX_TEST_GRAMMAR_OK",
		"AZaz_09", // every endpoint of the three character ranges
	}
	for _, k := range valid {
		t.Run("valid "+strconv.Quote(string(k)), func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("String(%q) panicked on a valid name: %v", k, r)
				}
			}()
			_ = String(k)
		})
	}
}

// TestEcho_formatting_allocates_independently_of_the_value pins that quoting a
// value for a panic, a Warn or a ParseError costs what the 64-byte echo costs,
// however long the value: strconv.Quote of the whole value, or a parser's
// error text, which quotes the input again, would allocate in proportion to a
// value an injected Source can make as long as it likes.
func TestEcho_formatting_allocates_independently_of_the_value(t *testing.T) {
	huge := strings.Repeat("\xff", 1<<20) // each byte quotes as four
	_, durationErr := time.ParseDuration(huge)
	_, intErr := strconv.Atoi(huge)
	// The Warn's attribute is built before slog asks the handler whether it
	// is enabled, so discarding the record still measures the echo.
	installDefaultLogger(t, slog.DiscardHandler)
	for name, format := range map[string]func(){
		"a malformed-value Warn":        func() { warnMalformed("K", huge, "integer", 0) },
		"an invalid key's panic":        func() { defer func() { _ = recover() }(); Key(huge).validate() },
		"a ParseError of a duration":    func() { _ = (&ParseError{Key: "K", Value: huge, Err: durationErr}).Error() },
		"a ParseError of an integer":    func() { _ = (&ParseError{Key: "K", Value: huge, Err: intErr}).Error() },
		"a ParseError of another cause": func() { _ = (&ParseError{Key: "K", Value: huge, Err: errFakeIO}).Error() },
	} {
		t.Run(name, func(t *testing.T) {
			if got := bytesAllocatedPerCall(format); got > 64<<10 {
				t.Errorf("formatting a %d byte value allocated %d bytes a call, want at most 64 KiB", len(huge), got)
			}
		})
	}
}

// bytesAllocatedPerCall is the heap f allocates, averaged over a few calls
// (https://pkg.go.dev/runtime#MemStats, TotalAlloc).
func bytesAllocatedPerCall(f func()) uint64 {
	const calls = 8
	f()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range calls {
		f()
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / calls
}
