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
func wantKeyPanic(name string) string {
	if name == "" {
		return "envx: an empty Key is not an environment variable name"
	}
	return "envx: a Key of " + strconv.Itoa(len(name)) + " bytes is not an environment variable name: byte " +
		strconv.Itoa(len(namePrefix.FindString(name))+1) + " breaks [A-Za-z_][A-Za-z0-9_]*"
}

// checkedKey runs Key's check on a name known only at run time, such as a
// fuzz input, since ci's key gate accepts K only with a constant name.
func checkedKey(name string) Key {
	k := Key{name: name}
	k.check()
	return k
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
// (addresses, paths, durations, flags) plus the grammar's own edges. Each
// case calls K with its name as a literal, the only form ci's key gate
// accepts, so K's own construction is what each case tests.
func TestKeyNameGrammar(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		k         func() Key
	}{
		{"empty", "", func() Key { return K("") }},
		{"a space", " ", func() Key { return K(" ") }},
		{"leading padding", "  APP_KEY", func() Key { return K("  APP_KEY") }}, // a name is never trimmed into validity
		{"trailing padding", "APP_KEY ", func() Key { return K("APP_KEY ") }},
		{"an address", ":8080", func() Key { return K(":8080") }},
		{"a secret path", "/run/secrets/token", func() Key { return K("/run/secrets/token") }},
		{"a duration", "6h", func() Key { return K("6h") }},
		{"a leading digit", "1PORT", func() Key { return K("1PORT") }},
		{"a hyphen", "APP-KEY", func() Key { return K("APP-KEY") }},
		{"an inner space", "APP KEY", func() Key { return K("APP KEY") }},
		{"a dot", "APP.KEY", func() Key { return K("APP.KEY") }},
		{"an interpolation", "${APP_KEY}", func() Key { return K("${APP_KEY}") }},
		{"an assignment", "APP=1", func() Key { return K("APP=1") }},
		{"an emoji", "🚀", func() Key { return K("🚀") }},
		{"a line break", "APP\nKEY", func() Key { return K("APP\nKEY") }},
		{"a NUL", "pas\x00nul", func() Key { return K("pas\x00nul") }},
	} {
		t.Run("invalid: "+tc.name, func(t *testing.T) {
			mustPanicWith(t, wantKeyPanic(tc.key), func() { tc.k() })
		})
	}

	for _, tc := range []struct {
		key string
		k   func() Key
	}{
		{"A", func() Key { return K("A") }},
		{"a", func() Key { return K("a") }},
		{"_", func() Key { return K("_") }},
		{"_A", func() Key { return K("_A") }},
		{"_9", func() Key { return K("_9") }},
		{"lower_case", func() Key { return K("lower_case") }},
		{"APP_PORT_2", func() Key { return K("APP_PORT_2") }},
		{"ENVX_TEST_GRAMMAR_OK", func() Key { return K("ENVX_TEST_GRAMMAR_OK") }},
		{"AZaz_09", func() Key { return K("AZaz_09") }}, // every endpoint of the three character ranges
	} {
		if got := tc.k().String(); got != tc.key {
			t.Errorf("K(%q).String() = %q, want the name", tc.key, got)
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
	// Each case calls KeyOf through a closure that passes a constant prefix,
	// the only form ci's key gate accepts.
	secretOf := func(name string) (Key, error) { return KeyOf("SECRET_", name) }
	bareOf := func(name string) (Key, error) { return KeyOf("", name) }
	for _, tc := range []struct {
		keyOf func(string) (Key, error)
		name  string
		want  string
	}{
		{secretOf, "GITHUB", "SECRET_GITHUB"},
		{secretOf, "0", "SECRET_0"},
		{bareOf, "_9", "_9"},
		{func(name string) (Key, error) { return KeyOf("S", name) }, strings.Repeat("a", 32), "S" + strings.Repeat("a", 32)},
	} {
		t.Run(tc.want, func(t *testing.T) {
			k, err := tc.keyOf(tc.name)
			if err != nil || k == (Key{}) {
				t.Fatalf("KeyOf(%q) = the zero Key or %v, want %q", tc.name, err, tc.want)
			}
			if got := k.String(); got != tc.want {
				t.Errorf("KeyOf(%q).String() = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
	const canary = "c4n4ry"
	for name, tc := range map[string]struct {
		keyOf func(string) (Key, error)
		name  string
	}{
		"an empty name":              {secretOf, ""},
		"a name over 32 bytes":       {secretOf, canary + strings.Repeat("a", 27)},
		"a name with a hyphen":       {secretOf, canary + "-x"},
		"a name with a dot":          {secretOf, canary + ".x"},
		"a name with a space":        {secretOf, canary + " x"},
		"a name with a multi-byte":   {secretOf, canary + "é"},
		"a leading digit, no prefix": {bareOf, "9" + canary},
		"a bad prefix":               {func(name string) (Key, error) { return KeyOf("c4n4ry-", name) }, "x"},
	} {
		t.Run(name, func(t *testing.T) {
			k, err := tc.keyOf(tc.name)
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
		// One direct call per constant prefix, as ci's key gate requires.
		for prefix, keyOf := range map[string]func(string) (Key, error){
			"SECRET_": func(name string) (Key, error) { return KeyOf("SECRET_", name) },
			"":        func(name string) (Key, error) { return KeyOf("", name) },
		} {
			k, err := keyOf(name)
			want := keyOfName.MatchString(name) && namePrefix.FindString(prefix+name) == prefix+name
			switch {
			case want && (err != nil || k.name != prefix+name):
				t.Fatalf("KeyOf(%q, %q) = %q, %v, want the joined key", prefix, name, k.name, err)
			case !want && (!errors.Is(err, errKeyOfName) || k != (Key{})):
				t.Fatalf("KeyOf(%q, %q) = %q, %v, want the refusal", prefix, name, k.name, err)
			}
		}
	})
}
