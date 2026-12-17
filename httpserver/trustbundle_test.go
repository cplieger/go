//go:build unix

package httpserver

import (
	"bytes"
	"errors"
	"io/fs"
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
		alias{"a parent whose own parent is missing", filepath.Join(f.dir, "missing", "tls-public", "bundle.pem")},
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

func TestOpenCertsCreatesTheBundleDirectory(t *testing.T) {
	prev := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(prev) })
	f := newCertsFixture(t)
	f.bundle = filepath.Join(f.dir, "tls-public", "bundle.pem")
	f.mustOpen(t)
	fi, err := os.Stat(filepath.Dir(f.bundle))
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); !fi.IsDir() || got != 0o755 {
		t.Errorf("bundle directory mode %v, want a directory at 0755", fi.Mode())
	}
	if _, err := os.Stat(f.bundle); err != nil {
		t.Errorf("the bundle was not written: %v", err)
	}
}

func TestOpenCertsCreatesOnlyTheBundlesOwnDirectory(t *testing.T) {
	f := newCertsFixture(t)
	missing := filepath.Join(f.dir, "missing-canary7Q")
	f.bundle = filepath.Join(missing, "tls-public", "bundle.pem")
	_, err := f.open(t)
	if want := "httpserver: the directory of CertConfig.TrustBundleFile cannot be resolved: " + syscall.ENOENT.Error(); err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v holds an *fs.PathError or lost the not-exist class", err)
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Errorf("an ancestor of the bundle's directory was created: %v", err)
	}
}

func TestOpenCertsCreatesNoBundleDirectoryThroughASymlink(t *testing.T) {
	f := newCertsFixture(t)
	target := filepath.Join(f.dir, "elsewhere")
	link := filepath.Join(f.dir, "tls-public")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.bundle = filepath.Join(link, "bundle.pem")
	if _, err := f.open(t); err == nil || !strings.Contains(err.Error(), "TrustBundleFile") {
		t.Errorf("error %v, want a start failure naming CertConfig.TrustBundleFile", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Errorf("the dangling link's target was created: %v", err)
	}
}

func TestOpenCertsRefusesAKeyFileBundleInAFreshDir(t *testing.T) {
	f := newCertsFixture(t)
	f.bundle = filepath.Join(f.keys, "Root.Pem")
	_, err := f.open(t)
	if err == nil || !strings.Contains(err.Error(), "names the key file root.pem in CertConfig.Dir") {
		t.Fatalf("error %v, want the key-file refusal", err)
	}
	if f.exists("Root.Pem") || f.exists(rootFileName) {
		t.Error("a file was written at a private name")
	}
}
