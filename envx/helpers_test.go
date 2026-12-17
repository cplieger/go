package envx

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
		m[key.String()] = v.value
	}
}

// apply sets or removes key in the process environment for the test.
func (v envVar) apply(t *testing.T, key Key) {
	t.Helper()
	if v.ok {
		t.Setenv(key.String(), v.value)
		return
	}
	unsetEnv(t, key.String())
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
	ErrBlankSecret,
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
// KEY_FILE path, which the tests keep to one component so the path rule
// accepts it on every platform. It records each name it is asked to open and
// each Close, and can fail the open, the stat, the read or the close.
type fakeOpener struct {
	files    fstest.MapFS
	openErr  func(name string) error
	statErr  func(name string) error
	read     func(name string, p []byte) (int, error) // replaces the file's Read
	closeErr error
	names    []string
	closes   int
}

func (o *fakeOpener) Open(name string) (fs.File, error) {
	o.names = append(o.names, name)
	if o.openErr != nil {
		return nil, o.openErr(name)
	}
	f, err := o.files.Open(name)
	if err != nil {
		return nil, err
	}
	return &fakeFile{File: f, opener: o, name: name}, nil
}

// fakeFile is a fakeOpener file, failing its stat, read or close when told to.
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
	if f.opener.read != nil {
		return f.opener.read(f.name, p)
	}
	return f.File.Read(p)
}

func (f *fakeFile) Close() error {
	f.opener.closes++
	if err := f.File.Close(); err != nil {
		return err
	}
	return f.opener.closeErr
}

// permittedCauses are the errors a KEY_FILE failure may wrap besides a
// syscall.Errno, as ErrSecretFileUnreadable documents: the classes and the
// standard reasons, none of which carries a path or a file byte.
var permittedCauses = append(slices.Clone(secretClasses),
	fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, fs.ErrInvalid, fs.ErrClosed, os.ErrDeadlineExceeded)

// assertPermittedErrorTree fails when an error below err is neither a
// permitted cause nor a syscall.Errno, since errors.As would hand any other
// one, and the path or bytes in its fields, to the caller.
func assertPermittedErrorTree(t *testing.T, err error) {
	t.Helper()
	walkErrorTree(err, 0, func(e error, depth int) {
		if depth == 0 {
			return
		}
		if _, ok := e.(syscall.Errno); ok {
			return
		}
		if !slices.Contains(permittedCauses, e) {
			t.Errorf("the error tree holds a %T, which errors.As would hand to the caller", e)
		}
	})
}

// noTime renders a record without its time, so a check that a rendering
// omits a number never matches the clock's digits.
var noTime = &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}}

// assertErrorOmits fails when s appears in any rendering of err: its text, the
// fmt verbs, a slog text or JSON record, or any error in the tree errors.Is
// and errors.As search. An error in that tree other than a class or a
// standard reason fails too (assertPermittedErrorTree).
func assertErrorOmits(t *testing.T, err error, s string) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, want an error")
	}
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, noTime)).Error("startup", "error", err)
	slog.New(slog.NewJSONHandler(&logged, noTime)).Error("startup", "error", err)
	outputs := []string{logged.String()}
	for _, verb := range []string{"%v", "%+v", "%s", "%q", "%#v"} {
		outputs = append(outputs, fmt.Sprintf(verb, err))
	}
	walkErrorTree(err, 0, func(e error, _ int) {
		outputs = append(outputs, e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e))
	})
	for _, out := range outputs {
		if strings.Contains(out, s) {
			t.Errorf("rendered error %q carries %q", out, s)
		}
	}
	assertPermittedErrorTree(t, err)
}

// walkErrorTree visits err at depth and every error its Unwrap methods return
// one level deeper.
func walkErrorTree(err error, depth int, visit func(e error, depth int)) {
	if err == nil {
		return
	}
	visit(err, depth)
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		walkErrorTree(u.Unwrap(), depth+1, visit)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			walkErrorTree(e, depth+1, visit)
		}
	}
}
