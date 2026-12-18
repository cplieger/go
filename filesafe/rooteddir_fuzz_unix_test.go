//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
// names in a root holding a directory p and a link out of the root. A refused
// name gets its contract's refusal, naming nothing of the host; a name through
// the link is refused; a check of a name that names nothing is fs.ErrNotExist;
// no entry anywhere is removed, re-moded or replaced; a check adds nothing and
// an ensure at most the directory the name reaches inside the root; and p, the
// root itself or, for an ensure, an absent name under either passes.
func FuzzRootedDirForms(f *testing.F) {
	for _, name := range []string{
		"data", ".", "", "..", "../x", "a/../..", "a/../data", "p/data", "./data", "data/",
		"/etc", "has\x00null", "missing/data", "p", "out", "out/data", "P/data", "rootx", "..x",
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
			t.Cleanup(func() { _ = root.Close() })
			want := fuzzRootRefusal(name)
			clean := filepath.Clean(name)
			first, _, _ := strings.Cut(clean, string(filepath.Separator))
			absent := false
			if want == nil {
				_, lerr := root.Lstat(clean)
				absent = errors.Is(lerr, fs.ErrNotExist)
			}
			parent := filepath.Dir(clean)
			mustPass := want == nil && (clean == "." || clean == "p" ||
				(parent == "." || parent == "p") && absent && form.ensure &&
					utf8.ValidString(name) && len(filepath.Base(clean)) <= 255)
			before := fuzzEntries(t, outer)
			err = form.call(root, name)
			var made os.FileInfo
			if form.ensure && err == nil && clean != "." {
				if made, err = root.Lstat(clean); err != nil {
					t.Fatalf("%s(%q) passed, but the confined lookup of %q fails: %v", form.name, name, clean, err)
				}
			}
			switch {
			case want != nil && !errors.Is(err, want):
				t.Fatalf("%s(%q) = %v, want %v", form.name, name, err, want)
			case want != nil && strings.Contains(err.Error(), outer):
				t.Fatalf("%s(%q) refusal names the host path: %q", form.name, name, err)
			case want == nil && first == "out" && err == nil:
				t.Fatalf("%s(%q) passed a name through the link out of the root", form.name, name)
			case mustPass && err != nil:
				t.Fatalf("%s(%q) = %v, want a pass", form.name, name, err)
			case !form.ensure && absent && !errors.Is(err, fs.ErrNotExist):
				t.Fatalf("%s(%q) = %v, want fs.ErrNotExist for a name that names nothing", form.name, name, err)
			}
			after := fuzzEntries(t, outer)
			for rel, was := range before {
				if now, ok := after[rel]; !ok || now.Mode() != was.Mode() || !os.SameFile(was, now) {
					t.Fatalf("%s(%q) removed, re-moded or replaced %q", form.name, name, rel)
				}
			}
			var added []string
			for rel := range after {
				if _, ok := before[rel]; !ok {
					added = append(added, rel)
				}
			}
			switch {
			case len(added) == 0:
			case !form.ensure || len(added) > 1 || made == nil:
				t.Fatalf("%s(%q) added %q", form.name, name, added)
			case !strings.HasPrefix(added[0], "root"+string(filepath.Separator)) || !after[added[0]].IsDir() || !os.SameFile(after[added[0]], made):
				t.Fatalf("%s(%q) added %q, which is not the directory %q reaches inside the root", form.name, name, added[0], clean)
			}
		}
	})
}

// fuzzEntries maps every entry of dir's tree, by its path relative to dir, to
// its lstat, so a replacement at the same name and mode shows by identity.
func fuzzEntries(t *testing.T, dir string) map[string]os.FileInfo {
	t.Helper()
	out := map[string]os.FileInfo{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = fi
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%q) = %v", dir, err)
	}
	return out
}
