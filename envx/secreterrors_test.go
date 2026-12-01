package envx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSecret_errors_never_carry_the_KEY_FILE_path pins that KEY_FILE's value
// stays out of every error, whatever the failure: an operator can set KEY_FILE
// to the secret itself, and a log must not hold either (OWASP Logging Cheat
// Sheet, "Data to exclude"; CWE-209). The error names KEY_FILE instead.
func TestSecret_errors_never_carry_the_KEY_FILE_path(t *testing.T) {
	const key Key = "ENVX_LEAK"
	dir := t.TempDir()
	cases := map[string]struct {
		path func(t *testing.T) string
		want error
	}{
		"a secret pasted into KEY_FILE": {
			path: func(*testing.T) string { return "https://discord.com/api/webhooks/1/canary-pasted" },
			want: ErrSecretFilePathRejected,
		},
		"a traversal": {
			path: func(*testing.T) string { return "/run/secrets/../canary-traversal" },
			want: ErrSecretFilePathRejected,
		},
		"an absent file": {
			path: func(*testing.T) string { return filepath.Join(dir, "canary-absent") },
			want: ErrSecretFileUnreadable,
		},
		"a directory": {
			path: func(t *testing.T) string {
				p := filepath.Join(dir, "canary-dir")
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
				return p
			},
			want: ErrSecretFileUnreadable,
		},
		"a file over the size limit": {
			path: func(t *testing.T) string {
				return writeSecretFile(t, dir, "canary-big", strings.Repeat("s", maxSecretFileSize+1))
			},
			want: ErrSecretFileTooLarge,
		},
		"a blank file": {
			path: func(t *testing.T) string { return writeSecretFile(t, dir, "canary-blank", " \n") },
			want: ErrBlankSecretFile,
		},
	}
	if fifo := filepath.Join(dir, "canary-fifo"); mkfifoForTest(fifo) == nil {
		cases["a FIFO"] = struct {
			path func(t *testing.T) string
			want error
		}{path: func(*testing.T) string { return fifo }, want: ErrSecretFileUnreadable}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv(string(key), "canary-env-value")
			t.Setenv(string(secretFileKey(key)), tc.path(t))

			v, err := Secret(key)
			assertSecretErr(t, err, tc.want)
			assertErrorOmits(t, err, "canary-")
			if err != nil && !strings.Contains(err.Error(), "ENVX_LEAK_FILE") {
				t.Errorf("err = %q, want it to name ENVX_LEAK_FILE", err)
			}
			if !v.IsZero() {
				t.Error("value is not the zero Secret on an error")
			}
		})
	}
}

// TestSecret_grown_file_error_carries_no_path covers the one failure that needs
// the stat hook: a file that grows past the limit between the stat and the read.
func TestSecret_grown_file_error_carries_no_path(t *testing.T) {
	path := writeSecretFile(t, t.TempDir(), "canary-grows", "small")
	secretStatHook = func() {
		if err := os.WriteFile(path, make([]byte, maxSecretFileSize+1), 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { secretStatHook = nil })
	t.Setenv("ENVX_LEAK_FILE", path)

	_, err := Secret("ENVX_LEAK")
	assertSecretErr(t, err, ErrSecretFileGrew)
	assertErrorOmits(t, err, "canary-")
}

// errFakeIO and errFakeQuota are reasons an injected opener reports.
var (
	errFakeIO    = errors.New("fake input/output fault")
	errFakeQuota = errors.New("fake quota exceeded")
)

// TestSecret_OS_refusal_names_the_step_and_the_bare_reason pins an OS refusal's
// error: the step envx ran and the reason, as "open: permission denied", with
// the reason still matched by errors.Is and the path gone. io/fs asks a failed
// Open for a *fs.PathError (https://pkg.go.dev/io/fs#FS), so envx keeps that
// error's Err wherever it sits in the chain; an error with no PathError is
// kept whole.
func TestSecret_OS_refusal_names_the_step_and_the_bare_reason(t *testing.T) {
	const name = "/run/secrets/canary-token"
	pathErr := func(op string, reason error) func(string) error {
		return func(n string) error { return &fs.PathError{Op: op, Path: n, Err: reason} }
	}
	for caseName, tc := range map[string]struct {
		opener     fakeOpener
		step       string
		reason     error
		wantCloses int
	}{
		"the open is refused": {
			opener: fakeOpener{openErr: pathErr("open", fs.ErrPermission)},
			step:   "open", reason: fs.ErrPermission,
		},
		"the stat fails": {
			opener: fakeOpener{statErr: pathErr("stat", errFakeIO)},
			step:   "stat", reason: errFakeIO, wantCloses: 1,
		},
		"the read fails": {
			opener: fakeOpener{readErr: pathErr("read", errFakeIO)},
			step:   "read", reason: errFakeIO, wantCloses: 1,
		},
		"a PathError wrapped in an error that names the path": {
			opener: fakeOpener{openErr: func(n string) error {
				return fmt.Errorf("vault mount %s: %w", n, &fs.PathError{Op: "open", Path: n, Err: fs.ErrNotExist})
			}},
			step: "open", reason: fs.ErrNotExist,
		},
		"an error with no path": {
			opener: fakeOpener{openErr: func(string) error { return errFakeQuota }},
			step:   "open", reason: errFakeQuota,
		},
		"a PathError with no reason": {
			opener: fakeOpener{openErr: func(n string) error { return &fs.PathError{Op: "open", Path: n} }},
			step:   "open", reason: errNoReason,
		},
	} {
		t.Run(caseName, func(t *testing.T) {
			o := tc.opener
			o.files = fstest.MapFS{"run/secrets/canary-token": {Data: []byte("s3cret\n")}}
			env := map[string]string{"ENVX_OS": "canary-env-value", "ENVX_OS_FILE": name}

			_, err := Source{Lookup: mapLookup(env), Open: o.Open}.Secret("ENVX_OS")
			assertSecretErr(t, err, ErrSecretFileUnreadable)
			if !errors.Is(err, tc.reason) {
				t.Errorf("err = %v, want errors.Is %v", err, tc.reason)
			}
			if want := tc.step + ": " + tc.reason.Error(); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to contain %q", err, want)
			}
			if err != nil && !strings.Contains(err.Error(), "ENVX_OS_FILE") {
				t.Errorf("err = %q, want it to name ENVX_OS_FILE", err)
			}
			assertErrorOmits(t, err, "canary-")
			if o.closes != tc.wantCloses {
				t.Errorf("closes = %d, want %d: every file opened is closed", o.closes, tc.wantCloses)
			}
		})
	}
}

// TestSecret_OS_refusal_from_the_real_filesystem checks the same shape against
// the operating system's own reason for an absent file, read from os.Open.
func TestSecret_OS_refusal_from_the_real_filesystem(t *testing.T) {
	p := filepath.Join(t.TempDir(), "canary-absent")
	_, osErr := os.Open(p)
	pe, ok := errors.AsType[*fs.PathError](osErr)
	if !ok {
		t.Fatalf("os.Open = %v, want a *fs.PathError to read the reason from", osErr)
	}
	t.Setenv("ENVX_OS", "from-env")
	t.Setenv("ENVX_OS_FILE", p)

	_, err := Secret("ENVX_OS")
	assertSecretErr(t, err, ErrSecretFileUnreadable)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want errors.Is fs.ErrNotExist", err)
	}
	if want := "open: " + pe.Err.Error(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to contain %q", err, want)
	}
	assertErrorOmits(t, err, "canary-")
}

// TestSecret_injected_Open_closes_every_file_it_opened pins that every file a
// Source's opener hands out is closed, on success and on every refusal after
// the open, so an opener holding a handle per file never leaks one.
func TestSecret_injected_Open_closes_every_file_it_opened(t *testing.T) {
	files := fstest.MapFS{
		"run/secrets/token": {Data: []byte("s3cret\n")},
		"run/secrets/blank": {Data: []byte(" \n")},
		"run/secrets/big":   {Data: make([]byte, maxSecretFileSize+1)},
		"run/secrets/dir/x": {Data: []byte("x")},
	}
	for name, want := range map[string]error{
		"/run/secrets/token": nil,
		"/run/secrets/blank": ErrBlankSecretFile,
		"/run/secrets/big":   ErrSecretFileTooLarge,
		"/run/secrets/dir":   ErrSecretFileUnreadable,
	} {
		t.Run(name, func(t *testing.T) {
			o := &fakeOpener{files: files}
			src := Source{Lookup: mapLookup(map[string]string{"ENVX_CLOSE_FILE": name}), Open: o.Open}
			v, err := src.Secret("ENVX_CLOSE")
			assertSecretErr(t, err, want)
			if want == nil && v.Reveal() != "s3cret" {
				t.Errorf("Secret = %q, want s3cret", v.Reveal())
			}
			if len(o.names) != 1 || o.closes != 1 {
				t.Errorf("opened %q and closed %d, want one open and one close", o.names, o.closes)
			}
		})
	}
}
