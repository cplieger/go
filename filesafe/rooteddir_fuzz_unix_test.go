//go:build !windows

package filesafe

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// FuzzRootedDirForms drives the three rooted directory forms at arbitrary
// names and asserts the confinement they promise: a refused name is the
// validator's own verdict and names nothing of the host layout, nothing
// outside the root ever changes, a check changes nothing inside it either,
// and an ensure creates at most the one directory it was named.
func FuzzRootedDirForms(f *testing.F) {
	for _, name := range []string{
		"data", ".", "", "..", "../x", "a/../..", "a/../data", "p/data", "./data", "data/",
		"/etc", "has\x00null", "missing/data", "p",
	} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		for _, form := range rootedDirForms {
			outer := t.TempDir()
			dir := filepath.Join(outer, "root")
			mkdirExact(t, dir, 0o700)
			mkdirExact(t, filepath.Join(dir, "p"), 0o700)
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			clean, gate := validateRootDirName(name)
			outerBefore, before := fuzzTreeSnapshot(t, outer), fuzzTreeSnapshot(t, dir)
			err = form.call(root, name)
			_ = root.Close()
			if gate != nil {
				if err == nil || err.Error() != gate.Error() {
					t.Fatalf("%s(%q) = %v, want the validator's own %v", form.name, name, err, gate)
				}
				if strings.Contains(err.Error(), outer) {
					t.Fatalf("%s(%q) refusal names the host path: %q", form.name, name, err)
				}
			}
			after := fuzzTreeSnapshot(t, dir)
			outerAfter := slices.DeleteFunc(fuzzTreeSnapshot(t, outer), func(e string) bool { return strings.HasPrefix(e, "root") })
			outerBefore = slices.DeleteFunc(outerBefore, func(e string) bool { return strings.HasPrefix(e, "root") })
			if !slices.Equal(outerBefore, outerAfter) {
				t.Fatalf("%s(%q) changed the tree outside the root: %q, was %q", form.name, name, outerAfter, outerBefore)
			}
			added := slices.DeleteFunc(slices.Clone(after), func(e string) bool { return slices.Contains(before, e) })
			switch {
			case !form.ensure && !slices.Equal(before, after):
				t.Fatalf("%s(%q) changed the root: %q, was %q", form.name, name, after, before)
			case form.ensure && (len(after) < len(before) || len(added) > 1 || len(added) == 1 && !strings.HasPrefix(added[0], clean+" d")):
				t.Fatalf("%s(%q) changed the root beyond %q: %q, was %q", form.name, name, clean, after, before)
			}
		}
	})
}
