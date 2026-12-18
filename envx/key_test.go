package envx

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// namePrefix is the longest prefix of a string that the name grammar admits,
// the oracle wantKeyPanic counts the breaking byte with.
var namePrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)

// wantKeyPanic is the exact message K emits for a malformed name, built
// from the grammar's regexp rather than from K's own scan.
func wantKeyPanic(name keyName) string {
	if name == "" {
		return "envx: an empty Key is not an environment variable name"
	}
	return "envx: a Key of " + strconv.Itoa(len(name)) + " bytes is not an environment variable name: byte " +
		strconv.Itoa(len(namePrefix.FindString(string(name)))+1) + " breaks [A-Za-z_][A-Za-z0-9_]*"
}

// zeroKeyPanic is the message every getter gives the zero Key.
const zeroKeyPanic = "envx: the zero Key names no environment variable; make a Key with K or KeyOf"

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

// TestMalformedKeyPanicMessage pins the diagnostic for a name that is not a
// variable name, a typo: without the panic such a key reads a variable no
// deployment sets, and the caller gets its default forever.
func TestMalformedKeyPanicMessage(t *testing.T) {
	const want = "envx: a Key of 14 bytes is not an environment variable name: byte 1 breaks [A-Za-z_][A-Za-z0-9_]*"
	mustPanicWith(t, want, func() { K("127.0.0.1:7681") })
}

// TestMalformedKeyPanicOmitsTheKey pins that a credential-shaped name, here a
// credential-bearing address pasted as a key, never reaches the panic
// message, which can end up in a log store.
func TestMalformedKeyPanicOmitsTheKey(t *testing.T) {
	const want = "envx: a Key of 77 bytes is not an environment variable name: byte 9 breaks [A-Za-z_][A-Za-z0-9_]*"
	mustPanicWith(t, want, func() { K("postgres://user:tok3n-pass@db.internal.example.com:5432/appdb?sslmode=require") })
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

// TestZeroKeyPanicsInEveryGetter sweeps the whole getter surface (the
// fallback-taking family, the strict family, the require and secret family,
// Proxy's Source, and every Source method) with the zero Key, the one Key
// K and KeyOf cannot make. No getter may read anything, log anything, or fall
// back on it.
func TestZeroKeyPanicsInEveryGetter(t *testing.T) {
	read := func(string) (string, bool) {
		t.Error("a getter read the environment for the zero Key")
		return "", false
	}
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
		"Source.String":         func(k Key) { Source{Lookup: read}.String(k) },
		"Source.Require":        func(k Key) { _, _ = Source{Lookup: read}.Require(k) },
		"Source.Bool":           func(k Key) { Source{Lookup: read}.Bool(k, false) },
		"Source.Int":            func(k Key) { Source{Lookup: read}.Int(k, 0) },
		"Source.Duration":       func(k Key) { Source{Lookup: read}.Duration(k, time.Second) },
		"Source.BoolStrict":     func(k Key) { _, _, _ = Source{Lookup: read}.BoolStrict(k) },
		"Source.IntStrict":      func(k Key) { _, _, _ = Source{Lookup: read}.IntStrict(k) },
		"Source.DurationStrict": func(k Key) { _, _, _ = Source{Lookup: read}.DurationStrict(k) },
		"Source.Secret":         func(k Key) { _, _ = Source{Lookup: read}.Secret(k) },
		"Source.SecretWithSource": func(k Key) {
			_, _, _ = Source{Lookup: read}.SecretWithSource(k)
		},
		"Source.SecretFilePath": func(k Key) { _, _, _ = Source{Lookup: read}.SecretFilePath(k) },
		"Source.OptionalSecret": func(k Key) { _, _, _ = Source{Lookup: read}.OptionalSecret(k) },
	}
	for name, get := range getters {
		t.Run(name, func(t *testing.T) {
			rec := captureWarns(t)
			mustPanicWith(t, zeroKeyPanic, func() { get(Key{}) })
			if len(rec.msgs) != 0 {
				t.Errorf("getter logged before panicking: %v", rec.msgs)
			}
		})
	}
}

// TestKeyNameGrammar pins the boundary of the name rule
// ([A-Za-z_][A-Za-z0-9_]*) on the shapes a mistyped key actually takes
// (addresses, paths, durations, flags) plus the grammar's own edges.
func TestKeyNameGrammar(t *testing.T) {
	invalid := map[string]keyName{
		"empty":            "",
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
	for name, n := range invalid {
		t.Run("invalid: "+name, func(t *testing.T) {
			mustPanicWith(t, wantKeyPanic(n), func() { K(n) })
		})
	}

	valid := []keyName{
		"A", "a", "_", "_A", "_9", "lower_case", "APP_PORT_2", "ENVX_TEST_GRAMMAR_OK",
		"AZaz_09", // every endpoint of the three character ranges
	}
	for _, n := range valid {
		if k := K(n); k.String() != string(n) {
			t.Errorf("K(%q).String() = %q, want the name", n, k.String())
		}
	}
	// The zero Key is refused where it is rendered, as in every getter.
	mustPanicWith(t, zeroKeyPanic, func() { _ = (Key{}).String() })
	mustPanicWith(t, zeroKeyPanic, func() { _ = (&MissingError{}).Error() })
	if got := (&MissingError{Key: K("APP_TOKEN")}).Error(); got != "required environment variable is missing: APP_TOKEN" {
		t.Errorf("an app's MissingError = %q, want the plain message", got)
	}
}

// TestKeyOf pins KeyOf's bounds: a 1 to 32 byte [A-Za-z0-9_] name that
// completes a constant prefix into a variable name, and a refusal that
// holds neither the prefix nor the name, since the name came from
// configuration.
func TestKeyOf(t *testing.T) {
	for _, tc := range []struct {
		prefix keyName
		name   string
		want   string
	}{
		{"SECRET_", "GITHUB", "SECRET_GITHUB"},
		{"SECRET_", "0", "SECRET_0"},
		{"", "_9", "_9"},
		{"S", strings.Repeat("a", 32), "S" + strings.Repeat("a", 32)},
	} {
		k, err := KeyOf(tc.prefix, tc.name)
		if err != nil || k.String() != tc.want {
			t.Errorf("KeyOf(%q, %q) = %q, %v, want %q", tc.prefix, tc.name, k.String(), err, tc.want)
		}
	}
	const canary = "c4n4ry"
	for name, tc := range map[string]struct {
		prefix keyName
		name   string
	}{
		"an empty name":              {"SECRET_", ""},
		"a name over 32 bytes":       {"SECRET_", canary + strings.Repeat("a", 27)},
		"a name with a hyphen":       {"SECRET_", canary + "-x"},
		"a name with a dot":          {"SECRET_", canary + ".x"},
		"a name with a space":        {"SECRET_", canary + " x"},
		"a name with a multi-byte":   {"SECRET_", canary + "é"},
		"a leading digit, no prefix": {"", "9" + canary},
		"a bad prefix":               {"c4n4ry-", "x"},
	} {
		t.Run(name, func(t *testing.T) {
			k, err := KeyOf(tc.prefix, tc.name)
			if !errors.Is(err, errKeyOfName) || k != (Key{}) {
				t.Fatalf("KeyOf = %q, %v, want the zero Key and the refusal", k.name, err)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("refusal %q holds the input", err)
			}
		})
	}
	// A valid key from KeyOf reads as any other.
	k, err := KeyOf("ENVX_TEST_KEYOF_", "X")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVX_TEST_KEYOF_X", "v")
	if got := String(k); got != "v" {
		t.Errorf("String(KeyOf) = %q, want v", got)
	}
}

// keyOfName is the grammar KeyOf takes a configuration name in, written
// apart from KeyOf's own byte scan as the fuzz oracle.
var keyOfName = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)

// FuzzKeyOf checks KeyOf against the regexp grammar for any name: it accepts
// exactly the names the grammar admits after a constant prefix, answers the
// prefix and name joined, and refuses every other one with errKeyOfName and
// the zero Key.
func FuzzKeyOf(f *testing.F) {
	for _, seed := range []string{"GITHUB", "0", "", "a-b", "é", strings.Repeat("a", 32), strings.Repeat("a", 33)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		for _, prefix := range []keyName{"SECRET_", ""} {
			k, err := KeyOf(prefix, name)
			want := keyOfName.MatchString(name) && namePrefix.FindString(string(prefix)+name) == string(prefix)+name
			switch {
			case want && (err != nil || k.name != string(prefix)+name):
				t.Fatalf("KeyOf(%q, %q) = %q, %v, want the joined key", prefix, name, k.name, err)
			case !want && (!errors.Is(err, errKeyOfName) || k != (Key{})):
				t.Fatalf("KeyOf(%q, %q) = %q, %v, want the refusal", prefix, name, k.name, err)
			}
		}
	})
}
