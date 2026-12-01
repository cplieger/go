package envx

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// mapLookup is an injected environment over m, shaped like os.LookupEnv.
func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// unsetEnv removes key from the process environment for the test's duration;
// t.Setenv first records the previous state so the cleanup restores it.
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}

// envVar is one variable's state as os.LookupEnv reports it: the zero value
// is absent, present(v) is present holding v, which may be empty.
type envVar struct {
	value string
	ok    bool
}

func present(v string) envVar { return envVar{value: v, ok: true} }

// addTo records v under key in m when it is present.
func (v envVar) addTo(m map[string]string, key Key) {
	if v.ok {
		m[string(key)] = v.value
	}
}

// apply sets or removes key in the process environment for the test.
func (v envVar) apply(t *testing.T, key Key) {
	t.Helper()
	if v.ok {
		t.Setenv(string(key), v.value)
		return
	}
	unsetEnv(t, string(key))
}

// errMissing stands for a *MissingError in a table of wanted errors.
var errMissing = errors.New("want *MissingError")

// secretClasses is every sentinel a configured KEY_FILE can fail with; a
// failure matches exactly one.
var secretClasses = []error{
	ErrBlankSecretFilePath,
	ErrSecretFilePathRejected,
	ErrSecretFileTooLarge,
	ErrSecretFileGrew,
	ErrSecretFileUnreadable,
	ErrBlankSecretFile,
}

// assertSecretErr checks err against want: nil, errMissing, or one class,
// which must be the only class err matches.
func assertSecretErr(t *testing.T, err, want error) {
	t.Helper()
	_, missing := errors.AsType[*MissingError](err)
	switch {
	case want == nil:
		if err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	case errors.Is(want, errMissing):
		if !missing {
			t.Errorf("err = %v, want *MissingError", err)
		}
	default:
		if !errors.Is(err, want) {
			t.Errorf("err = %v, want errors.Is %v", err, want)
		}
		if missing {
			t.Errorf("err = %v is a *MissingError; a configured KEY_FILE is never absence", err)
		}
	}
	for _, class := range secretClasses {
		if !errors.Is(want, class) && errors.Is(err, class) {
			t.Errorf("err = %v also matches %v; the classes must not overlap", err, class)
		}
	}
}

// writeSecretFile writes content to dir/name and returns its path.
func writeSecretFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeOpener is an injected Source.Open over in-memory files, keyed by the
// KEY_FILE path without its leading "/". It records each name it is asked to
// open and each Close, and can fail the open, the stat or the read with an
// error built from the name, as the os package's are.
type fakeOpener struct {
	files   fstest.MapFS
	openErr func(name string) error
	statErr func(name string) error
	readErr func(name string) error
	names   []string
	closes  int
}

func (o *fakeOpener) Open(name string) (fs.File, error) {
	o.names = append(o.names, name)
	if o.openErr != nil {
		return nil, o.openErr(name)
	}
	f, err := o.files.Open(strings.TrimPrefix(name, "/"))
	if err != nil {
		return nil, err
	}
	return &fakeFile{File: f, opener: o, name: name}, nil
}

// fakeFile is a fakeOpener file, failing its stat or read when told to.
type fakeFile struct {
	fs.File
	opener *fakeOpener
	name   string
}

func (f *fakeFile) Stat() (fs.FileInfo, error) {
	if f.opener.statErr != nil {
		return nil, f.opener.statErr(f.name)
	}
	return f.File.Stat()
}

func (f *fakeFile) Read(p []byte) (int, error) {
	if f.opener.readErr != nil {
		return 0, f.opener.readErr(f.name)
	}
	return f.File.Read(p)
}

func (f *fakeFile) Close() error {
	f.opener.closes++
	return f.File.Close()
}

// assertErrorOmits fails when s appears in any rendering of err: its text, the
// fmt verbs, a slog text or JSON record, or any error in the tree errors.Is
// and errors.As search. A *fs.PathError in that tree fails too, because
// errors.As would hand its Path to the caller.
func assertErrorOmits(t *testing.T, err error, s string) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, want an error")
	}
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Error("startup", "error", err)
	slog.New(slog.NewJSONHandler(&logged, nil)).Error("startup", "error", err)
	outputs := []string{logged.String()}
	for _, verb := range []string{"%v", "%+v", "%s", "%q", "%#v"} {
		outputs = append(outputs, fmt.Sprintf(verb, err))
	}
	walkErrorTree(err, func(e error) {
		outputs = append(outputs, e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e))
		if pe, ok := e.(*fs.PathError); ok {
			t.Errorf("the error tree holds a *fs.PathError (Op %q)", pe.Op)
		}
	})
	for _, out := range outputs {
		if strings.Contains(out, s) {
			t.Errorf("rendered error %q carries %q", out, s)
		}
	}
}

// walkErrorTree visits err and every error its Unwrap methods return.
func walkErrorTree(err error, visit func(error)) {
	if err == nil {
		return
	}
	visit(err)
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		walkErrorTree(u.Unwrap(), visit)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			walkErrorTree(e, visit)
		}
	}
}
