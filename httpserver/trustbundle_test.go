//go:build unix

package httpserver

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestBundleIsWorldReadableWhateverTheUmask(t *testing.T) {
	prev := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(prev) })
	f := newCertsFixture(t)
	f.mustOpen(t)
	fi, err := os.Stat(f.bundle)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Errorf("bundle mode %#o, want 0644", got)
	}
}

func TestBundleNeverNamesAPrivateFile(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.keys, filepath.Join(f.dir, "link")); err != nil {
		t.Fatal(err)
	}
	root, leaf := f.read(t, rootFileName), f.read(t, leafFileName)
	bundle := f.read(t, "../bundle.pem")
	refused := rootFileName + ".refused-" + strings.Repeat("ab", 32)
	type alias struct{ name, path string }
	var cases []alias
	for _, name := range []string{rootFileName, candidateFileName, leafFileName} {
		cases = append(cases,
			alias{name + " as given", filepath.Join(f.keys, name)},
			alias{name + " relative", filepath.Join("keys", name)},
			alias{name + " through dot-dot", filepath.Join(f.keys, "..", "keys", ".", name)},
			alias{name + " through a symlinked parent", filepath.Join(f.dir, "link", name)},
		)
	}
	cases = append(cases,
		alias{"root.pem in upper case", filepath.Join(f.keys, "ROOT.PEM")},
		alias{"leaf.pem in mixed case", filepath.Join(f.keys, "Leaf.Pem")},
		alias{"a refused sibling's name", filepath.Join(f.keys, refused)},
		alias{"a refused sibling's name in another case", filepath.Join(f.keys, "Root.Pem.REFUSED-"+strings.Repeat("ab", 32))},
		alias{"a refused sibling's name with a long s", filepath.Join(f.keys, "root.pem.refu\u017fed-"+strings.Repeat("ab", 32))},
		alias{"an unresolvable parent", filepath.Join(f.dir, "missing", "bundle.pem")},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(f.dir)
			cfg := f.config()
			cfg.TrustBundleFile = tc.path
			_, err := openCerts(t.Context(), cfg, list(t), certOptions{clock: f.clock})
			if err == nil {
				t.Fatal("OpenCerts accepted the bundle path")
			}
			if !strings.Contains(err.Error(), "TrustBundleFile") {
				t.Errorf("the error %q does not name the setting", err)
			}
			if !bytes.Equal(f.read(t, rootFileName), root) || !bytes.Equal(f.read(t, leafFileName), leaf) {
				t.Error("a private file changed")
			}
			if f.exists(candidateFileName) || f.exists(refused) {
				t.Error("a file was written at a private name")
			}
			if !bytes.Equal(f.read(t, "../bundle.pem"), bundle) {
				t.Error("the bundle changed")
			}
		})
	}
}

func TestBundleThatIsASymlinkFailsTheStart(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	root := f.read(t, rootFileName)
	target := filepath.Join(f.keys, rootFileName)
	if err := os.Remove(f.bundle); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, f.bundle); err != nil {
		t.Fatal(err)
	}
	if _, err := f.open(t); err == nil {
		t.Fatal("OpenCerts wrote through a symlinked bundle")
	}
	if got, err := os.Readlink(f.bundle); err != nil || got != target {
		t.Errorf("the link now reads %q, %v", got, err)
	}
	if !bytes.Equal(f.read(t, rootFileName), root) {
		t.Error("the root file changed")
	}
}
