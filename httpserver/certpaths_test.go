package httpserver

import (
	"bytes"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// TestKeyRootUsesDirCleaned checks that the store opens the directory
// filesafe created, Dir cleaned, where a ".." after a link would otherwise
// resolve through the link to another directory.
func TestKeyRootUsesDirCleaned(t *testing.T) {
	tmp := t.TempDir()
	sub := filepath.Join(tmp, "elsewhere", "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "elsewhere", "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	root, err := openKeyRoot(tmp+"/link/../keys", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("openKeyRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	got, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(filepath.Join(tmp, "keys"))
	if err != nil {
		t.Fatalf("the cleaned Dir was not created: %v", err)
	}
	if !os.SameFile(got, want) {
		t.Error("the store opened another directory than the cleaned Dir filesafe created")
	}
}

// TestBundleWriteStaysInTheDirectoryItChecked checks that a bundle whose
// name is a key file's, in a directory of its own, is written into the
// directory the start compared with Dir even when a link to Dir is put at
// that directory's path before the write.
func TestBundleWriteStaysInTheDirectoryItChecked(t *testing.T) {
	f := newCertsFixture(t)
	pub := filepath.Join(f.dir, "tls-public")
	f.bundle = filepath.Join(pub, rootFileName)
	if err := f.mustOpen(t).Close(); err != nil {
		t.Fatal(err)
	}
	key := f.read(t, rootFileName)
	if err := os.Remove(f.bundle); err != nil {
		t.Fatal(err)
	}
	prev := checkKeyFile
	t.Cleanup(func() { checkKeyFile = prev })
	var once sync.Once
	checkKeyFile = func(fl *os.File) (*filesafe.Reach, error) {
		once.Do(func() {
			if err := os.Rename(pub, pub+".away"); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(f.keys, pub); err != nil {
				t.Error(err)
			}
		})
		return prev(fl)
	}
	c, err := f.open(t)
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if !bytes.Equal(f.read(t, rootFileName), key) {
		t.Error("the bundle write replaced the root key file")
	}
	b, err := os.ReadFile(filepath.Join(pub+".away", rootFileName))
	if err != nil {
		t.Fatalf("the bundle is not in the directory the start checked: %v", err)
	}
	blk, rest := pem.Decode(b)
	if blk == nil || blk.Type != pemCertificate || fingerprint(blk.Bytes) != c.RootFingerprint() || len(bytes.TrimSpace(rest)) != 0 {
		t.Error("the bundle written there is not the root's certificate alone")
	}
}

// TestCommitMoveErrorIsReduced checks that a failed move aside reaches the
// refusal and its Warn line as its errno, without the paths in Dir its
// *os.LinkError names.
func TestCommitMoveErrorIsReduced(t *testing.T) {
	d, dir, logs := testKeyDir(t)
	_, surprise := encodedRoot(t)
	p, _ := encodedRoot(t)
	replayRename(t, dir, surprise, syscall.EIO)
	prev := renameAside
	t.Cleanup(func() { renameAside = prev })
	renameAside = func(_ *os.Root, name, sibling string) error {
		return &os.LinkError{Op: "renameat", Old: filepath.Join(dir, name), New: filepath.Join(dir, sibling), Err: syscall.EXDEV}
	}
	err := d.commit(t.Context(), rootFileName, p, nil)
	if !errors.Is(err, syscall.EXDEV) {
		t.Fatalf("commit: %v, want the move's errno", err)
	}
	for _, text := range append(errorTexts(err), logs.String()) {
		if strings.Contains(text, dir) {
			t.Errorf("a path in Dir reached the error tree or the log: %q", text)
		}
	}
}

// TestKeyFileCheckErrorIsReduced checks that a failed descriptor stat in the
// key-file check reaches the caller as its errno, without the path in Dir its
// *fs.PathError names.
func TestKeyFileCheckErrorIsReduced(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	_, b := encodedRoot(t)
	putFile(t, dir, rootFileName, b, 0o600)
	prev := checkKeyFile
	t.Cleanup(func() { checkKeyFile = prev })
	checkKeyFile = func(f *os.File) (*filesafe.Reach, error) {
		return nil, &fs.PathError{Op: "fstat", Path: f.Name(), Err: syscall.EIO}
	}
	_, err := d.read(t.Context(), rootFileName)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("read: %v, want the check's errno", err)
	}
	for _, text := range errorTexts(err) {
		if strings.Contains(text, dir) {
			t.Errorf("a path in Dir reached the error tree: %q", text)
		}
	}
}
