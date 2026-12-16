package envx

import (
	"regexp"
	"strconv"
	"testing"
	"time"
)

// namePrefix is the longest prefix of a string that the name grammar admits,
// the oracle wantKeyPanic counts the breaking byte with.
var namePrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)

// wantKeyPanic is the exact message validate emits for a malformed key, built
// from the grammar's regexp rather than from validate's own scan.
func wantKeyPanic(k Key) string {
	if k == "" {
		return "envx: an empty Key is not an environment variable name"
	}
	return "envx: a Key of " + strconv.Itoa(len(k)) + " bytes is not an environment variable name: byte " +
		strconv.Itoa(len(namePrefix.FindString(string(k)))+1) + " breaks [A-Za-z_][A-Za-z0-9_]*"
}

// mustPanicWith asserts fn panics with exactly the wanted message, the
// diagnostic contract a caller reads.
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
// Without the panic such a key reads a variable no deployment sets, and the
// caller gets its default forever.
func TestMalformedKeyPanicMessage(t *testing.T) {
	const want = "envx: a Key of 14 bytes is not an environment variable name: byte 1 breaks [A-Za-z_][A-Za-z0-9_]*"
	mustPanicWith(t, want, func() { String("127.0.0.1:7681") })
}

// TestMalformedKeyPanicOmitsTheKey pins that a key built from a value, here a
// credential-bearing address, never reaches the panic message, which can end
// up in a log store.
func TestMalformedKeyPanicOmitsTheKey(t *testing.T) {
	const k = Key("postgres://user:tok3n-pass@db.internal.example.com:5432/appdb?sslmode=require")
	const want = "envx: a Key of 77 bytes is not an environment variable name: byte 9 breaks [A-Za-z_][A-Za-z0-9_]*"
	mustPanicWith(t, want, func() { String(k) })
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
		"SecretWithSource":      func(k Key) { _, _, _ = SecretWithSource(k) },
		"SecretFilePath":        func(k Key) { _, _, _ = SecretFilePath(k) },
		"OptionalSecret":        func(k Key) { _, _, _ = OptionalSecret(k) },
		"Source.String":         func(k Key) { Source{}.String(k) },
		"Source.Bool":           func(k Key) { Source{}.Bool(k, false) },
		"Source.Int":            func(k Key) { Source{}.Int(k, 0) },
		"Source.Duration":       func(k Key) { Source{}.Duration(k, time.Second) },
		"Source.BoolStrict":     func(k Key) { _, _, _ = Source{}.BoolStrict(k) },
		"Source.IntStrict":      func(k Key) { _, _, _ = Source{}.IntStrict(k) },
		"Source.DurationStrict": func(k Key) { _, _, _ = Source{}.DurationStrict(k) },
		"Source.Secret":         func(k Key) { _, _ = Source{}.Secret(k) },
		"Source.SecretWithSource": func(k Key) {
			_, _, _ = Source{}.SecretWithSource(k)
		},
		"Source.SecretFilePath": func(k Key) { _, _, _ = Source{}.SecretFilePath(k) },
		"Source.OptionalSecret": func(k Key) { _, _, _ = Source{}.OptionalSecret(k) },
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
