package envx

import (
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSecretWithSource_reports_the_channel pins the whole point of this function: a
// caller must be able to tell WHICH channel supplied the value, because Secret's
// KEY_FILE-wins precedence means an environment variable the operator also set is
// silently ignored.
func TestSecretWithSource_reports_the_channel(t *testing.T) {
	t.Run("file wins over env and is reported as such", func(t *testing.T) {
		p := writeSecretFile(t, t.TempDir(), "secret", "from-file\n")
		t.Setenv("ENVX_SWS", "from-env")
		t.Setenv("ENVX_SWS_FILE", p)

		v, src, err := SecretWithSource(K("ENVX_SWS"))
		if err != nil {
			t.Fatalf("SecretWithSource = %v, want nil", err)
		}
		if v.Reveal() != "from-file" {
			t.Errorf("value = %q, want %q (file content minus its line ending, file wins)", v.Reveal(), "from-file")
		}
		if src != SecretSourceFile {
			t.Errorf("source = %q, want %q", src, SecretSourceFile)
		}
	})

	t.Run("env is reported when no file is configured", func(t *testing.T) {
		t.Setenv("ENVX_SWS", "from-env")
		unsetEnv(t, "ENVX_SWS_FILE")

		v, src, err := SecretWithSource(K("ENVX_SWS"))
		if err != nil {
			t.Fatalf("SecretWithSource = %v, want nil", err)
		}
		if v.Reveal() != "from-env" || src != SecretSourceEnv {
			t.Errorf("SecretWithSource = (%q, %q), want (%q, %q)", v.Reveal(), src, "from-env", SecretSourceEnv)
		}
	})

	t.Run("neither channel set reports SecretSourceNone with MissingError", func(t *testing.T) {
		unsetEnv(t, "ENVX_SWS")
		unsetEnv(t, "ENVX_SWS_FILE")

		_, src, err := SecretWithSource(K("ENVX_SWS"))
		if _, ok := errors.AsType[*MissingError](err); !ok {
			t.Errorf("SecretWithSource = %v, want *MissingError", err)
		}
		if src != SecretSourceNone {
			t.Errorf("source = %q, want %q", src, SecretSourceNone)
		}
	})
}

// secretCase is one KEY and KEY_FILE configuration. When file is set, KEY_FILE
// names a file holding *file and keyFile is not read.
type secretCase struct {
	key, keyFile envVar
	file         *string
}

// resolved is one SecretWithSource answer and the names the opener was asked
// to open, which only the injected mode records.
type resolved struct {
	err    error
	value  string
	source SecretSource
	opened []string
}

// secretModes are the two environments every resolution rule must hold in:
// the process, through the package-level call, and an injected Source.
var secretModes = []string{"process", "injected"}

// resolveIn runs SecretWithSource for c in mode.
func resolveIn(t *testing.T, mode string, key Key, c secretCase) resolved {
	t.Helper()
	keyFile := c.keyFile
	var r resolved
	switch mode {
	case "process":
		if c.file != nil {
			keyFile = present(writeSecretFile(t, t.TempDir(), "secret", *c.file))
		}
		c.key.apply(t, key)
		keyFile.apply(t, key.file())
		v, src, err := SecretWithSource(key)
		r = resolved{value: v.Reveal(), source: src, err: err}
	case "injected":
		o := &fakeOpener{files: fstest.MapFS{}}
		if c.file != nil {
			keyFile = present("token")
			o.files["token"] = &fstest.MapFile{Data: []byte(*c.file)}
		}
		env := map[string]string{}
		c.key.addTo(env, key)
		keyFile.addTo(env, key.file())
		v, src, err := Source{Lookup: mapLookup(env), Open: o.Open}.SecretWithSource(key)
		r = resolved{value: v.Reveal(), source: src, err: err, opened: o.names}
	default:
		t.Fatalf("unknown mode %q", mode)
	}
	return r
}

// TestSecretWithSource_resolves_every_KEY_FILE_state pins KEY_FILE's states as
// os.LookupEnv reports them (https://pkg.go.dev/os#LookupEnv). Absent selects
// KEY. Present selects the file channel whatever KEY holds, so a blank one,
// which Compose writes for an unset variable it interpolates
// (https://github.com/compose-spec/compose-spec/blob/main/12-interpolation.md),
// fails closed and opens nothing.
func TestSecretWithSource_resolves_every_KEY_FILE_state(t *testing.T) {
	key := K("ENVX_STATE")
	type want struct {
		err    error
		value  string
		source SecretSource
	}
	content := func(s string) *string { return &s }
	absentFile := []struct {
		name string
		key  envVar
		want want
	}{
		{name: "KEY absent", want: want{source: SecretSourceNone, err: errMissing}},
		{name: "KEY empty", key: present(""), want: want{source: SecretSourceEnv, err: ErrBlankSecret}},
		{name: "KEY set", key: present("from-env"), want: want{value: "from-env", source: SecretSourceEnv}},
		{name: "KEY blank", key: present(" \ufeff"), want: want{source: SecretSourceEnv, err: ErrBlankSecret}},
	}
	blankPath := want{source: SecretSourceFile, err: ErrBlankSecretFilePath}
	presentFile := []struct {
		name string
		c    secretCase
		want want
	}{
		{name: "KEY_FILE empty", c: secretCase{keyFile: present("")}, want: blankPath},
		{name: "KEY_FILE a space", c: secretCase{keyFile: present(" ")}, want: blankPath},
		{name: "KEY_FILE spaces", c: secretCase{keyFile: present("   ")}, want: blankPath},
		{name: "KEY_FILE a tab and a newline", c: secretCase{keyFile: present("\t\n")}, want: blankPath},
		{name: "KEY_FILE a no-break space", c: secretCase{keyFile: present("\u00a0")}, want: blankPath},
		{name: "KEY_FILE names a secret", c: secretCase{file: content("from-file\n")}, want: want{value: "from-file", source: SecretSourceFile}},
		{name: "KEY_FILE names an empty file", c: secretCase{file: content("")}, want: want{source: SecretSourceFile, err: ErrBlankSecret}},
		{name: "KEY_FILE names a whitespace file", c: secretCase{file: content(" \n\t")}, want: want{source: SecretSourceFile, err: ErrBlankSecret}},
	}
	check := func(t *testing.T, got resolved, w want) {
		t.Helper()
		assertSecretErr(t, got.err, w.err)
		if got.value != w.value || got.source != w.source {
			t.Errorf("SecretWithSource = (%q, %q), want (%q, %q)", got.value, got.source, w.value, w.source)
		}
	}
	for _, mode := range secretModes {
		for _, tc := range absentFile {
			t.Run(mode+": KEY_FILE absent, "+tc.name, func(t *testing.T) {
				got := resolveIn(t, mode, key, secretCase{key: tc.key})
				check(t, got, tc.want)
				if len(got.opened) != 0 {
					t.Errorf("opened %q with KEY_FILE absent", got.opened)
				}
			})
		}
		for _, tc := range presentFile {
			for _, k := range absentFile {
				t.Run(mode+": "+tc.name+", "+k.name, func(t *testing.T) {
					c := tc.c
					c.key = k.key
					got := resolveIn(t, mode, key, c)
					check(t, got, tc.want)
					if errors.Is(tc.want.err, ErrBlankSecretFilePath) && len(got.opened) != 0 {
						t.Errorf("opened %q for a blank KEY_FILE, want nothing opened", got.opened)
					}
				})
			}
		}
	}
}

// TestSecret_agrees_with_SecretWithSource pins that Secret answers the value and
// error SecretWithSource does, on a Source and at package level.
func TestSecret_agrees_with_SecretWithSource(t *testing.T) {
	p := writeSecretFile(t, t.TempDir(), "secret", "shared\n")
	for _, tc := range []struct {
		name      string
		key, file envVar
	}{
		{"file channel", present("ignored"), present(p)},
		{"env channel", present("plain"), envVar{}},
		{"neither", envVar{}, envVar{}},
		{"blank KEY_FILE", present("plain"), present("")},
		{"unreadable file", present("ignored"), present(filepath.Join(t.TempDir(), "nope"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.key.apply(t, K("ENVX_SWS"))
			tc.file.apply(t, K("ENVX_SWS_FILE"))

			wantV, _, wantErr := SecretWithSource(K("ENVX_SWS"))
			for name, got := range map[string]func() (string, error){
				"Secret":          func() (string, error) { v, err := Secret(K("ENVX_SWS")); return v.Reveal(), err },
				"Source{}.Secret": func() (string, error) { v, err := Source{}.Secret(K("ENVX_SWS")); return v.Reveal(), err },
			} {
				gotV, gotErr := got()
				if gotV != wantV.Reveal() {
					t.Errorf("%s = %q, SecretWithSource = %q; they must agree", name, gotV, wantV.Reveal())
				}
				if (gotErr == nil) != (wantErr == nil) || gotErr != nil && gotErr.Error() != wantErr.Error() {
					t.Errorf("%s err = %v, SecretWithSource err = %v; they must agree", name, gotErr, wantErr)
				}
				for _, target := range permittedCauses {
					if errors.Is(gotErr, target) != errors.Is(wantErr, target) {
						t.Errorf("%s err = %v, SecretWithSource err = %v; they disagree on errors.Is %v", name, gotErr, wantErr, target)
					}
				}
				_, gotMissing := errors.AsType[*MissingError](gotErr)
				if _, wantMissing := errors.AsType[*MissingError](wantErr); gotMissing != wantMissing {
					t.Errorf("%s err = %v, SecretWithSource err = %v; they disagree on errors.As *MissingError", name, gotErr, wantErr)
				}
			}
		})
	}
}

// The file channel answers the value as written, minus one trailing line ending, so it agrees with KEY.
func TestSecretWithSource_file_channel_returns_the_value_as_written(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		want    string
	}{
		"one trailing newline is removed":         {content: "s3cret\n", want: "s3cret"},
		"a CRLF line ending is removed":           {content: "s3cret\r\n", want: "s3cret"},
		"no line ending is fine":                  {content: "s3cret", want: "s3cret"},
		"only ONE line ending is removed":         {content: "s3cret\n\n", want: "s3cret\n"},
		"a bare CR is not a line ending here":     {content: "s3cret\r", want: "s3cret\r"},
		"trailing spaces are content":             {content: "s3cret  ", want: "s3cret  "},
		"leading spaces are content":              {content: "  s3cret", want: "  s3cret"},
		"edge spaces survive the line-ending cut": {content: " s3cret \n", want: " s3cret "},
		"a trailing tab is content":               {content: "s3cret\t", want: "s3cret\t"},
		"a leading newline is content":            {content: "\ns3cret\n", want: "\ns3cret"},
		"a non-breaking space is content":         {content: "s3cret\u00a0\n", want: "s3cret\u00a0"},
		"interior whitespace is untouched":        {content: "two words\n", want: "two words"},
	} {
		t.Run(name, func(t *testing.T) {
			p := writeSecretFile(t, t.TempDir(), "secret", tc.content)
			t.Setenv("ENVX_SWS", "")
			t.Setenv("ENVX_SWS_FILE", p)

			v, src, err := SecretWithSource(K("ENVX_SWS"))
			if err != nil {
				t.Fatalf("SecretWithSource(%q) = %v, want nil", tc.content, err)
			}
			if v.Reveal() != tc.want {
				t.Errorf("SecretWithSource(%q) = %q, want %q", tc.content, v.Reveal(), tc.want)
			}
			if src != SecretSourceFile {
				t.Errorf("source = %q, want %q", src, SecretSourceFile)
			}
		})
	}
}

// TestSecretWithSource_channels_agree_on_the_value is the property the trim rule
// exists to protect: a secret written to a file as one POSIX line, its bytes and a
// terminating newline (https://pubs.opengroup.org/onlinepubs/9699919799/basedefs/V1_chap03.html#tag_03_206),
// resolves to what KEY holds, a secret that itself ends in a newline included.
func TestSecretWithSource_channels_agree_on_the_value(t *testing.T) {
	for name, secret := range map[string]string{
		"plain":            "s3cret",
		"a leading space":  " leading",
		"a trailing space": "trailing ",
		"edge tabs":        "\ttab-edged\t",
		"an inner space":   "two words",
		"a no-break space": "with\u00a0nbsp",
		"a webhook URL":    "https://discord.com/api/webhooks/1/tok en",
		"a trailing LF":    "ends in a newline\n",
		"a trailing CRLF":  "ends in a CRLF\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := writeSecretFile(t, t.TempDir(), "secret", secret+"\n")
			t.Setenv("ENVX_SWS", secret)
			t.Setenv("ENVX_SWS_FILE", p)
			fromFile, src, err := SecretWithSource(K("ENVX_SWS"))
			if err != nil || src != SecretSourceFile {
				t.Fatalf("file channel = (%q, %q, %v), want (_, %q, nil)", fromFile, src, err, SecretSourceFile)
			}

			unsetEnv(t, "ENVX_SWS_FILE")
			fromEnv, src, err := SecretWithSource(K("ENVX_SWS"))
			if err != nil || src != SecretSourceEnv {
				t.Fatalf("env channel = (%q, %q, %v), want (_, %q, nil)", fromEnv, src, err, SecretSourceEnv)
			}

			if !fromFile.Equal(fromEnv) {
				t.Errorf("file channel = %q, env channel = %q; the same secret must resolve identically", fromFile.Reveal(), fromEnv.Reveal())
			}
		})
	}
}

// TestSecretWithSource_trailing_CR_is_kept_by_two_spellings pins how a secret
// that ends in a lone CR is written to a file. A POSIX LF after it makes the
// file end in CRLF, one line ending, which is cut whole; written with no line
// ending, or with a CRLF after it, the file answers what KEY holds.
func TestSecretWithSource_trailing_CR_is_kept_by_two_spellings(t *testing.T) {
	const secret = "ends in a CR\r"
	for name, content := range map[string]string{
		"no line ending":  secret,
		"a CRLF after it": secret + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENVX_SWS", secret)
			t.Setenv("ENVX_SWS_FILE", writeSecretFile(t, t.TempDir(), "secret", content))
			fromFile, src, err := SecretWithSource(K("ENVX_SWS"))
			if err != nil || src != SecretSourceFile {
				t.Fatalf("file channel = (%q, %q, %v), want (_, %q, nil)", fromFile.Reveal(), src, err, SecretSourceFile)
			}
			unsetEnv(t, "ENVX_SWS_FILE")
			fromEnv, _, err := SecretWithSource(K("ENVX_SWS"))
			if err != nil || !fromFile.Equal(fromEnv) || fromFile.Reveal() != secret {
				t.Errorf("file channel = %q, env channel = (%q, %v), want both %q", fromFile.Reveal(), fromEnv.Reveal(), err, secret)
			}
		})
	}
}

// ErrBlankSecret exists: a caller with an explicit opt-in for running without a
// secret has to apply that policy identically to both channels, and it can only do so if
// "the file you mounted is blank" is distinguishable from "the file is unusable" WITHOUT
// matching this package's error text.
func TestSecretWithSource_blank_file_is_a_distinct_sentinel(t *testing.T) {
	p := writeSecretFile(t, t.TempDir(), "blank", "  \n\t")
	t.Setenv("ENVX_SWS", "")
	t.Setenv("ENVX_SWS_FILE", p)

	_, src, err := SecretWithSource(K("ENVX_SWS"))
	assertSecretErr(t, err, ErrBlankSecret)
	if src != SecretSourceFile {
		t.Errorf("source = %q, want %q even on the error path", src, SecretSourceFile)
	}
}

// TestSecretWithSource_unreadable_file_keeps_the_channel pins that the source is
// meaningful on every error path. This is when it matters most: the caller needs to tell
// the operator that the environment variable they also set is NOT a fallback.
func TestSecretWithSource_unreadable_file_keeps_the_channel(t *testing.T) {
	t.Setenv("ENVX_SWS", "from-env")
	t.Setenv("ENVX_SWS_FILE", filepath.Join(t.TempDir(), "does-not-exist"))

	v, src, err := SecretWithSource(K("ENVX_SWS"))
	if err == nil {
		t.Fatalf("SecretWithSource(missing file) = %q, nil; want an error rather than the env fallback", v)
	}
	if !v.IsZero() {
		t.Errorf("value = %q, want empty: an unusable file must never fall back to the env value", v)
	}
	if src != SecretSourceFile {
		t.Errorf("source = %q, want %q", src, SecretSourceFile)
	}
}

// TestSecretWithSource_never_leaks_the_value pins the standing rule on every
// file error: errors name KEY_FILE, never KEY's value or the file path.
func TestSecretWithSource_never_leaks_the_value(t *testing.T) {
	p := writeSecretFile(t, t.TempDir(), "canary-blank", "   ")
	const sentinel = "sentinel-secret-value"
	t.Setenv("ENVX_SWS", sentinel)
	t.Setenv("ENVX_SWS_FILE", p)

	_, _, err := SecretWithSource(K("ENVX_SWS"))
	assertErrorOmits(t, err, sentinel)
	assertErrorOmits(t, err, "canary-blank")
	if !strings.Contains(err.Error(), "ENVX_SWS_FILE") {
		t.Errorf("error %q must name ENVX_SWS_FILE so the operator knows which variable to fix", err)
	}
}

// secretStates sets KEY and KEY_FILE in the process for each answer class the
// secret calls give: the two channels, absence, and every file failure.
func secretStates(t *testing.T) map[string]func(t *testing.T, key Key) {
	dir := t.TempDir()
	readable := writeSecretFile(t, dir, "token", "s3cret\n")
	blank := writeSecretFile(t, dir, "blank", " \n")
	big := writeSecretFile(t, dir, "big", strings.Repeat("s", MaxSecretFileBytes+1))
	set := func(k, f envVar) func(*testing.T, Key) {
		return func(t *testing.T, key Key) {
			k.apply(t, key)
			f.apply(t, key.file())
		}
	}
	return map[string]func(*testing.T, Key){
		"KEY set":                          set(present("from-env"), envVar{}),
		"neither set":                      set(envVar{}, envVar{}),
		"KEY empty":                        set(present(""), envVar{}),
		"a readable file":                  set(present("from-env"), present(readable)),
		"a blank KEY_FILE":                 set(present("from-env"), present(" ")),
		"an empty KEY_FILE":                set(present("from-env"), present("")),
		"a rejected path":                  set(present("from-env"), present("/run/secrets/../token")),
		"an absent file":                   set(present("from-env"), present(filepath.Join(dir, "nope"))),
		"a directory":                      set(present("from-env"), present(dir)),
		"a blank file":                     set(present("from-env"), present(blank)),
		"a blank KEY":                      set(present(" \ufeff"), envVar{}),
		"a file over 1 MiB":                set(present("from-env"), present(big)),
		"KEY_FILE alone set":               set(envVar{}, present(readable)),
		"KEY empty beside a readable file": set(present(""), present(readable)),
		"both empty":                       set(present(""), present("")),
	}
}

// secretCall is one secret call with no options; reads is false for the
// SecretFilePath forms, which read neither KEY nor the file.
type secretCall struct {
	call  func(Key)
	reads bool
}

var secretCalls = map[string]secretCall{
	"Secret":                  {func(k Key) { _, _ = Secret(k) }, true},
	"SecretWithSource":        {func(k Key) { _, _, _ = SecretWithSource(k) }, true},
	"SecretFilePath":          {func(k Key) { _, _, _ = SecretFilePath(k) }, false},
	"Source.Secret":           {func(k Key) { _, _ = Source{}.Secret(k) }, true},
	"Source.SecretWithSource": {func(k Key) { _, _, _ = Source{}.SecretWithSource(k) }, true},
	"Source.SecretFilePath":   {func(k Key) { _, _, _ = Source{}.SecretFilePath(k) }, false},
	"OptionalSecret":          {func(k Key) { _, _, _ = OptionalSecret(k) }, true},
	"Source.OptionalSecret":   {func(k Key) { _, _, _ = Source{}.OptionalSecret(k) }, true},
}

// TestSecret_calls_log_an_ignored_KEY_once pins envx.secret.key_ignored: a
// set KEY beside a set KEY_FILE is ignored, so each call that reads KEY logs
// it once at WARN, on success and on each file failure, naming both variables
// and no value. Over these private files every other state logs nothing, and
// SecretFilePath, which never reads KEY, never logs.
func TestSecret_calls_log_an_ignored_KEY_once(t *testing.T) {
	key := K("ENVX_IGNORED")
	for state, apply := range secretStates(t) {
		for name, c := range secretCalls {
			t.Run(state+": "+name, func(t *testing.T) {
				apply(t, key)
				_, keySet := os.LookupEnv(key.String())
				_, fileSet := os.LookupEnv(key.String() + "_FILE")
				rec := captureWarns(t)
				c.call(key)
				if !c.reads || !keySet || !fileSet {
					if len(rec.msgs) != 0 {
						t.Errorf("%s logged %q, want nothing logged", name, rec.msgs)
					}
					return
				}
				if len(rec.msgs) != 1 || rec.msgs[0] != "envx.secret.key_ignored" {
					t.Fatalf("%s logged %q, want envx.secret.key_ignored once", name, rec.msgs)
				}
				if rec.levels[0] != slog.LevelWarn {
					t.Errorf("level = %v, want WARN", rec.levels[0])
				}
				want := map[string]string{"key": "ENVX_IGNORED", "file_key": "ENVX_IGNORED_FILE"}
				if !maps.Equal(rec.attrs[0], want) {
					t.Errorf("attrs = %v, want %v and no value", rec.attrs[0], want)
				}
			})
		}
	}
}

// TestSecret_calls_warn_on_a_reachable_file pins the reach warning on every
// call that reads the file, and none from SecretFilePath, which opens nothing.
func TestSecret_calls_warn_on_a_reachable_file(t *testing.T) {
	unsetEnv(t, "ENVX_PF")
	p := reachableFile(t, 0o644)
	t.Setenv("ENVX_PF_FILE", p)
	reason := reachOf(t, p)
	for name, c := range secretCalls {
		t.Run(name, func(t *testing.T) {
			rec := captureWarns(t)
			c.call(K("ENVX_PF"))
			if !c.reads {
				if len(rec.msgs) != 0 {
					t.Errorf("%s logged %q, want nothing logged", name, rec.msgs)
				}
				return
			}
			wantReachable(t, rec, reason)
		})
	}
}

// TestSecret_missing_names_KEY pins the absence answer a caller aggregates
// into one startup failure: a *MissingError whose Key is KEY, not KEY_FILE,
// for KEY and KEY_FILE both unset, in the process and through an injected
// Source.
func TestSecret_missing_names_KEY(t *testing.T) {
	key := K("ENVX_ABSENT")
	for _, mode := range secretModes {
		t.Run(mode, func(t *testing.T) {
			got := resolveIn(t, mode, key, secretCase{})
			miss, ok := errors.AsType[*MissingError](got.err)
			if !ok {
				t.Fatalf("err = %v, want *MissingError", got.err)
			}
			if miss.Key != key {
				t.Errorf("MissingError.Key = %q, want %q", miss.Key, key)
			}
			if want := "required environment variable is missing: ENVX_ABSENT; set ENVX_ABSENT or ENVX_ABSENT_FILE"; got.err.Error() != want {
				t.Errorf("Error() = %q, want %q", got.err, want)
			}
		})
	}
}

// TestSecret_empty_KEY_is_blank pins that a KEY set to the empty string with
// KEY_FILE unset is ErrBlankSecret, never a *MissingError, so an app that
// reads a *MissingError as "no secret" never takes compose's AUTH_TOKEN:
// ${UNSET} for an absent secret. It holds in the process and through an
// injected Source.
func TestSecret_empty_KEY_is_blank(t *testing.T) {
	key := K("ENVX_EMPTY")
	for _, mode := range secretModes {
		t.Run(mode, func(t *testing.T) {
			const want = "secret ENVX_EMPTY: secret is blank (empty or only white space and default-ignorable characters); set ENVX_EMPTY to the secret, or ENVX_EMPTY_FILE to its file's path"
			got := resolveIn(t, mode, key, secretCase{key: present("")})
			src := Source{Lookup: mapLookup(map[string]string{key.String(): ""})}
			if mode == "process" {
				src = Source{} // resolveIn set KEY empty and KEY_FILE unset
			}
			_, serr := src.Secret(key)
			_, ok, oerr := src.OptionalSecret(key)
			for name, err := range map[string]error{"SecretWithSource": got.err, "Secret": serr, "OptionalSecret": oerr} {
				assertSecretErr(t, err, ErrBlankSecret)
				if err == nil || err.Error() != want {
					t.Errorf("%s Error() = %v, want %q", name, err, want)
				}
			}
			if ok {
				t.Error("OptionalSecret ok = true, want false")
			}
		})
	}
}

// TestSecret_KEY_channel_keeps_every_byte pins that a non-blank KEY is the
// secret as set: nothing is trimmed, so a caller that refuses edge whitespace
// sees the bytes it must judge.
func TestSecret_KEY_channel_keeps_every_byte(t *testing.T) {
	key := K("ENVX_RAW")
	for _, value := range []string{" tok ", "\ttok", "tok\n", "\ntok", "tok\r\n", "\ufefftok"} {
		for _, mode := range secretModes {
			t.Run(mode+": "+strconv.Quote(value), func(t *testing.T) {
				got := resolveIn(t, mode, key, secretCase{key: present(value)})
				if got.err != nil || got.value != value || got.source != SecretSourceEnv {
					t.Errorf("SecretWithSource = (%q, %q, %v), want (%q, %q, nil)", got.value, got.source, got.err, value, SecretSourceEnv)
				}
			})
		}
	}
}

// TestSecretFilePath answers the path KEY_FILE names after the checks Secret
// makes before it opens a file, and opens nothing. A blank or rejected value
// fails as Secret does, naming KEY_FILE but never its value.
func TestSecretFilePath(t *testing.T) {
	key := K("ENVX_SFP")
	abs := filepath.Join(t.TempDir(), "token")
	native := filepath.FromSlash
	for name, tc := range map[string]struct {
		keyFile envVar
		want    string
		wantOK  bool
		wantErr error
	}{
		"unset":                       {},
		"empty":                       {keyFile: present(""), wantErr: ErrBlankSecretFilePath},
		"whitespace only":             {keyFile: present(" \t"), wantErr: ErrBlankSecretFilePath},
		"an absolute path":            {keyFile: present(abs), want: abs, wantOK: true},
		"a relative path":             {keyFile: present(native("secrets/token")), want: native("secrets/token"), wantOK: true},
		"a dotted name is not a ..":   {keyFile: present(native("secrets/key..v2")), want: native("secrets/key..v2"), wantOK: true},
		"a traversal":                 {keyFile: present(native("/run/secrets/../canary-traversal")), wantErr: ErrSecretFilePathRejected},
		"an unclean spelling":         {keyFile: present(native("/run//secrets/canary-unclean")), wantErr: ErrSecretFilePathRejected},
		"a secret pasted as the path": {keyFile: present("https://discord.com/api/webhooks/1/canary-pasted"), wantErr: ErrSecretFilePathRejected},
	} {
		for _, mode := range secretModes {
			t.Run(mode+": "+name, func(t *testing.T) {
				t.Setenv(key.String(), "from-env")
				var got string
				var ok bool
				var err error
				o := &fakeOpener{}
				if mode == "process" {
					tc.keyFile.apply(t, key.file())
					got, ok, err = SecretFilePath(key)
				} else {
					env := map[string]string{key.String(): "from-env"}
					tc.keyFile.addTo(env, key.file())
					got, ok, err = Source{Lookup: mapLookup(env), Open: o.Open}.SecretFilePath(key)
				}
				if got != tc.want || ok != tc.wantOK {
					t.Errorf("SecretFilePath = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
				}
				assertSecretErr(t, err, tc.wantErr)
				if err != nil {
					assertErrorOmits(t, err, "canary-")
					assertErrorOmits(t, err, "from-env")
					if !strings.Contains(err.Error(), "ENVX_SFP_FILE") {
						t.Errorf("err = %q, want it to name ENVX_SFP_FILE", err)
					}
				}
				if len(o.names) != 0 {
					t.Errorf("SecretFilePath opened %q, want nothing opened", o.names)
				}
			})
		}
	}
}

// TestSecretFilePath_agrees_with_Secret pins that the path SecretFilePath
// accepts is the one Secret reads, so an app that reopens it gets the secret.
func TestSecretFilePath_agrees_with_Secret(t *testing.T) {
	p := writeSecretFile(t, t.TempDir(), "token", "s3cret\n")
	t.Setenv("ENVX_SFP_FILE", p)
	path, ok, err := SecretFilePath(K("ENVX_SFP"))
	if err != nil || !ok || path != p {
		t.Fatalf("SecretFilePath = (%q, %v, %v), want (%q, true, nil)", path, ok, err, p)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Secret(K("ENVX_SFP"))
	if err != nil || v.Reveal() != strings.TrimSuffix(string(data), "\n") {
		t.Errorf("Secret = (%q, %v), want the content of the path SecretFilePath answered", v.Reveal(), err)
	}
}
