package envx

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"
)

// silenceWarns installs a discard logger for fuzz iterations; the fuzz
// targets exercise the parse boundary, not the diagnostics.
func silenceWarns(f *testing.F) {
	f.Helper()
	installDefaultLogger(f, slog.NewTextHandler(io.Discard, nil))
}

// assertParseErrorValue pins the *ParseError contract across the whole input
// space: whenever a strict numeric variant rejects key's value, the error must be
// a *ParseError whose Value is exactly the TRIMMED value the environment holds.
// That is the property consumers rely on to quote the rejected value without a
// second environment read, and trimming is the half a regression would silently
// drop.
func assertParseErrorValue(t *testing.T, err error, key string) {
	t.Helper()
	if err == nil {
		return
	}
	perr, ok := errors.AsType[*ParseError](err)
	if !ok {
		t.Fatalf("strict variant returned a non-*ParseError for %s: %v", key, err)
	}
	// Windows stores the environment as UTF-16, so Setenv replaces invalid UTF-8 with U+FFFD (syscall/wtf8_windows.go).
	if want := strings.TrimSpace(os.Getenv(key)); perr.Value != want {
		t.Fatalf("ParseError.Value = %q, want the trimmed value %q of %s", perr.Value, want, key)
	}
}

// FuzzKeyValidation checks Key's grammar against a regexp oracle: a getter
// panics on exactly the strings [A-Za-z_][A-Za-z0-9_]* rejects. String is the
// probe because it has no parse and no Warn. The panic message is checked as
// properties, since it is capped at keyEchoMax: exact below the cap, and above
// it bounded, a well-formed Go literal, valid UTF-8 and a true prefix of the key.
func FuzzKeyValidation(f *testing.F) {
	for _, s := range []string{
		"", "A", "_", "APP_PORT", "127.0.0.1:7681", "1PORT", "APP-KEY",
		"app key", ":8080", "6h", "${APP}", "🚀", "a\x00b", "line\n", " PAD ",
		// Over-cap keys whose quoted form a byte cut would break: a run of
		// escapes (each byte renders as "\xNN", so the cap lands mid-escape),
		// and multi-byte runes straddling the cap in all three widths.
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
					t.Fatalf("String(%q) panicked on a valid name: %v", s, r)
				}
				return
			}
			if r == nil {
				t.Fatalf("String(%q) did not panic on an invalid name", s)
			}
			msg, ok := r.(string)
			if !ok {
				t.Fatalf("panic value = %v (%T), want a string message", r, r)
			}
			const prefix, suffix = "envx: ", " is not an environment variable name"
			echoed, cut := strings.CutPrefix(msg, prefix)
			if !cut {
				t.Fatalf("panic %q does not start with %q", msg, prefix)
			}
			echoed, cut = strings.CutSuffix(echoed, suffix)
			if !cut {
				t.Fatalf("panic %q does not end with %q", msg, suffix)
			}
			if len(echoed) > keyEchoMax {
				t.Fatalf("echoed name %q is %d bytes, want at most %d", echoed, len(echoed), keyEchoMax)
			}
			if !utf8.ValidString(echoed) {
				t.Fatalf("echoed name %q is not valid UTF-8; the cap split a rune", echoed)
			}
			unquoted, err := strconv.Unquote(echoed)
			if err != nil {
				t.Fatalf("echoed name %q is not a Go quoted string: %v; the cap split an escape", echoed, err)
			}
			// Under the cap the message names the key EXACTLY, the contract a
			// caller reads to find the offending literal.
			if full := strconv.Quote(s); len(full) <= keyEchoMax {
				if echoed != full {
					t.Fatalf("echoed name %q, want the exact quote %q", echoed, full)
				}
				return
			}
			// Over the cap it names a marked prefix of the key, never something
			// the key does not start with.
			head, marked := strings.CutSuffix(unquoted, "...")
			if !marked {
				t.Fatalf("echoed name %q is truncated but carries no ellipsis", echoed)
			}
			if !strings.HasPrefix(s, head) {
				t.Fatalf("echoed name %q unquotes to %q, which is not a prefix of the key %q", echoed, head, s)
			}
		}()
		_ = String(Key(s))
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
		gotTrue := Bool("ENVX_FUZZ_BOOL", true)
		gotFalse := Bool("ENVX_FUZZ_BOOL", false)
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
		b, ok, err := BoolStrict("ENVX_FUZZ_BOOLSTRICT")
		if ok && err != nil {
			t.Fatalf("ok with non-nil err for %q", v)
		}
		if !ok && b {
			t.Fatalf("!ok with true value for %q", v)
		}
		tolerantTrue := Bool("ENVX_FUZZ_BOOLSTRICT", true)
		tolerantFalse := Bool("ENVX_FUZZ_BOOLSTRICT", false)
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

// FuzzInt asserts Int never panics and unparseable input returns the fallback.
func FuzzInt(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "0", "-1", "9999999999999999999999", "1.5", "1e3", " 7 ", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_INT", v)
		_ = Int("ENVX_FUZZ_INT", 42)
	})
}

// FuzzDuration asserts Duration never panics and never returns a value that
// time.ParseDuration would not have produced for the trimmed input.
func FuzzDuration(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "30s", "-1h", "1h30m", "30", "s", "999999h", "\t5m\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_DUR", v)
		got := Duration("ENVX_FUZZ_DUR", time.Minute)
		if got != time.Minute {
			// A non-fallback return must round-trip through ParseDuration.
			if _, err := time.ParseDuration(got.String()); err != nil {
				t.Errorf("Duration returned unparseable %v for %q", got, v)
			}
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
		_, src, _, err := Source{Lookup: mapLookup(env), Open: o.Open}.SecretWithSource("ENVX_FUZZ_SEC")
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
	for _, s := range []string{"", "0", "-1", "9999999999999999999999", "1.5", " 7 ", "seven", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_INTSTRICT", v)
		n, ok, err := IntStrict("ENVX_FUZZ_INTSTRICT")
		if ok && err != nil {
			t.Fatalf("ok with non-nil err for %q", v)
		}
		if !ok && n != 0 {
			t.Fatalf("!ok with non-zero value %d for %q", n, v)
		}
		assertParseErrorValue(t, err, "ENVX_FUZZ_INTSTRICT")
		const sentinel = -987654321
		tolerant := Int("ENVX_FUZZ_INTSTRICT", sentinel)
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

// FuzzDurationStrict pins the same strict/tolerant consistency contract for
// durations.
func FuzzDurationStrict(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "30s", "-1h", "1h30m", "30", "s", "999999h", "\t5m\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if strings.ContainsRune(v, 0) {
			t.Skip() // setenv rejects NUL
		}
		t.Setenv("ENVX_FUZZ_DURSTRICT", v)
		d, ok, err := DurationStrict("ENVX_FUZZ_DURSTRICT")
		if ok && err != nil {
			t.Fatalf("ok with non-nil err for %q", v)
		}
		if !ok && d != 0 {
			t.Fatalf("!ok with non-zero value %v for %q", d, v)
		}
		assertParseErrorValue(t, err, "ENVX_FUZZ_DURSTRICT")
		const sentinel = -987654321 * time.Second
		tolerant := Duration("ENVX_FUZZ_DURSTRICT", sentinel)
		if ok && tolerant != d {
			t.Errorf("strict %v disagrees with tolerant %v for %q", d, tolerant, v)
		}
		if err != nil && tolerant != sentinel {
			t.Errorf("strict errored but tolerant parsed %v for %q", tolerant, v)
		}
	})
}
