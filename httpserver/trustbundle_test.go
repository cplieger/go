//go:build unix

package httpserver

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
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

// TestBundleDirReplacedAfterItsCreateIsRefused checks that what is put at
// the bundle directory's name between its create and its open fails the
// start before any chmod: a link (to Dir here), Dir itself moved there, a
// directory holding an entry, or one another uid owns, each keeping its own
// mode.
func TestBundleDirReplacedAfterItsCreateIsRefused(t *testing.T) {
	cases := []struct {
		name     string
		put      func(t *testing.T, f *certsFixture, at string) string
		want     error
		needRoot bool
	}{
		{"a link to Dir", func(t *testing.T, f *certsFixture, at string) string {
			if err := os.Symlink(f.keys, at); err != nil {
				t.Fatal(err)
			}
			return f.keys
		}, filesafe.ErrSymlinkTarget, false},
		{"Dir moved there", func(t *testing.T, f *certsFixture, at string) string {
			if err := os.Rename(f.keys, at); err != nil {
				t.Fatal(err)
			}
			return at
		}, filesafe.ErrRaced, false},
		{"a directory holding an entry", func(t *testing.T, f *certsFixture, at string) string {
			if err := os.Mkdir(at, 0o700); err != nil {
				t.Fatal(err)
			}
			putFile(t, at, "private", []byte("x"), 0o600)
			return at
		}, filesafe.ErrRaced, false},
		{"an empty directory another uid owns", func(t *testing.T, _ *certsFixture, at string) string {
			if err := os.Mkdir(at, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(at, 568, 568); err != nil {
				t.Fatal(err)
			}
			return at
		}, filesafe.ErrNotOwned, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.needRoot && os.Geteuid() != 0 {
				t.Skip("only root can make a directory another uid owns")
			}
			f := newCertsFixture(t)
			f.bundle = filepath.Join(f.dir, "tls-public", "bundle.pem")
			prev := mkBundleDir
			t.Cleanup(func() { mkBundleDir = prev })
			var kept string
			mkBundleDir = func(parent *os.Root, name string) error {
				if err := prev(parent, name); err != nil {
					t.Fatalf("create: %v", err)
				}
				at := filepath.Join(parent.Name(), name)
				if err := os.Remove(at); err != nil {
					t.Fatal(err)
				}
				kept = tc.put(t, f, at)
				return nil
			}
			c, err := f.open(t)
			if c != nil {
				t.Cleanup(func() { _ = c.Close() })
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("OpenCerts: %v, want %v", err, tc.want)
			}
			fi, err := os.Stat(kept)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != 0o700 {
				t.Errorf("mode %#o, want 0700 kept", got)
			}
		})
	}
}

// TestBundleWithPEMHeadersIsWrittenAgain checks that a bundle whose blocks
// carry PEM headers is replaced at the start: Go's
// x509.CertPool.AppendCertsFromPEM skips such a block.
func TestBundleWithPEMHeadersIsWrittenAgain(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	fp := c.RootFingerprint()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	read := func() []byte {
		b, err := os.ReadFile(f.bundle)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	blk, _ := pem.Decode(read())
	if blk == nil {
		t.Fatal("no PEM block in the bundle")
	}
	blk.Headers = map[string]string{"Comment": "restored"}
	if err := os.WriteFile(f.bundle, pem.EncodeToMemory(blk), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustOpen(t)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(read()) {
		t.Fatal("a Go client loads no certificate from the bundle")
	}
	if got := f.bundleFPs(t); len(got) != 1 || got[0] != fp {
		t.Errorf("bundle %x, want the root alone", got)
	}
}

// TestBundleDirUnderASearchOnlyParentOpens checks that an existing bundle
// directory opens through its own path: its parent needs search permission
// only, as a root-owned 0711 parent gives an app. The test's own parent is
// 0111, search only for its owner too; root reads any directory, so only an
// unprivileged uid tells.
func TestBundleDirUnderASearchOnlyParentOpens(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a search-only directory")
	}
	f := newCertsFixture(t)
	pub := filepath.Join(f.dir, "public")
	if err := os.MkdirAll(filepath.Join(pub, "tls"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pub, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pub, 0o755) })
	f.bundle = filepath.Join(pub, "tls", "bundle.pem")
	c := f.mustOpen(t)
	if got := f.bundleFPs(t); len(got) != 1 || got[0] != c.RootFingerprint() {
		t.Errorf("bundle %x, want the root alone", got)
	}
}

// openPublic opens f's store through the exported OpenCerts and closes it at
// cleanup.
func openPublic(t *testing.T, f *certsFixture) *Certs {
	t.Helper()
	a, _ := NewAuthorities(nil, nil)
	c, err := OpenCerts(t.Context(), f.config(), a)
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestBundleDirThatIsALinkUnderASearchOnlyParentOpens checks that an existing
// bundle directory reached through a link opens: the link is the operator's
// choice, and its parent needs search permission only.
func TestBundleDirThatIsALinkUnderASearchOnlyParentOpens(t *testing.T) {
	f := newCertsFixture(t)
	target, pub := filepath.Join(f.dir, "target"), filepath.Join(f.dir, "public")
	for _, d := range []string{target, pub} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(pub, "tls")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pub, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pub, 0o755) })
	f.bundle = filepath.Join(pub, "tls", "bundle.pem")
	c := openPublic(t, f)
	f.bundle = filepath.Join(target, "bundle.pem")
	if got := f.bundleFPs(t); len(got) != 1 || got[0] != c.RootFingerprint() {
		t.Errorf("bundle %x in the link's target, want the root alone", got)
	}
}

// TestBundleInDirUnderAnotherNameIsWritten checks that a bundle named in
// CertConfig.Dir itself under a name no key file uses is written there, and
// that the found Dir keeps its mode.
func TestBundleInDirUnderAnotherNameIsWritten(t *testing.T) {
	f := newCertsFixture(t)
	f.bundle = filepath.Join(f.keys, "bundle.pem")
	c := openPublic(t, f)
	if got := f.bundleFPs(t); len(got) != 1 || got[0] != c.RootFingerprint() {
		t.Errorf("bundle %x, want the root alone", got)
	}
	fi, err := os.Stat(f.keys)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Errorf("Dir mode %#o, want 0700", got)
	}
}
