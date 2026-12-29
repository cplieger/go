package systembin_test

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/go/core/systembin"
)

// FuzzPath_staysInTheSystemDirs holds the containment invariant for any name:
// an answer is the name itself directly inside /usr/bin or /bin, and Has
// agrees with Path.
func FuzzPath_staysInTheSystemDirs(f *testing.F) {
	for _, seed := range []string{
		"sh", "true", "", ".", "..", "../bin/sh", "/bin/sh", "./sh", "sh/", "a\x00b", `..\sh`, "sh\n", "busybox",
	} {
		f.Add(seed)
	}
	dirs := []string{"/usr/bin", "/bin"}
	f.Fuzz(func(t *testing.T, name string) {
		got, err := systembin.Path(name)
		if has := systembin.Has(name); has != (err == nil) {
			t.Fatalf("Has(%q) = %v, but Path returned error %v", name, has, err)
		}
		if err != nil {
			if !errors.Is(err, systembin.ErrNotFound) || got != "" {
				t.Fatalf("Path(%q) = (%q, %v), want (\"\", ErrNotFound)", name, got, err)
			}
			return
		}
		if !slices.Contains(dirs, filepath.Dir(got)) || got != filepath.Join(filepath.Dir(got), name) {
			t.Fatalf("Path(%q) = %q, outside %q or not the name itself", name, got, dirs)
		}
	})
}
