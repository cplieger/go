package fixtures

import (
	"io/fs"
	"testing"

	"github.com/cplieger/go/apptest/internal/ioclass"
)

// Load returns the answer in the file name of fsys, failing t with the
// reason when it is missing or not an answer. The failure names neither the
// file nor the file system's error text, only its class.
func Load(t testing.TB, fsys fs.FS, name string) Answer {
	t.Helper()
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatalf("fixtures: the file cannot be read: %v", ioclass.Of(err))
	}
	a, err := Decode(b)
	if err != nil {
		t.Fatalf("fixtures: the file is not an answer: %v", err)
	}
	return a
}
