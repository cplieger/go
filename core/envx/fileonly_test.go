package envx

import (
	"errors"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/core/masked"
)

// fileOnlyCalls are the four calls FileOnly is passed to, each answering
// (value, ok, err); Secret's ok is err == nil.
func fileOnlyCalls(src Source) map[string]func(Key) (masked.Secret, bool, error) {
	secret := func(get func(Key, ...SecretOption) (masked.Secret, error)) func(Key) (masked.Secret, bool, error) {
		return func(k Key) (masked.Secret, bool, error) {
			v, err := get(k, FileOnly())
			return v, err == nil, err
		}
	}
	optional := func(get func(Key, ...SecretOption) (masked.Secret, bool, error)) func(Key) (masked.Secret, bool, error) {
		return func(k Key) (masked.Secret, bool, error) { return get(k, FileOnly()) }
	}
	calls := map[string]func(Key) (masked.Secret, bool, error){
		"Source.Secret":         secret(src.Secret),
		"Source.OptionalSecret": optional(src.OptionalSecret),
	}
	if src.Lookup == nil {
		calls["Secret"] = secret(Secret)
		calls["OptionalSecret"] = optional(OptionalSecret)
	}
	return calls
}

// TestFileOnly_refuses_a_set_KEY pins that a file-only read fails when KEY is
// set to a non-empty value, whatever KEY_FILE holds, with an error naming KEY
// and telling the operator to use KEY_FILE, carrying no value and opening
// nothing.
func TestFileOnly_refuses_a_set_KEY(t *testing.T) {
	const want = "secret from ENVX_FO_FILE: ENVX_FO is set, but this secret is read from ENVX_FO_FILE only; unset ENVX_FO and use ENVX_FO_FILE"
	for name, env := range map[string]map[string]string{
		"KEY alone":            {"ENVX_FO": "canary-env"},
		"KEY beside a file":    {"ENVX_FO": "canary-env", "ENVX_FO_FILE": "token"},
		"KEY beside a blank":   {"ENVX_FO": "canary-env", "ENVX_FO_FILE": ""},
		"KEY of spaces alone":  {"ENVX_FO": "   "},
		"KEY beside a missing": {"ENVX_FO": "canary-env", "ENVX_FO_FILE": "canary-missing"},
	} {
		o := &fakeOpener{files: fstest.MapFS{"token": {Data: []byte("s3cret\n")}}}
		for call, get := range fileOnlyCalls(Source{Lookup: mapLookup(env), Open: o.Open}) {
			t.Run(name+": "+call, func(t *testing.T) {
				rec := captureWarns(t)
				v, ok, err := get(K("ENVX_FO"))
				if err == nil || err.Error() != want {
					t.Fatalf("err = %v, want %q", err, want)
				}
				if ok || !v.IsZero() {
					t.Errorf("answer = (%q, %v), want (zero, false)", v.Reveal(), ok)
				}
				if _, missing := errors.AsType[*MissingError](err); missing {
					t.Errorf("err = %v is a *MissingError; a set KEY is not absence", err)
				}
				assertErrorOmits(t, err, "canary-")
				if len(o.names) != 0 {
					t.Errorf("opened %q, want nothing opened", o.names)
				}
				if len(rec.msgs) != 0 {
					t.Errorf("logged %q, want the refusal alone", rec.msgs)
				}
			})
		}
	}
}

// TestFileOnly_package_calls_refuse_a_set_KEY pins that the package-level
// calls pass their options on: through the process environment, a set KEY
// fails a file-only read beside a readable KEY_FILE.
func TestFileOnly_package_calls_refuse_a_set_KEY(t *testing.T) {
	const want = "secret from ENVX_FOP_FILE: ENVX_FOP is set, but this secret is read from ENVX_FOP_FILE only; unset ENVX_FOP and use ENVX_FOP_FILE"
	captureWarns(t)
	t.Setenv("ENVX_FOP", "canary-env")
	t.Setenv("ENVX_FOP_FILE", writeSecretFile(t, t.TempDir(), "secret", "s3cret\n"))
	for call, get := range fileOnlyCalls(Source{}) {
		t.Run(call, func(t *testing.T) {
			v, ok, err := get(K("ENVX_FOP"))
			if err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if ok || !v.IsZero() {
				t.Errorf("answer = (%q, %v), want (zero, false)", v.Reveal(), ok)
			}
		})
	}
}

// TestFileOnly_reads_KEY_FILE pins that a file-only read with KEY unset or
// empty answers the file KEY_FILE names, through the package-level calls and
// a Source. An empty KEY beside it logs envx.secret.key_ignored once per
// call, as without FileOnly.
func TestFileOnly_reads_KEY_FILE(t *testing.T) {
	p := writeSecretFile(t, t.TempDir(), "secret", "from-file\n")
	for _, tc := range []struct {
		name     string
		key      envVar
		wantWarn bool
	}{
		{name: "KEY unset"},
		{name: "KEY empty", key: present(""), wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.key.apply(t, K("ENVX_FO"))
			t.Setenv("ENVX_FO_FILE", p)
			for call, get := range fileOnlyCalls(Source{}) {
				t.Run(call, func(t *testing.T) {
					rec := captureWarns(t)
					v, ok, err := get(K("ENVX_FO"))
					if err != nil || !ok || v.Reveal() != "from-file" {
						t.Errorf("%s = (%q, %v, %v), want (%q, true, nil)", call, v.Reveal(), ok, err, "from-file")
					}
					wantKeyIgnored(t, call, rec, tc.wantWarn)
				})
			}
		})
	}
}

// TestFileOnly_absent_KEY_FILE pins absence under FileOnly, both variables
// unset: Secret answers a *MissingError whose Key and text name KEY_FILE
// alone, and OptionalSecret (zero, false, nil). An empty KEY_FILE is
// ErrBlankSecretFilePath and an empty KEY beside an unset KEY_FILE
// ErrBlankSecret from both, so an app that refused any set KEY keeps that
// refusal.
func TestFileOnly_absent_KEY_FILE(t *testing.T) {
	src := Source{Lookup: mapLookup(map[string]string{})}
	_, err := src.Secret(K("ENVX_FO"), FileOnly())
	miss, ok := errors.AsType[*MissingError](err)
	if !ok {
		t.Fatalf("Secret err = %v, want *MissingError", err)
	}
	if miss.Key != K("ENVX_FO_FILE") {
		t.Errorf("MissingError.Key = %q, want ENVX_FO_FILE", miss.Key)
	}
	if want := "required environment variable is missing: ENVX_FO_FILE; set ENVX_FO_FILE"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err, want)
	}
	v, found, err := Source{Lookup: mapLookup(map[string]string{})}.OptionalSecret(K("ENVX_FO"), FileOnly())
	if err != nil || found || !v.IsZero() {
		t.Errorf("OptionalSecret with both unset = (%q, %v, %v), want (zero, false, nil)", v.Reveal(), found, err)
	}
	keyEmpty := Source{Lookup: mapLookup(map[string]string{"ENVX_FO": ""})}
	const wantEmpty = "secret from ENVX_FO_FILE: ENVX_FO is set but empty, and this secret is read from ENVX_FO_FILE only; unset ENVX_FO and use ENVX_FO_FILE"
	_, err = keyEmpty.Secret(K("ENVX_FO"), FileOnly())
	assertSecretErr(t, err, ErrBlankSecret)
	if err == nil || err.Error() != wantEmpty {
		t.Errorf("Secret with KEY empty = %v, want %q", err, wantEmpty)
	}
	_, found, err = keyEmpty.OptionalSecret(K("ENVX_FO"), FileOnly())
	assertSecretErr(t, err, ErrBlankSecret)
	if err == nil || err.Error() != wantEmpty || found {
		t.Errorf("OptionalSecret with KEY empty = (%v, %v), want %q", found, err, wantEmpty)
	}
	for _, tc := range []struct {
		name     string
		env      map[string]string
		wantWarn bool
	}{
		{name: "KEY_FILE empty", env: map[string]string{"ENVX_FO_FILE": ""}},
		{name: "KEY_FILE empty, KEY empty", env: map[string]string{"ENVX_FO": "", "ENVX_FO_FILE": ""}, wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := captureWarns(t)
			v, found, err := Source{Lookup: mapLookup(tc.env)}.OptionalSecret(K("ENVX_FO"), FileOnly())
			assertSecretErr(t, err, ErrBlankSecretFilePath)
			if found || !v.IsZero() {
				t.Errorf("OptionalSecret = (%q, %v), want (zero, false)", v.Reveal(), found)
			}
			wantKeyIgnored(t, "OptionalSecret", rec, tc.wantWarn)
		})
	}
}

// wantKeyIgnored checks that rec holds envx.secret.key_ignored once, at
// WARN, naming ENVX_FO and ENVX_FO_FILE, when want is true, and no record
// otherwise.
func wantKeyIgnored(t *testing.T, call string, rec *recorder, want bool) {
	t.Helper()
	if !want {
		if len(rec.msgs) != 0 {
			t.Errorf("%s logged %q, want nothing logged", call, rec.msgs)
		}
		return
	}
	if len(rec.msgs) != 1 || rec.msgs[0] != "envx.secret.key_ignored" || rec.levels[0] != slog.LevelWarn {
		t.Errorf("%s logged %q at %v, want envx.secret.key_ignored once at WARN", call, rec.msgs, rec.levels)
		return
	}
	if attrs := map[string]string{"key": "ENVX_FO", "file_key": "ENVX_FO_FILE"}; !maps.Equal(rec.attrs[0], attrs) {
		t.Errorf("%s attrs = %v, want %v", call, rec.attrs[0], attrs)
	}
}

// TestFileOnly_errors_name_KEY_FILE_alone pins that each failure of a
// file-only read but the set-KEY refusal names KEY_FILE and never KEY, its fix
// included, so the operator is never told to set the variable it refuses.
func TestFileOnly_errors_name_KEY_FILE_alone(t *testing.T) {
	for name, tc := range fixCases() {
		if _, set := tc.env["ENVX_FIX"]; set {
			continue
		}
		t.Run(name, func(t *testing.T) {
			o := &fakeOpener{files: fixFiles(), read: tc.read}
			_, err := Source{Lookup: mapLookup(tc.env), Open: o.Open}.Secret(K("ENVX_FIX"), FileOnly())
			if err == nil {
				t.Fatal("err = nil, want an error")
			}
			if !strings.Contains(err.Error(), "ENVX_FIX_FILE") {
				t.Errorf("err = %q, want it to name ENVX_FIX_FILE", err)
			}
			assertNamesKEYFILEAlone(t, err.Error(), K("ENVX_FIX"))
			assertErrorOmits(t, err, "canary-")
		})
	}
	_, err := Source{Lookup: mapLookup(map[string]string{"ENVX_FIX_FILE": " "})}.Secret(K("ENVX_FIX"), FileOnly())
	if want := "secret from ENVX_FIX_FILE: secret file path is blank; set ENVX_FIX_FILE to the secret file's path"; err == nil || err.Error() != want {
		t.Errorf("blank KEY_FILE err = %v, want %q", err, want)
	}
}

// TestSecretOption_zero_value_changes_nothing pins the zero SecretOption: a
// read passed one answers as a read passed none, so KEY is still read.
func TestSecretOption_zero_value_changes_nothing(t *testing.T) {
	src := Source{Lookup: mapLookup(map[string]string{"ENVX_FO": "from-env"})}
	v, err := src.Secret(K("ENVX_FO"), SecretOption{})
	if err != nil || v.Reveal() != "from-env" {
		t.Errorf("Secret(SecretOption{}) = (%q, %v), want (%q, nil)", v.Reveal(), err, "from-env")
	}
}
