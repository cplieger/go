package fixtures

import (
	"errors"
	"io/fs"
	"testing"
)

// Load returns the answer in the file name of fsys, failing t with the name
// and the reason when it is missing or not an answer.
func Load(t testing.TB, fsys fs.FS, name string) Answer {
	t.Helper()
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatalf("fixtures: %s: %v", name, pathless(err))
	}
	a, err := Decode(b)
	if err != nil {
		t.Fatalf("fixtures: %s: %v", name, err)
	}
	return a
}

// pathless drops the path an fs.PathError carries, which an fs.FS may
// make absolute; the caller names the file relative to its root.
func pathless(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}
