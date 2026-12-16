package envx

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// TestOptionalSecret_outcomes pins OptionalSecret's three answers: KEY and
// KEY_FILE both unset is (zero, false, nil); a set secret is (value, true,
// nil); and a variable that is set but empty or unusable is an error, so a
// compose ${UNSET} or a configured mount that fails never reads as "none".
func TestOptionalSecret_outcomes(t *testing.T) {
	const key Key = "ENVX_OPT"
	type want struct {
		err   error
		value string
		ok    bool
	}
	absent := want{}
	cases := []struct {
		name    string
		env     map[string]string
		openErr error
		want    want
	}{
		{name: "both unset", env: map[string]string{}, want: absent},
		{name: "KEY empty", env: map[string]string{"ENVX_OPT": ""}, want: want{err: ErrBlankSecret}},
		{name: "KEY_FILE empty", env: map[string]string{"ENVX_OPT_FILE": ""}, want: want{err: ErrBlankSecretFilePath}},
		{name: "both empty", env: map[string]string{"ENVX_OPT": "", "ENVX_OPT_FILE": ""}, want: want{err: ErrBlankSecretFilePath}},
		{name: "KEY empty, KEY_FILE names a secret", env: map[string]string{"ENVX_OPT": "", "ENVX_OPT_FILE": "token"}, want: want{value: "s3cret", ok: true}},
		{name: "KEY set", env: map[string]string{"ENVX_OPT": "from-env"}, want: want{value: "from-env", ok: true}},
		{name: "KEY_FILE names a secret", env: map[string]string{"ENVX_OPT_FILE": "token"}, want: want{value: "s3cret", ok: true}},
		{name: "KEY_FILE names a missing file", env: map[string]string{"ENVX_OPT_FILE": "nope"}, want: want{err: ErrSecretFileUnreadable}},
		{name: "KEY_FILE refused by the opener", env: map[string]string{"ENVX_OPT_FILE": "token"}, openErr: fs.ErrPermission, want: want{err: ErrSecretFileUnreadable}},
		{name: "KEY_FILE a space", env: map[string]string{"ENVX_OPT_FILE": " "}, want: want{err: ErrBlankSecretFilePath}},
		{name: "KEY set, KEY_FILE empty", env: map[string]string{"ENVX_OPT": "from-env", "ENVX_OPT_FILE": ""}, want: want{err: ErrBlankSecretFilePath}},
		{name: "KEY_FILE a rejected path", env: map[string]string{"ENVX_OPT_FILE": "../token"}, want: want{err: ErrSecretFilePathRejected}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := &fakeOpener{files: fstest.MapFS{"token": {Data: []byte("s3cret\n")}}}
			if tc.openErr != nil {
				o.openErr = func(string) error { return tc.openErr }
			}
			v, ok, err := Source{Lookup: mapLookup(tc.env), Open: o.Open}.OptionalSecret(key)
			assertSecretErr(t, err, tc.want.err)
			if v.Reveal() != tc.want.value || ok != tc.want.ok {
				t.Errorf("OptionalSecret = (%q, %v), want (%q, %v)", v.Reveal(), ok, tc.want.value, tc.want.ok)
			}
		})
	}
}

// TestOptionalSecret_reads_the_process pins the package-level form over the
// process environment and the real filesystem: unset is absent, a file is
// read, and a KEY_FILE naming a file that does not exist is an error.
func TestOptionalSecret_reads_the_process(t *testing.T) {
	const key Key = "ENVX_OPT_PROC"
	t.Run("unset", func(t *testing.T) {
		unsetEnv(t, string(key))
		unsetEnv(t, string(key)+"_FILE")
		v, ok, err := OptionalSecret(key)
		if err != nil || ok || !v.IsZero() {
			t.Errorf("OptionalSecret = (%q, %v, %v), want (zero, false, nil)", v.Reveal(), ok, err)
		}
	})
	t.Run("a file", func(t *testing.T) {
		unsetEnv(t, string(key))
		t.Setenv(string(key)+"_FILE", writeSecretFile(t, t.TempDir(), "secret", "from-file\n"))
		v, ok, err := OptionalSecret(key)
		if err != nil || !ok || v.Reveal() != "from-file" {
			t.Errorf("OptionalSecret = (%q, %v, %v), want (%q, true, nil)", v.Reveal(), ok, err, "from-file")
		}
	})
	t.Run("a missing file", func(t *testing.T) {
		unsetEnv(t, string(key))
		t.Setenv(string(key)+"_FILE", filepath.Join(t.TempDir(), "nope"))
		v, ok, err := OptionalSecret(key)
		assertSecretErr(t, err, ErrSecretFileUnreadable)
		if !errors.Is(err, fs.ErrNotExist) || ok || !v.IsZero() {
			t.Errorf("OptionalSecret = (%q, %v, %v), want (zero, false, fs.ErrNotExist)", v.Reveal(), ok, err)
		}
	})
}

// TestOptionalSecret_agrees_with_Secret pins "every other outcome is
// Secret's": in each state but absence, OptionalSecret answers Secret's value
// and error, with ok true exactly when Secret succeeds.
func TestOptionalSecret_agrees_with_Secret(t *testing.T) {
	const key Key = "ENVX_OPT_AGREE"
	for state, apply := range secretStates(t) {
		t.Run(state, func(t *testing.T) {
			apply(t, key)
			want, wantErr := Secret(key)
			got, ok, err := OptionalSecret(key)
			if _, missing := errors.AsType[*MissingError](wantErr); missing {
				if state == "KEY empty" { // set but empty fails closed here only
					assertSecretErr(t, err, ErrBlankSecret)
					if ok || !got.IsZero() {
						t.Errorf("OptionalSecret = (%q, %v), want (zero, false)", got.Reveal(), ok)
					}
					return
				}
				if err != nil || ok || !got.IsZero() {
					t.Errorf("OptionalSecret = (%q, %v, %v), want (zero, false, nil) where Secret is a *MissingError", got.Reveal(), ok, err)
				}
				return
			}
			if got.Reveal() != want.Reveal() || ok != (wantErr == nil) {
				t.Errorf("OptionalSecret = (%q, %v), Secret = (%q, %v)", got.Reveal(), ok, want.Reveal(), wantErr)
			}
			if (err == nil) != (wantErr == nil) || err != nil && err.Error() != wantErr.Error() {
				t.Errorf("OptionalSecret err = %v, Secret err = %v", err, wantErr)
			}
			for _, target := range permittedCauses {
				if errors.Is(err, target) != errors.Is(wantErr, target) {
					t.Errorf("OptionalSecret err = %v, Secret err = %v; they disagree on errors.Is %v", err, wantErr, target)
				}
			}
		})
	}
}

// TestOptionalSecret_compose_unset_interpolation pins the case the fail-closed
// rule is for: compose sets AUTH_PASSWORD_FILE: ${UNSET} to the empty string,
// through the package-level call over the process environment. An app that
// turns authentication off on absence must see an error, never (zero, false).
func TestOptionalSecret_compose_unset_interpolation(t *testing.T) {
	const key Key = "ENVX_OPT_COMPOSE"
	for name, set := range map[string]func(){
		"KEY_FILE empty":           func() { unsetEnv(t, string(key)); t.Setenv(string(key)+"_FILE", "") },
		"KEY empty":                func() { t.Setenv(string(key), ""); unsetEnv(t, string(key)+"_FILE") },
		"KEY_FILE empty, FileOnly": func() { unsetEnv(t, string(key)); t.Setenv(string(key)+"_FILE", "") },
		"KEY empty, FileOnly":      func() { t.Setenv(string(key), ""); unsetEnv(t, string(key)+"_FILE") },
		"both empty":               func() { t.Setenv(string(key), ""); t.Setenv(string(key)+"_FILE", "") },
	} {
		t.Run(name, func(t *testing.T) {
			set()
			var opts []SecretOption
			if strings.HasSuffix(name, ", FileOnly") {
				opts = append(opts, FileOnly())
			}
			v, ok, err := OptionalSecret(key, opts...)
			if err == nil || ok || !v.IsZero() {
				t.Errorf("OptionalSecret = (%q, %v, %v), want (zero, false, an error)", v.Reveal(), ok, err)
			}
			if _, missing := errors.AsType[*MissingError](err); missing {
				t.Errorf("err = %v is a *MissingError, which a caller reads as absent", err)
			}
		})
	}
	t.Run("both unset", func(t *testing.T) {
		unsetEnv(t, string(key))
		unsetEnv(t, string(key)+"_FILE")
		if v, ok, err := OptionalSecret(key); err != nil || ok || !v.IsZero() {
			t.Errorf("OptionalSecret = (%q, %v, %v), want (zero, false, nil)", v.Reveal(), ok, err)
		}
	})
}
