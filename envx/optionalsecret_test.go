package envx

import (
	"errors"
	"io/fs"
	"path/filepath"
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
	fileOnly := []SecretOption{FileOnly()}
	cases := []struct {
		name    string
		env     map[string]string
		opts    []SecretOption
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
		{name: "FileOnly: both unset", env: map[string]string{}, opts: fileOnly, want: absent},
		{name: "FileOnly: KEY empty", env: map[string]string{"ENVX_OPT": ""}, opts: fileOnly, want: want{err: ErrBlankSecret}},
		{name: "FileOnly: KEY_FILE empty", env: map[string]string{"ENVX_OPT_FILE": ""}, opts: fileOnly, want: want{err: ErrBlankSecretFilePath}},
		{name: "FileOnly: KEY_FILE a space", env: map[string]string{"ENVX_OPT_FILE": " "}, opts: fileOnly, want: want{err: ErrBlankSecretFilePath}},
		{name: "FileOnly: KEY_FILE names a missing file", env: map[string]string{"ENVX_OPT_FILE": "nope"}, opts: fileOnly, want: want{err: ErrSecretFileUnreadable}},
		{name: "FileOnly: KEY empty, KEY_FILE names a secret", env: map[string]string{"ENVX_OPT": "", "ENVX_OPT_FILE": "token"}, opts: fileOnly, want: want{value: "s3cret", ok: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := &fakeOpener{files: fstest.MapFS{"token": {Data: []byte("s3cret\n")}}}
			if tc.openErr != nil {
				o.openErr = func(string) error { return tc.openErr }
			}
			v, ok, err := Source{Lookup: mapLookup(tc.env), Open: o.Open}.OptionalSecret(key, tc.opts...)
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
// turns authentication off on absence must see the error, never (zero, false).
func TestOptionalSecret_compose_unset_interpolation(t *testing.T) {
	const key Key = "ENVX_OPT_COMPOSE"
	type vars struct{ key, file envVar }
	cases := []struct {
		name string
		env  vars
		opts []SecretOption
		want error // nil: absent
	}{
		{name: "KEY_FILE empty", env: vars{file: present("")}, want: ErrBlankSecretFilePath},
		{name: "KEY empty", env: vars{key: present("")}, want: ErrBlankSecret},
		{name: "both empty", env: vars{key: present(""), file: present("")}, want: ErrBlankSecretFilePath},
		{name: "KEY_FILE empty, FileOnly", env: vars{file: present("")}, opts: []SecretOption{FileOnly()}, want: ErrBlankSecretFilePath},
		{name: "KEY empty, FileOnly", env: vars{key: present("")}, opts: []SecretOption{FileOnly()}, want: ErrBlankSecret},
		{name: "both unset"},
		{name: "both unset, FileOnly", opts: []SecretOption{FileOnly()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.env.key.apply(t, key)
			tc.env.file.apply(t, secretFileKey(key))
			v, ok, err := OptionalSecret(key, tc.opts...)
			assertSecretErr(t, err, tc.want)
			if ok || !v.IsZero() {
				t.Errorf("OptionalSecret = (%q, %v), want (zero, false)", v.Reveal(), ok)
			}
		})
	}
}
