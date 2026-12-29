package envx

import (
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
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

// FuzzKeyValidation checks Key's check, the one K runs, against a regexp
// oracle on any string: it panics on exactly the strings
// [A-Za-z_][A-Za-z0-9_]* rejects, with the message wantKeyPanic builds from
// the oracle. A valid key then reads through String, which has no parse and
// no Warn. TestKeyNameGrammar pins that K runs this check.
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
					t.Fatalf("the key check of a valid %d-byte name panicked (%T)", len(s), r)
				}
				return
			}
			if r == nil {
				t.Fatalf("the key check of an invalid %d-byte name did not panic", len(s))
			}
			msg, ok := r.(string)
			if !ok {
				t.Fatalf("panic value is a %T, want a string message", r)
			}
			if want := wantKeyPanic(s); msg != want {
				t.Fatalf("the key check of an invalid %d-byte name panicked with a %d-byte message, want %q", len(s), len(msg), want)
			}
		}()
		_ = String(checkedKey(s))
	})
}

// FuzzBool checks Bool, read through an injected Lookup so any byte reaches
// it, against boolWords, the documented spellings: a trimmed value that is
// one of them decides, in any letter case, and any other value gives the
// fallback.
func FuzzBool(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "true", "FALSE", " on ", "2", "ture", "\U0001f680", "TRUE\n", "yEs", "\uff34\uff32\uff35\uff25", "on\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_FUZZ_BOOL": v})}
		want, ok := boolWords[strings.TrimSpace(v)]
		for _, fallback := range []bool{true, false} {
			if !ok {
				want = fallback
			}
			if got := src.Bool(K("ENVX_FUZZ_BOOL"), fallback); got != want {
				t.Errorf("Bool(%q, %v) = %v, want %v", v, fallback, got, want)
			}
		}
	})
}

// FuzzBoolStrict checks BoolStrict, read through an injected Lookup, against
// boolWords: blank is (false, false, nil), a documented spelling
// (b, true, nil), and anything else (false, false, err) with the fixed
// message.
func FuzzBoolStrict(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "true", "FALSE", " on ", "off", "2", "ture", "t", "\U0001f680", "TRUE\n", "nO", " \t ", "\x00true"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_FUZZ_BOOLSTRICT": v})}
		b, ok, err := src.BoolStrict(K("ENVX_FUZZ_BOOLSTRICT"))
		raw := strings.TrimSpace(v)
		want, known := boolWords[raw]
		switch {
		case raw == "":
			if b || ok || err != nil {
				t.Fatalf("BoolStrict(%q) = (%v, %v, %v), want (false, false, nil)", v, b, ok, err)
			}
		case !known:
			if b || ok || err == nil {
				t.Fatalf("BoolStrict(%q) = (%v, %v, %v), want (false, false, an error)", v, b, ok, err)
			}
		case b != want || !ok || err != nil:
			t.Fatalf("BoolStrict(%q) = (%v, %v, %v), want (%v, true, nil)", v, b, ok, err, want)
		}
		assertStrictErrorFixed(t, err, K("ENVX_FUZZ_BOOLSTRICT"), wantBool)
	})
}

// boolWords maps each documented Bool spelling, in every ASCII letter case,
// to its value. It is built from the words of docs/behavior.md, not from
// parseBool, so the fuzz targets that read it are an independent oracle.
var boolWords = func() map[string]bool {
	m := map[string]bool{}
	for word, b := range map[string]bool{"true": true, "1": true, "yes": true, "on": true, "false": false, "0": false, "no": false, "off": false} {
		spellings := []string{""}
		for i := range len(word) {
			var next []string
			for _, p := range spellings {
				next = append(next, p+word[i:i+1])
				if c := word[i]; 'a' <= c && c <= 'z' {
					next = append(next, p+string(rune(c-'a'+'A')))
				}
			}
			spellings = next
		}
		for _, sp := range spellings {
			m[sp] = b
		}
	}
	return m
}()

// FuzzInt checks Int, read through an injected Lookup so any byte reaches
// it, against strconv.Atoi on the trimmed input: the parsed number when it
// parses, else the fallback.
func FuzzInt(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "0", "-1", "9999999999999999999999", "1.5", "1e3", " 7 ", "\xff", "7\x00", "42"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_FUZZ_INT": v})}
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
		if got := src.Int(K("ENVX_FUZZ_INT"), fallback); got != want {
			t.Errorf("Int(%q) = %d, want %d", v, got, want)
		}
	})
}

// FuzzDuration checks Duration, read through an injected Lookup, against
// time.ParseDuration on the trimmed input: the parsed duration when it
// parses, else the fallback.
func FuzzDuration(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "30s", "-1h", "1h30m", "30", "s", "999999h", "\t5m\n", "+0", "-0", "1s\x00", "1m"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_FUZZ_DUR": v})}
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
		if got := src.Duration(K("ENVX_FUZZ_DUR"), fallback); got != want {
			t.Errorf("Duration(%q) = %v, want %v", v, got, want)
		}
	})
}

// FuzzSecretPath drives KEY_FILE through an injected Source, so no fuzzed
// path reaches the filesystem, and checks five invariants for any value: a
// blank KEY_FILE refuses with ErrBlankSecretFilePath and opens nothing; a
// rejected path is never opened; the value behind "../" is rejected and
// never opened; no error carries KEY_FILE's value; and an opener error that
// holds the value reaches the caller only as ErrSecretFileUnreadable and its
// standard reason. The last two prefix the fuzzed value with a marker no envx
// message contains.
func FuzzSecretPath(f *testing.F) {
	silenceWarns(f)
	for _, s := range []string{"", "token", "dir", "/run/secrets/token", "../etc/passwd", "a/../../b", "//x", "x/", " ", "   ", "\t\n", "\u00a0"} {
		f.Add(s)
	}
	files := fstest.MapFS{
		"token": {Data: []byte("s3cret\n")},
		"dir/x": {Data: []byte("x")},
	}
	resolveWith := func(o *fakeOpener, path string) (SecretSource, []string, error) {
		env := map[string]string{"ENVX_FUZZ_SEC": "from-env", "ENVX_FUZZ_SEC_FILE": path}
		_, src, err := Source{Lookup: mapLookup(env), Open: o.Open}.SecretWithSource(K("ENVX_FUZZ_SEC"))
		return src, o.names, err
	}
	resolve := func(path string) (SecretSource, []string, error) {
		return resolveWith(&fakeOpener{files: files}, path)
	}
	// The marker must keep a clean name clean on every platform, so a marked
	// clean value reaches the opener.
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
		// "../" + p holds a ".." component whatever p is, so the rule must
		// refuse it before any open.
		if _, opened, err := resolve("../" + p); !errors.Is(err, ErrSecretFilePathRejected) || len(opened) != 0 {
			t.Errorf("KEY_FILE %q: err = %v, opened %q; want ErrSecretFilePathRejected and nothing opened", "../"+p, err, opened)
		}

		// No file is named marker+p, so the read always fails.
		_, _, err = resolve(marker + p)
		assertErrorOmits(t, err, "qzxv")

		// A hex name is one clean component on every platform, so the read
		// reaches the opener, which refuses it with an error holding the
		// marked value.
		name := "f" + hex.EncodeToString([]byte(p))
		refusing := &fakeOpener{openErr: func(string) error {
			return &fs.PathError{Op: "open", Path: marker + p, Err: fs.ErrPermission}
		}}
		_, opened, err = resolveWith(refusing, name)
		if !slices.Equal(opened, []string{name}) || !errors.Is(err, ErrSecretFileUnreadable) || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("KEY_FILE %q with a refusing opener: err = %v, opened %q; want ErrSecretFileUnreadable with fs.ErrPermission after one open", name, err, opened)
		}
		assertErrorOmits(t, err, "qzxv")
	})
}

// FuzzIntStrict checks IntStrict, and Int with a fallback, read through an
// injected Lookup, against strconv.Atoi on the trimmed input: blank is
// (0, false, nil), a number Atoi parses (n, true, nil), and anything else
// (0, false, err) whose fixed reason says out of range exactly when Atoi
// does.
func FuzzIntStrict(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "0", "-1", "9999999999999999999999", "1.5", " 7 ", "seven", "\xff", "+5", "7\x00", "-987654321"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		key := K("ENVX_FUZZ_INTSTRICT")
		src := Source{Lookup: mapLookup(map[string]string{key.String(): v})}
		n, ok, err := src.IntStrict(key)
		raw := strings.TrimSpace(v)
		want, perr := strconv.Atoi(raw)
		switch {
		case raw == "":
			if n != 0 || ok || err != nil {
				t.Fatalf("IntStrict(%q) = (%d, %v, %v), want (0, false, nil)", v, n, ok, err)
			}
		case perr != nil:
			reason := wantInt
			if errors.Is(perr, strconv.ErrRange) {
				reason = wantRange
			}
			if n != 0 || ok || err == nil || err.Error() != malformedMessage(key, reason) {
				t.Fatalf("IntStrict(%q) = (%d, %v, %v), want (0, false, %q)", v, n, ok, err, malformedMessage(key, reason))
			}
		case n != want || !ok || err != nil:
			t.Fatalf("IntStrict(%q) = (%d, %v, %v), want (%d, true, nil)", v, n, ok, err, want)
		}
		// The fallback differs from the parse, so a tolerant call that falls
		// back on a valid value fails.
		fallback := -987654321
		if perr == nil && want == fallback {
			fallback = 42
		}
		wantTolerant := want
		if raw == "" || perr != nil {
			wantTolerant = fallback
		}
		if got := src.Int(key, fallback); got != wantTolerant {
			t.Errorf("Int(%q, %d) = %d, want %d", v, fallback, got, wantTolerant)
		}
	})
}

// FuzzDurationStrict checks DurationStrict, and Duration with a fallback,
// read through an injected Lookup, against time.ParseDuration on the trimmed
// input.
func FuzzDurationStrict(f *testing.F) {
	silenceWarns(f)
	// The last seed parses to the first fallback, so the seeds run the swap to a second one.
	for _, s := range []string{"", "30s", "-1h", "1h30m", "30", "s", "999999h", "\t5m\n", "+0", "-0", " \t ", "1s\x00", "-987654321s"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_FUZZ_DURSTRICT": v})}
		d, ok, err := src.DurationStrict(K("ENVX_FUZZ_DURSTRICT"))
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
		if tolerant := src.Duration(K("ENVX_FUZZ_DURSTRICT"), fallback); tolerant != wantTolerant {
			t.Errorf("Duration(%q) = %v, want %v", v, tolerant, wantTolerant)
		}
	})
}
