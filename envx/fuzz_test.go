package envx

import (
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// silenceWarns installs a discard logger for fuzz iterations; the fuzz
// targets exercise the parse boundary, not the diagnostics.
func silenceWarns(f *testing.F) {
	f.Helper()
	installDefaultLogger(f, slog.NewTextHandler(io.Discard, nil))
}

// assertStrictErrorFixed pins the strict error contract across the whole input
// space: whenever a strict variant rejects key's value, the message is one of
// the fixed messages for key, so no byte of the value reaches it.
func assertStrictErrorFixed(t *testing.T, err error, key Key, reasons ...string) {
	t.Helper()
	if err == nil {
		return
	}
	for _, r := range reasons {
		if err.Error() == malformedMessage(key, r) {
			return
		}
	}
	t.Fatalf("strict error for %s = %q, want one of the fixed messages for %v", key, err, reasons)
}

// FuzzKeyValidation checks Key's grammar against a regexp oracle: K panics
// on exactly the strings [A-Za-z_][A-Za-z0-9_]* rejects, with the message
// wantKeyPanic builds from the oracle, so no key ever reaches it. A valid
// key then reads through String, which has no parse and no Warn.
func FuzzKeyValidation(f *testing.F) {
	for _, s := range []string{
		"", "A", "_", "APP_PORT", "127.0.0.1:7681", "1PORT", "APP-KEY",
		"app key", ":8080", "6h", "${APP}", "🚀", "a\x00b", "line\n", " PAD ",
		// Long keys and multi-byte runes at a breaking byte.
		strings.Repeat("\xff", 20),
		strings.Repeat("a", 58) + "\u00e9" + "!",
		strings.Repeat("a", 59) + "\u0c0b" + "!",
		strings.Repeat("a", 60) + "\U0001f680" + "!",
		strings.Repeat("k", 200),
	} {
		f.Add(s)
	}
	oracle := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	f.Fuzz(func(t *testing.T, s string) {
		defer func() {
			r := recover()
			if oracle.MatchString(s) {
				if r != nil {
					t.Fatalf("String of a valid %d-byte name panicked (%T)", len(s), r)
				}
				return
			}
			if r == nil {
				t.Fatalf("String of an invalid %d-byte key did not panic", len(s))
			}
			msg, ok := r.(string)
			if !ok {
				t.Fatalf("panic value is a %T, want a string message", r)
			}
			if want := wantKeyPanic(keyName(s)); msg != want {
				t.Fatalf("String of an invalid %d-byte key panicked with a %d-byte message, want %q", len(s), len(msg), want)
			}
		}()
		_ = String(K(keyName(s)))
	})
}

// FuzzBool asserts Bool never panics on arbitrary env values and always
// returns one of {true, false, fallback-consistent}, i.e. a recognized
// spelling decides, anything else yields the fallback.
func FuzzBool(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "true", "FALSE", " on ", "2", "ture", "🚀", "TRUE\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_BOOL", v)
		gotTrue := Bool(K("ENVX_FUZZ_BOOL"), true)
		gotFalse := Bool(K("ENVX_FUZZ_BOOL"), false)
		// If the two fallbacks disagree, the value was unrecognized (or
		// empty) and each call returned its own fallback. If they agree, the
		// value decided the result deterministically.
		if gotTrue != gotFalse {
			if gotTrue != true || gotFalse != false {
				t.Errorf("fallback passthrough broken: (%v,%v) for %q", gotTrue, gotFalse, v)
			}
		}
	})
}

// FuzzBoolStrict pins the strict/tolerant consistency contract for booleans,
// which is the shared-parser guarantee stated as an invariant: whatever
// BoolStrict accepts, Bool returns identically regardless of its fallback, and
// whatever BoolStrict rejects, Bool falls back on.
func FuzzBoolStrict(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "true", "FALSE", " on ", "off", "2", "ture", "t", "🚀", "TRUE\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_BOOLSTRICT", v)
		b, ok, err := BoolStrict(K("ENVX_FUZZ_BOOLSTRICT"))
		if ok && err != nil {
			t.Fatalf("ok with non-nil err for %q", v)
		}
		if !ok && b {
			t.Fatalf("!ok with true value for %q", v)
		}
		tolerantTrue := Bool(K("ENVX_FUZZ_BOOLSTRICT"), true)
		tolerantFalse := Bool(K("ENVX_FUZZ_BOOLSTRICT"), false)
		if ok { // strict parsed: the value decides, both fallbacks agree with it
			if tolerantTrue != b || tolerantFalse != b {
				t.Errorf("strict %v disagrees with tolerant (%v,%v) for %q", b, tolerantTrue, tolerantFalse, v)
			}
			return
		}
		// unset/empty or malformed: each tolerant call returned its fallback
		if !tolerantTrue || tolerantFalse {
			t.Errorf("tolerant did not fall back (%v,%v) while strict declined %q", tolerantTrue, tolerantFalse, v)
		}
	})
}

// FuzzInt checks Int against strconv.Atoi on the trimmed input: the parsed
// number when it parses, else the fallback.
func FuzzInt(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "0", "-1", "9999999999999999999999", "1.5", "1e3", " 7 ", "\xff", "42"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_INT", v)
		// The fallback differs from a valid parse, so a call that falls back
		// on a valid value fails.
		fallback := 42
		want, err := strconv.Atoi(strings.TrimSpace(v))
		switch {
		case err != nil:
			want = fallback
		case want == fallback:
			fallback = 43
		}
		if got := Int(K("ENVX_FUZZ_INT"), fallback); got != want {
			t.Errorf("Int(%q) = %d, want %d", v, got, want)
		}
	})
}

// FuzzDuration checks Duration against time.ParseDuration on the trimmed
// input: the parsed duration when it parses, else the fallback.
func FuzzDuration(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "30s", "-1h", "1h30m", "30", "s", "999999h", "\t5m\n", "+0", "-0", "1m"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_DUR", v)
		// The fallback differs from a valid parse, so a call that falls back
		// on a valid value fails.
		fallback := time.Minute
		want, err := time.ParseDuration(strings.TrimSpace(v))
		switch {
		case err != nil:
			want = fallback
		case want == fallback:
			fallback = time.Hour
		}
		if got := Duration(K("ENVX_FUZZ_DUR"), fallback); got != want {
			t.Errorf("Duration(%q) = %v, want %v", v, got, want)
		}
	})
}

// FuzzSecretPath drives KEY_FILE through an injected Source, so no fuzzed
// path reaches the filesystem, and checks three invariants for any value: a
// blank KEY_FILE refuses with ErrBlankSecretFilePath and opens nothing; a
// rejected path is never opened; and no error carries KEY_FILE's value or an
// error of the opener's. The last prefixes the fuzzed value with a marker no
// envx message contains, as a name the path rule accepts on every platform.
func FuzzSecretPath(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "token", "dir", "/run/secrets/token", "../etc/passwd", "a/../../b", "//x", "x/", " ", "   ", "\t\n", "\u00a0"} {
		f.Add(s)
	}
	files := fstest.MapFS{
		"token": {Data: []byte("s3cret\n")},
		"dir/x": {Data: []byte("x")},
	}
	resolve := func(path string) (SecretSource, []string, error) {
		o := &fakeOpener{files: files}
		env := map[string]string{"ENVX_FUZZ_SEC": "from-env", "ENVX_FUZZ_SEC_FILE": path}
		_, src, err := Source{Lookup: mapLookup(env), Open: o.Open}.SecretWithSource(K("ENVX_FUZZ_SEC"))
		return src, o.names, err
	}
	// The marker must name a file the path rule accepts on every platform, or the
	// marked resolve below stops before the open and checks no opener error.
	const marker = "qzxv-"
	if _, opened, _ := resolve(marker + "token"); !slices.Equal(opened, []string{marker + "token"}) {
		f.Fatalf("the marked KEY_FILE opened %q, want %q: the path rule refused the marker", opened, marker+"token")
	}
	f.Fuzz(func(t *testing.T, p string) {
		src, opened, err := resolve(p)
		if src != SecretSourceFile {
			t.Errorf("source = %q for a present KEY_FILE %q, want %q", src, p, SecretSourceFile)
		}
		if strings.TrimSpace(p) == "" {
			if !errors.Is(err, ErrBlankSecretFilePath) || len(opened) != 0 {
				t.Errorf("blank KEY_FILE %q: err = %v, opened %q; want ErrBlankSecretFilePath and nothing opened", p, err, opened)
			}
		}
		if errors.Is(err, ErrSecretFilePathRejected) && len(opened) != 0 {
			t.Errorf("rejected KEY_FILE %q was opened as %q", p, opened)
		}

		if _, _, err = resolve(marker + p); err != nil {
			assertErrorOmits(t, err, "qzxv")
		}
	})
}

// FuzzIntStrict pins the strict/tolerant consistency contract: for any value,
// IntStrict and Int agree on what parses: a valid strict result is exactly
// the value Int returns, a strict error is exactly the case Int falls back
// on, and the three-state return is internally consistent.
func FuzzIntStrict(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first sentinel, so the seeds run the swap to a second one.
	for _, s := range []string{"", "0", "-1", "9999999999999999999999", "1.5", " 7 ", "seven", "\xff", "-987654321"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_INTSTRICT", v)
		n, ok, err := IntStrict(K("ENVX_FUZZ_INTSTRICT"))
		if ok && err != nil {
			t.Fatalf("ok with non-nil err for %q", v)
		}
		if !ok && n != 0 {
			t.Fatalf("!ok with non-zero value %d for %q", n, v)
		}
		assertStrictErrorFixed(t, err, K("ENVX_FUZZ_INTSTRICT"), wantInt, wantRange)
		sentinel := -987654321
		if ok && n == sentinel {
			sentinel = 42 // differs from the parse, so a wrong fallback fails
		}
		tolerant := Int(K("ENVX_FUZZ_INTSTRICT"), sentinel)
		switch {
		case ok: // strict parsed: tolerant must return the same value
			if tolerant != n {
				t.Errorf("strict %d disagrees with tolerant %d for %q", n, tolerant, v)
			}
		default: // unset/empty or malformed: tolerant must have fallen back
			if tolerant != sentinel && n == 0 && err == nil {
				t.Errorf("strict says unset but tolerant parsed %d for %q", tolerant, v)
			}
			if err != nil && tolerant != sentinel {
				t.Errorf("strict errored but tolerant parsed %d for %q", tolerant, v)
			}
		}
	})
}

// FuzzDurationStrict checks DurationStrict, and Duration with a fallback,
// against time.ParseDuration on the trimmed input.
func FuzzDurationStrict(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "30s", "-1h", "1h30m", "30", "s", "999999h", "\t5m\n", "+0", "-0", " \t ", "-987654321s"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_DURSTRICT", v)
		d, ok, err := DurationStrict(K("ENVX_FUZZ_DURSTRICT"))
		raw := strings.TrimSpace(v)
		want, perr := time.ParseDuration(raw)
		switch {
		case raw == "":
			if d != 0 || ok || err != nil {
				t.Fatalf("DurationStrict(%q) = (%v, %v, %v), want (0, false, nil)", v, d, ok, err)
			}
		case perr != nil:
			if d != 0 || ok || err == nil {
				t.Fatalf("DurationStrict(%q) = (%v, %v, %v), want (0, false, an error)", v, d, ok, err)
			}
		case d != want || !ok || err != nil:
			t.Fatalf("DurationStrict(%q) = (%v, %v, %v), want (%v, true, nil)", v, d, ok, err, want)
		}
		assertStrictErrorFixed(t, err, K("ENVX_FUZZ_DURSTRICT"), wantDuration)
		// The fallback differs from the parse, so a tolerant call that falls
		// back on a valid value fails.
		fallback := -987654321 * time.Second
		if fallback == want {
			fallback = time.Second
		}
		wantTolerant := want
		if raw == "" || perr != nil {
			wantTolerant = fallback
		}
		if tolerant := Duration(K("ENVX_FUZZ_DURSTRICT"), fallback); tolerant != wantTolerant {
			t.Errorf("Duration(%q) = %v, want %v", v, tolerant, wantTolerant)
		}
	})
}
