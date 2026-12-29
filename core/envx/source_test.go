package envx

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/go/core/masked"
)

// TestSourceAgreesWithPackageGetters pins the documented identity: the zero
// Source, an explicit Source over os.LookupEnv, and the package-level getters
// are the same getters. Every family is compared on every input class
// (unset, empty, whitespace-only, valid, malformed), so the delegation cannot
// silently fork policy (trim rules, empty-equals-unset, error text) between
// the package level and the injected form.
func TestSourceAgreesWithPackageGetters(t *testing.T) {
	// Distinct keys per family so one value exercises each parser's own
	// valid/malformed classes; sharing one key would make "valid int" a
	// malformed bool and drown the table in warns.
	inputs := []struct {
		name string
		set  bool
		val  string
	}{
		{name: "unset"},
		{name: "empty", set: true, val: ""},
		{name: "whitespace only", set: true, val: "   "},
		{name: "bool spelling", set: true, val: " On "},
		{name: "int", set: true, val: " 7 "},
		{name: "duration", set: true, val: "90m"},
		{name: "malformed everywhere", set: true, val: "junk"},
	}
	sources := map[string]Source{
		"zero value":            {},
		"explicit os.LookupEnv": {Lookup: os.LookupEnv},
	}
	key := K("ENVX_TEST_SOURCE_PARITY")
	for _, tc := range inputs {
		for srcName, src := range sources {
			t.Run(tc.name+": "+srcName, func(t *testing.T) {
				captureWarns(t) // silence the tolerant family's malformed warns
				if tc.set {
					t.Setenv(key.String(), tc.val)
				}
				if got, want := src.String(key), String(key); got != want {
					t.Errorf("Source.String = %q, package String = %q", got, want)
				}
				if got, want := src.Bool(key, true), Bool(key, true); got != want {
					t.Errorf("Source.Bool = %v, package Bool = %v", got, want)
				}
				if got, want := src.Int(key, 42), Int(key, 42); got != want {
					t.Errorf("Source.Int = %d, package Int = %d", got, want)
				}
				if got, want := src.Duration(key, time.Minute), Duration(key, time.Minute); got != want {
					t.Errorf("Source.Duration = %v, package Duration = %v", got, want)
				}
				assertTripleAgrees(t, "BoolStrict", tripleOf(src.BoolStrict(key)), tripleOf(BoolStrict(key)))
				assertTripleAgrees(t, "IntStrict", tripleOf(src.IntStrict(key)), tripleOf(IntStrict(key)))
				assertTripleAgrees(t, "DurationStrict", tripleOf(src.DurationStrict(key)), tripleOf(DurationStrict(key)))
			})
		}
	}
}

// TestSource_secret_calls_agree_with_the_package_level pins the same identity
// for the secret calls, on every answer class: the zero Source, a Source over
// os.LookupEnv, and one that also opens through os.Open answer what the
// package-level calls do, errors by text included, since a regular file or a
// directory opens alike with or without the non-blocking flag.
func TestSource_secret_calls_agree_with_the_package_level(t *testing.T) {
	key := K("ENVX_PARITY")
	osOpen := func(name string) (fs.File, error) { return os.Open(name) }
	sources := map[string]Source{
		"zero value":                   {},
		"explicit os.LookupEnv":        {Lookup: os.LookupEnv},
		"os.LookupEnv and os.Open":     {Lookup: os.LookupEnv, Open: osOpen},
		"os.Open over the process env": {Open: osOpen},
	}
	errText := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	// classOf names the one class or the absence err matches, so the
	// sources must agree on errors.Is and errors.As as well as on the text.
	classOf := func(err error) string {
		if _, ok := errors.AsType[*MissingError](err); ok {
			return "missing"
		}
		for _, class := range secretClasses {
			if errors.Is(err, class) {
				return class.Error()
			}
		}
		return ""
	}
	type answer struct {
		value, source, err, class string
		path, pathErr, pathClass  string
		opt, optErr, optClass     string
		pathOK, optOK             bool
	}
	answerOf := func(sws func(Key) (masked.Secret, SecretSource, error), sfp func(Key) (string, bool, error),
		opt func(Key) (masked.Secret, bool, error),
	) answer {
		v, src, err := sws(key)
		path, ok, pathErr := sfp(key)
		o, optOK, optErr := opt(key)
		return answer{
			value: v.Reveal(), source: string(src), err: errText(err), class: classOf(err),
			path: path, pathOK: ok, pathErr: errText(pathErr), pathClass: classOf(pathErr),
			opt: o.Reveal(), optOK: optOK, optErr: errText(optErr), optClass: classOf(optErr),
		}
	}
	for state, apply := range secretStates(t) {
		for name, src := range sources {
			t.Run(state+": "+name, func(t *testing.T) {
				apply(t, key)
				want := answerOf(SecretWithSource, SecretFilePath, func(k Key) (masked.Secret, bool, error) { return OptionalSecret(k) })
				if got := answerOf(src.SecretWithSource, src.SecretFilePath, func(k Key) (masked.Secret, bool, error) { return src.OptionalSecret(k) }); got != want {
					t.Errorf("Source = %+v, package level = %+v", got, want)
				}
			})
		}
	}
}

// triple is a strict variant's full return, normalized for comparison across
// the Source and package forms.
type triple[T comparable] struct {
	value T
	ok    bool
	err   string // "" for nil; strict errors compare by text
}

// tripleOf normalizes one strict-variant return.
func tripleOf[T comparable](value T, ok bool, err error) triple[T] {
	tr := triple[T]{value: value, ok: ok}
	if err != nil {
		tr.err = err.Error()
	}
	return tr
}

// assertTripleAgrees reports any divergence between the Source and package
// forms of one strict variant.
func assertTripleAgrees[T comparable](t *testing.T, fn string, got, want triple[T]) {
	t.Helper()
	if got != want {
		t.Errorf("Source.%s = %+v, package %s = %+v", fn, got, fn, want)
	}
}

// TestSourceReadsThroughTheInjectedGetter pins the seam Source exists for
// (the lookup-parameterised main, run(os.Args, os.LookupEnv)): every family
// resolves through the injected function and never through the process
// environment, with the package semantics intact: empty equals unset, the
// parsers trim, the tolerant family warns through slog's default logger
// naming the key, and the strict family stays silent and value-safe.
func TestSourceReadsThroughTheInjectedGetter(t *testing.T) {
	env := map[string]string{
		"FAKE_STRING":   "value",
		"FAKE_BOOL":     " On ",
		"FAKE_INT":      " 7 ",
		"FAKE_DUR":      "90m",
		"FAKE_EMPTY":    "",
		"FAKE_BAD_INT":  " 5x ",
		"FAKE_BAD_BOOL": "ture",
	}
	src := Source{Lookup: mapLookup(env)}

	// The process environment holds a conflicting value: reading it instead
	// of the fake would be a visible wrong answer, not a silent coincidence.
	t.Setenv("FAKE_STRING", "from-process-env")

	rec := captureWarns(t)
	if got := src.String(K("FAKE_STRING")); got != "value" {
		t.Errorf("String = %q, want the injected source's %q", got, "value")
	}
	if got := cmp.Or(src.String(K("FAKE_UNSET")), "fb"); got != "fb" {
		t.Errorf("cmp.Or(String(unset), \"fb\") = %q, want the fallback", got)
	}
	if got := cmp.Or(src.String(K("FAKE_EMPTY")), "fb"); got != "fb" {
		t.Errorf("cmp.Or(String(empty), \"fb\") = %q, want the fallback: empty equals unset through an injected source too", got)
	}
	if got := src.Bool(K("FAKE_BOOL"), false); !got {
		t.Error("Bool = false, want the injected ' On ' parsed true (trim + tolerant spellings apply)")
	}
	if got := src.Int(K("FAKE_INT"), 42); got != 7 {
		t.Errorf("Int = %d, want the injected 7", got)
	}
	if got := src.Duration(K("FAKE_DUR"), time.Second); got != 90*time.Minute {
		t.Errorf("Duration = %v, want the injected 90m", got)
	}
	if len(rec.msgs) != 0 {
		t.Errorf("well-formed reads logged: %v", rec.msgs)
	}

	// Tolerant family: one Warn per malformed read, naming the key.
	if got := src.Int(K("FAKE_BAD_INT"), 42); got != 42 {
		t.Errorf("Int(malformed) = %d, want the fallback", got)
	}
	if rec.count("envx.value.malformed") != 1 {
		t.Errorf("warns = %d, want exactly 1: %v", rec.count("envx.value.malformed"), rec.msgs)
	}
	if len(rec.keys) != 1 || rec.keys[0] != "FAKE_BAD_INT" {
		t.Errorf("warn key attrs = %v, want [FAKE_BAD_INT]", rec.keys)
	}

	// Strict family: silent, and the error names the key, never the value,
	// the same contract as over the process environment.
	_, ok, err := src.IntStrict(K("FAKE_BAD_INT"))
	if ok || err == nil {
		t.Fatalf("IntStrict = (_, %v, %v), want a strict error", ok, err)
	}
	if got, want := err.Error(), malformedMessage(K("FAKE_BAD_INT"), wantInt); got != want {
		t.Errorf("IntStrict error = %q, want %q", got, want)
	}
	_, _, berr := src.BoolStrict(K("FAKE_BAD_BOOL"))
	if berr == nil {
		t.Fatal("BoolStrict = nil error for a malformed value")
	}
	if strings.Contains(berr.Error(), "ture") {
		t.Errorf("BoolStrict error echoes the value through an injected source: %v", berr)
	}
	if len(rec.msgs) != 1 {
		t.Errorf("strict variants logged: %v", rec.msgs)
	}
}

// Source.Require must behave exactly as the package-level Require, through an
// injected lookup: an app's run(args, lookupenv) seam requires its mandatory
// variables through the same Source it reads everything else from. Require's
// documented rule treats absent and empty alike, and does not trim.
func TestSourceRequire(t *testing.T) {
	env := map[string]string{"AUTH_TOKEN": "tok", "EMPTY": "", "SPACES": "  "}
	src := Source{Lookup: mapLookup(env)}
	for key, want := range map[Key]string{K("AUTH_TOKEN"): "tok", K("SPACES"): "  "} {
		got, err := src.Require(key)
		if err != nil || got != want {
			t.Errorf("Source.Require(%q) = (%q, %v), want (%q, nil)", key, got, err, want)
		}
	}
	for _, key := range []Key{K("ABSENT"), K("EMPTY")} {
		_, err := src.Require(key)
		miss, ok := errors.AsType[*MissingError](err)
		if !ok || miss.Key != key {
			t.Errorf("Source.Require(%q) error = %v, want *MissingError{Key: %q}", key, err, key)
		}
	}
}

// sourceAnswers is every Source call's answer for the isolation test's keys.
type sourceAnswers struct {
	str        string
	secret     string
	secretPath string
	source     SecretSource
	dur        time.Duration
	num        int
	boolean    bool
	boolOK     bool
	numOK      bool
	durOK      bool
	required   bool
	pathOK     bool
}

// readEverything calls every Source method once. An error other than the
// *MissingError of an absent value fails the test.
func readEverything(t *testing.T, src Source) sourceAnswers {
	t.Helper()
	var a sourceAnswers
	a.str = src.String(K("ISO_STR"))
	strict := func(err error) {
		t.Helper()
		if err != nil {
			t.Errorf("strict getter err = %v, want nil", err)
		}
	}
	var err error
	a.boolean, a.boolOK, err = src.BoolStrict(K("ISO_BOOL"))
	strict(err)
	a.num, a.numOK, err = src.IntStrict(K("ISO_INT"))
	strict(err)
	a.dur, a.durOK, err = src.DurationStrict(K("ISO_DUR"))
	strict(err)
	if got := src.Bool(K("ISO_BOOL"), false); got != a.boolean {
		t.Errorf("Bool = %v, BoolStrict = %v", got, a.boolean)
	}
	if got := src.Int(K("ISO_INT"), 0); got != a.num {
		t.Errorf("Int = %d, IntStrict = %d", got, a.num)
	}
	if got := src.Duration(K("ISO_DUR"), 0); got != a.dur {
		t.Errorf("Duration = %v, DurationStrict = %v", got, a.dur)
	}
	_, err = src.Require(K("ISO_STR"))
	a.required = err == nil
	v, source, err := src.SecretWithSource(K("ISO_SEC"))
	if _, missing := errors.AsType[*MissingError](err); err != nil && !missing {
		t.Errorf("SecretWithSource err = %v, want nil or *MissingError", err)
	}
	a.secret, a.source = v.Reveal(), source
	a.secretPath, a.pathOK, err = src.SecretFilePath(K("ISO_SEC"))
	if err != nil {
		t.Errorf("SecretFilePath err = %v, want nil", err)
	}
	return a
}

// TestSource_injected_environment_never_reads_the_process ports caarlos0/env
// v11.3.1's TestEnvBleed (https://github.com/caarlos0/env/pull/353), the fix
// for a custom environment merged with the process one: the process holds a
// value for every key, and an injected Source must answer from its own
// environment alone, through every getter and the secret calls, and open
// files through its own Open alone.
func TestSource_injected_environment_never_reads_the_process(t *testing.T) {
	procFile := writeSecretFile(t, t.TempDir(), "proc-secret", "from-process-file\n")
	t.Setenv("ISO_STR", "process")
	t.Setenv("ISO_BOOL", "true")
	t.Setenv("ISO_INT", "101")
	t.Setenv("ISO_DUR", "101s")
	t.Setenv("ISO_SEC", "from-process")
	t.Setenv("ISO_SEC_FILE", procFile)
	absent := sourceAnswers{source: SecretSourceNone}

	t.Run("the zero Source reads the process", func(t *testing.T) {
		want := sourceAnswers{
			str: "process", boolean: true, boolOK: true, num: 101, numOK: true, dur: 101 * time.Second, durOK: true,
			required: true, secret: "from-process-file", source: SecretSourceFile, secretPath: procFile, pathOK: true,
		}
		if got := readEverything(t, Source{}); got != want {
			t.Errorf("Source{} = %+v, want %+v", got, want)
		}
	})

	t.Run("an empty injected environment answers absent", func(t *testing.T) {
		o := &fakeOpener{}
		if got := readEverything(t, Source{Lookup: mapLookup(map[string]string{}), Open: o.Open}); got != absent {
			t.Errorf("Source{empty} = %+v, want %+v", got, absent)
		}
		if len(o.names) != 0 {
			t.Errorf("opened %q with no KEY_FILE in the injected environment", o.names)
		}
	})

	t.Run("injected values win over the process", func(t *testing.T) {
		o := &fakeOpener{files: fstest.MapFS{"iso": {Data: []byte("from-injected-file\n")}}}
		env := map[string]string{
			"ISO_STR": "202", "ISO_BOOL": "false", "ISO_INT": "202", "ISO_DUR": "202s",
			"ISO_SEC": "from-injected", "ISO_SEC_FILE": "iso",
		}
		want := sourceAnswers{
			str: "202", boolean: false, boolOK: true, num: 202, numOK: true, dur: 202 * time.Second, durOK: true,
			required: true, secret: "from-injected-file", source: SecretSourceFile,
			secretPath: "iso", pathOK: true,
		}
		if got := readEverything(t, Source{Lookup: mapLookup(env), Open: o.Open}); got != want {
			t.Errorf("Source{injected} = %+v, want %+v", got, want)
		}
		if len(o.names) != 1 || o.names[0] != "iso" {
			t.Errorf("opened %q, want only iso", o.names)
		}
	})

	t.Run("an injected environment without these keys answers absent", func(t *testing.T) {
		if got := readEverything(t, Source{Lookup: mapLookup(map[string]string{"BAR": "202"})}); got != absent {
			t.Errorf("Source{BAR only} = %+v, want %+v", got, absent)
		}
	})

	t.Run("an injected Open never falls back to the filesystem", func(t *testing.T) {
		o := &fakeOpener{files: fstest.MapFS{}}
		src := Source{Lookup: mapLookup(map[string]string{"ISO_SEC_FILE": procFile}), Open: o.Open}
		v, err := src.Secret(K("ISO_SEC"))
		assertSecretErr(t, err, ErrSecretFileUnreadable)
		if !errors.Is(err, fs.ErrNotExist) || !v.IsZero() {
			t.Errorf("Secret = (%q, %v), want the injected opener's fs.ErrNotExist, not the real file", v.Reveal(), err)
		}
	})
}

// TestSource_secret_calls_read_each_variable_once pins the read contract
// Source.Lookup documents: a secret call reads KEY and KEY_FILE once each and
// both before it opens anything, and SecretFilePath reads KEY_FILE alone, so
// a Lookup answering from one stable environment gives one consistent answer.
func TestSource_secret_calls_read_each_variable_once(t *testing.T) {
	key := K("ENVX_ONCE")
	states := map[string]map[string]string{
		"neither set":      {},
		"KEY set":          {"ENVX_ONCE": "from-env"},
		"a readable file":  {"ENVX_ONCE": "from-env", "ENVX_ONCE_FILE": "token"},
		"a blank KEY_FILE": {"ENVX_ONCE": "from-env", "ENVX_ONCE_FILE": " "},
		"a rejected path":  {"ENVX_ONCE_FILE": "../token"},
		"an absent file":   {"ENVX_ONCE_FILE": "nope"},
	}
	calls := map[string]struct {
		call     func(Source)
		readsKey bool
	}{
		"Secret":           {call: func(s Source) { _, _ = s.Secret(key) }, readsKey: true},
		"SecretWithSource": {call: func(s Source) { _, _, _ = s.SecretWithSource(key) }, readsKey: true},
		"SecretFilePath":   {call: func(s Source) { _, _, _ = s.SecretFilePath(key) }},
		"OptionalSecret":   {call: func(s Source) { _, _, _ = s.OptionalSecret(key) }, readsKey: true},
	}
	for state, env := range states {
		for name, c := range calls {
			t.Run(state+": "+name, func(t *testing.T) {
				var events []string
				lookup := func(k string) (string, bool) {
					events = append(events, "read "+k)
					v, ok := env[k]
					return v, ok
				}
				o := &fakeOpener{files: fstest.MapFS{"token": {Data: []byte("s3cret\n")}}}
				open := func(name string) (fs.File, error) {
					events = append(events, "open")
					return o.Open(name)
				}
				c.call(Source{Lookup: lookup, Open: open})

				// KEY, then KEY_FILE, then the open when a usable path is set;
				// SecretFilePath reads KEY_FILE alone and opens nothing.
				var want []string
				if c.readsKey {
					want = append(want, "read ENVX_ONCE")
				}
				want = append(want, "read ENVX_ONCE_FILE")
				if c.readsKey && (state == "a readable file" || state == "an absent file") {
					want = append(want, "open")
				}
				if !slices.Equal(events, want) {
					t.Errorf("events = %q, want %q", events, want)
				}
			})
		}
	}
}

// TestSource_Lookup_breaking_the_LookupEnv_contract_panics pins the answer to
// a Lookup reporting a value with ok false, which os.LookupEnv never does
// (https://pkg.go.dev/os#LookupEnv): a panic on first use naming the key and
// the fix, never the value, as a malformed Key panics. Read as absent, such a
// KEY_FILE would let the secret calls fall through to KEY.
func TestSource_Lookup_breaking_the_LookupEnv_contract_panics(t *testing.T) {
	lying := func(name string) Source {
		return Source{Lookup: func(k string) (string, bool) {
			if k == name {
				return "canary-value", false
			}
			return "", false
		}}
	}
	for name, read := range map[string]func(Source){
		"Secret":         func(s Source) { _, _ = s.Secret(K("ENVX_LIE")) },
		"SecretFilePath": func(s Source) { _, _, _ = s.SecretFilePath(K("ENVX_LIE")) },
	} {
		t.Run(name+" on KEY_FILE", func(t *testing.T) {
			mustPanicWith(t, "envx: Source.Lookup answered ENVX_LIE_FILE with a value and ok false; answer ok true for a present variable, as os.LookupEnv does",
				func() { read(lying("ENVX_LIE_FILE")) })
		})
	}
	for name, read := range map[string]func(Source){
		"SecretWithSource": func(s Source) { _, _, _ = s.SecretWithSource(K("ENVX_LIE")) },
		"String":           func(s Source) { _ = s.String(K("ENVX_LIE")) },
		"Require":          func(s Source) { _, _ = s.Require(K("ENVX_LIE")) },
	} {
		t.Run(name+" on KEY", func(t *testing.T) {
			mustPanicWith(t, "envx: Source.Lookup answered ENVX_LIE with a value and ok false; answer ok true for a present variable, as os.LookupEnv does",
				func() { read(lying("ENVX_LIE")) })
		})
	}
}

// TestCallbackPanicsAreEnvxText pins the callback contract Source and
// Proxy document: a panic in an app callback is raised again as envx's own
// fixed text naming the callback, never the payload, which can hold a value.
// Each case panics explicitly: a case that panics by a nil dereference raises
// a hardware exception, which Go 1.27.5 on some Windows hosts turns into a
// fatal error on a small goroutine stack (https://go.dev/issue/81238).
func TestCallbackPanicsAreEnvxText(t *testing.T) {
	const payload = "c4n4ry-payload"
	env := mapLookup(map[string]string{"ENVX_CB_FILE": "token"})
	files := fstest.MapFS{"token": {Data: []byte("s3cret\n")}}
	opener := func(o *fakeOpener) func(string) (fs.File, error) { o.files = files; return o.Open }
	secret := func(s Source) func() { return func() { _, _ = s.Secret(K("ENVX_CB")) } }
	for name, tc := range map[string]struct {
		call func()
		want string
	}{
		"Lookup": {secret(Source{Lookup: func(string) (string, bool) { panic(payload) }}), "envx: Source.Lookup panicked"},
		"Open":   {secret(Source{Lookup: env, Open: func(string) (fs.File, error) { panic(payload) }}), "envx: Source.Open panicked"},
		"Stat": {
			secret(Source{Lookup: env, Open: opener(&fakeOpener{statErr: func(string) error { panic(payload) }})}),
			"envx: the secret file's Stat panicked",
		},
		"Read": {
			secret(Source{Lookup: env, Open: opener(&fakeOpener{read: func(string, []byte) (int, error) { panic(payload) }})}),
			"envx: the secret file's Read panicked",
		},
		"Close": {secret(Source{Lookup: env, Open: func(name string) (fs.File, error) {
			f, err := files.Open(name)
			return panicCloseFile{f}, err
		}}), "envx: the secret file's Close panicked"},
		"Close's error": {
			secret(Source{Lookup: env, Open: opener(&fakeOpener{closeErr: panicError{}})}),
			"envx: an error's Is, As or Unwrap panicked",
		},
		"an error's Unwrap": {
			secret(Source{Lookup: env, Open: func(string) (fs.File, error) { return nil, panicError{} }}),
			"envx: an error's Is, As or Unwrap panicked",
		},
		"an error's As": {
			secret(Source{Lookup: env, Open: func(string) (fs.File, error) { return nil, panicAsError{} }}),
			"envx: an error's Is, As or Unwrap panicked",
		},
		"an error's Is": {
			secret(Source{Lookup: env, Open: func(string) (fs.File, error) { return nil, panicIsError{} }}),
			"envx: an error's Is, As or Unwrap panicked",
		},
		"Mode": {
			secret(Source{Lookup: env, Open: infoOpener(files, panicInfo{panicMode: true})}),
			"envx: the secret file's Mode panicked",
		},
		"Size": {
			secret(Source{Lookup: env, Open: infoOpener(files, panicInfo{panicSize: true})}),
			"envx: the secret file's Size panicked",
		},
		"panic(nil)": {
			secret(Source{Lookup: func(string) (string, bool) { panic(nil) }}),
			"envx: Source.Lookup panicked",
		},
		"Proxy's build": {func() {
			_, _ = Source{Lookup: env}.Proxy(func(string, string, string) (int, error) { panic(payload) })
		}, "envx: Proxy's build panicked"},
	} {
		t.Run(name, func(t *testing.T) {
			mustPanicWith(t, tc.want, tc.call)
		})
	}
}

// TestNonRegularFileSizeIsNeverRead pins the order of the FileInfo calls: a
// file that is not regular is refused before Size, so an app FileInfo whose
// Size is broken for a directory still gets ErrSecretFileUnreadable.
func TestNonRegularFileSizeIsNeverRead(t *testing.T) {
	files := fstest.MapFS{"token": {Data: []byte("s3cret\n")}}
	src := Source{
		Lookup: mapLookup(map[string]string{"ENVX_DIR_FILE": "token"}),
		Open:   infoOpener(files, panicInfo{mode: fs.ModeDir, panicSize: true}),
	}
	_, err := src.Secret(K("ENVX_DIR"))
	if !errors.Is(err, ErrSecretFileUnreadable) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("err = %v, want ErrSecretFileUnreadable for a file that is not regular", err)
	}
}

// TestCallbackGoexitEndsOnlyItsGoroutine pins that a runtime.Goexit in a
// callback ends the calling goroutine as Go does, with no envx panic and no
// return to the getter.
func TestCallbackGoexitEndsOnlyItsGoroutine(t *testing.T) {
	done, returned := make(chan struct{}), false
	go func() {
		defer close(done)
		Source{Lookup: func(string) (string, bool) { runtime.Goexit(); return "", false }}.String(K("ENVX_GOEXIT"))
		returned = true
	}()
	<-done
	if returned {
		t.Error("the getter returned after its Lookup called runtime.Goexit")
	}
}

// crashCase names the subprocess case of TestCrashOutputHoldsNoPayload.
const crashCase = "ENVX_TEST_CRASH_CASE"

// TestCrashOutputHoldsNoPayload runs callback panics nobody recovers in a
// subprocess and reads its crash output, which an in-test recover cannot
// see: the fixed envx texts appear, and no payload does, not even through a
// "[recovered]" chain. A Read panic whose deferred Close also panics prints
// both fixed texts; a panic(nil) under GODEBUG=panicnil=1 still counts as a
// panic.
func TestCrashOutputHoldsNoPayload(t *testing.T) {
	files := fstest.MapFS{"token": {Data: []byte("s3cret\n")}}
	cases := map[string]struct {
		run     func()
		godebug string
		want    []string
	}{
		"read-and-close": {
			run: func() {
				_, _ = Source{
					Lookup: mapLookup(map[string]string{"ENVX_CRASH_FILE": "token"}),
					Open: func(name string) (fs.File, error) {
						f, err := files.Open(name)
						return panicReadCloseFile{f}, err
					},
				}.Secret(K("ENVX_CRASH"))
			},
			want: []string{"envx: the secret file's Read panicked", "envx: the secret file's Close panicked"},
		},
		"panicnil": {
			run: func() {
				Source{Lookup: func(string) (string, bool) { panic(nil) }}.String(K("ENVX_CRASH"))
			},
			godebug: "panicnil=1",
			want:    []string{"envx: Source.Lookup panicked"},
		},
	}
	if name := os.Getenv(crashCase); name != "" {
		cases[name].run()
		return
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashOutputHoldsNoPayload$", "-test.count=1")
			cmd.Env = append(os.Environ(), crashCase+"="+name, "GODEBUG="+tc.godebug)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the subprocess did not crash:\n%s", out)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(out), w) {
					t.Errorf("crash output lacks %q:\n%s", w, out)
				}
			}
			if strings.Contains(string(out), "c4n4ry") {
				t.Errorf("crash output carries a payload:\n%s", out)
			}
		})
	}
}

// panicReadCloseFile is an app file whose Read and Close both panic, each
// with its own payload.
type panicReadCloseFile struct{ fs.File }

func (panicReadCloseFile) Read([]byte) (int, error) { panic("c4n4ry-read") }
func (panicReadCloseFile) Close() error             { panic("c4n4ry-close") }

// panicInfo is an app FileInfo of mode whose Mode or Size can panic.
type panicInfo struct {
	fs.FileInfo
	mode                 fs.FileMode
	panicMode, panicSize bool
}

func (i panicInfo) Mode() fs.FileMode {
	if i.panicMode {
		panic("c4n4ry-payload")
	}
	return i.mode
}

func (i panicInfo) Size() int64 {
	if i.panicSize {
		panic("c4n4ry-payload")
	}
	return 1
}

// infoFile is an app file whose Stat answers info.
type infoFile struct {
	fs.File
	info fs.FileInfo
}

func (f infoFile) Stat() (fs.FileInfo, error) { return f.info, nil }

// infoOpener opens files' entries as infoFiles answering info.
func infoOpener(files fs.FS, info fs.FileInfo) func(string) (fs.File, error) {
	return func(name string) (fs.File, error) {
		f, err := files.Open(name)
		return infoFile{f, info}, err
	}
}

// panicAsError is an app error whose As panics.
type panicAsError struct{}

func (panicAsError) Error() string { return "panic as error" }
func (panicAsError) As(any) bool   { panic("c4n4ry-payload") }

// panicIsError is an app error whose Is panics.
type panicIsError struct{}

func (panicIsError) Error() string { return "panic is error" }
func (panicIsError) Is(error) bool { panic("c4n4ry-payload") }

// panicCloseFile is an app file whose Close panics.
type panicCloseFile struct{ fs.File }

func (panicCloseFile) Close() error { panic("c4n4ry-payload") }

// panicError is an app error whose Unwrap panics, as a nil *fs.PathError's
// does.
type panicError struct{}

func (panicError) Error() string { return "panic error" }
func (panicError) Unwrap() error { panic("c4n4ry-payload") }
