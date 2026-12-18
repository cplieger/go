//go:build !windows

package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// fuzzRootRefusal is the argument refusal the rooted directory forms owe name,
// from their contract rather than their validator: nil for a name they must
// look up.
func fuzzRootRefusal(name string) error {
	switch clean := filepath.Clean(name); {
	case name == "":
		return ErrEmptyPath
	case strings.ContainsRune(name, 0), filepath.IsAbs(name),
		clean == "..", strings.HasPrefix(clean, "../"):
		return ErrUnsafePath
	}
	return nil
}

// FuzzRootedDirForms drives the three rooted directory forms at arbitrary
// names inside a root holding a directory p and a link out of the root. A
// refused name gets its contract's refusal and names nothing of the host
// layout; nothing outside the root changes; no entry inside it changes; a
// check adds nothing; an ensure adds at most the one directory the name
// reaches inside the root; and a name whose parent is the root or p and that
// names nothing yet, or names p or the root itself, passes.
func FuzzRootedDirForms(f *testing.F) {
	for _, name := range []string{
		"data", ".", "", "..", "../x", "a/../..", "a/../data", "p/data", "./data", "data/",
		"/etc", "has\x00null", "missing/data", "p", "out", "out/data", "P/data", "rootx",
	} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		for _, form := range rootedDirForms {
			outer := t.TempDir()
			dir := filepath.Join(outer, "root")
			mkdirExact(t, dir, 0o700)
			mkdirExact(t, filepath.Join(dir, "p"), 0o700)
			mkdirExact(t, filepath.Join(outer, "away"), 0o700)
			if err := os.Symlink("../away", filepath.Join(dir, "out")); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := fuzzRootRefusal(name)
			clean := filepath.Clean(name)
			_, absent := os.Lstat(filepath.Join(dir, clean))
			parent := filepath.Dir(clean)
			mustPass := want == nil && (clean == "." || clean == "p" ||
				(parent == "." || parent == "p") && errors.Is(absent, os.ErrNotExist) && form.ensure &&
					utf8.ValidString(name) && len(filepath.Base(clean)) <= 255)
			outerBefore, before := fuzzOutside(t, outer), fuzzTreeSnapshot(t, dir)
			err = form.call(root, name)
			var made os.FileInfo
			if form.ensure && err == nil && clean != "." {
				if made, err = root.Lstat(clean); err != nil {
					t.Fatalf("%s(%q) passed, but the confined lookup of %q fails: %v", form.name, name, clean, err)
				}
			}
			_ = root.Close()
			switch {
			case want != nil && !errors.Is(err, want):
				t.Fatalf("%s(%q) = %v, want %v", form.name, name, err, want)
			case want != nil && strings.Contains(err.Error(), outer):
				t.Fatalf("%s(%q) refusal names the host path: %q", form.name, name, err)
			case mustPass && err != nil:
				t.Fatalf("%s(%q) = %v, want a pass", form.name, name, err)
			}
			if outerAfter := fuzzOutside(t, outer); !slices.Equal(outerBefore, outerAfter) {
				t.Fatalf("%s(%q) changed the tree outside the root: %q, was %q", form.name, name, outerAfter, outerBefore)
			}
			after := fuzzTreeSnapshot(t, dir)
			for _, e := range before {
				if !slices.Contains(after, e) {
					t.Fatalf("%s(%q) changed %q inside the root: %q", form.name, name, e, after)
				}
			}
			added := slices.DeleteFunc(slices.Clone(after), func(e string) bool { return slices.Contains(before, e) })
			switch {
			case len(added) == 0:
			case !form.ensure || len(added) > 1 || made == nil:
				t.Fatalf("%s(%q) added %q inside the root", form.name, name, added)
			default:
				rel := added[0][:strings.LastIndexByte(added[0], ' ')]
				fi, err := os.Lstat(filepath.Join(dir, rel))
				if err != nil || !fi.IsDir() || !os.SameFile(fi, made) {
					t.Fatalf("%s(%q) added %q, which is not the directory %q reaches inside the root", form.name, name, added[0], clean)
				}
			}
		}
	})
}

// fuzzOutside snapshots outer without the root's own subtree.
func fuzzOutside(t *testing.T, outer string) []string {
	t.Helper()
	return slices.DeleteFunc(fuzzTreeSnapshot(t, outer), func(e string) bool {
		rel := e[:strings.LastIndexByte(e, ' ')]
		return rel == "root" || strings.HasPrefix(rel, "root"+string(filepath.Separator))
	})
}
