//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpserver

import (
	"bytes"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// fifoNeverOpened runs call while this goroutine tries to open fifo for
// writing without blocking, which succeeds only while a reader holds it open
// (fifo(7)), and fails the test if that ever happened: the code under test
// never opens what is at a name before it knows it is a directory or a
// regular file. The writer's open also lets a reader waiting in open(2) go
// on, so a regression ends instead of hanging.
func fifoNeverOpened(t *testing.T, fifo string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	opened := false
	for {
		select {
		case <-done:
			if opened {
				t.Error("the call opened the FIFO at the name for reading")
			}
			return
		default:
		}
		if f, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil { // #nosec G304 -- the test's own FIFO
			_ = f.Close()
			opened = true
		}
		runtime.Gosched()
	}
}

// TestKeyRootRefusesALinkPutAtTheName checks that a link put at Dir's name
// between the create and the open, to another directory the process owns,
// fails the start instead of holding the key files.
func TestKeyRootRefusesALinkPutAtTheName(t *testing.T) {
	other := t.TempDir()
	swapKeyDir(t, func(dir string) {
		if err := os.Symlink(other, dir); err != nil {
			t.Error(err)
		}
	})
	root, err := openKeyRoot(filepath.Join(t.TempDir(), "keys"), slog.New(slog.DiscardHandler))
	if root != nil {
		_ = root.Close()
	}
	if !errors.Is(err, filesafe.ErrSymlinkTarget) {
		t.Errorf("openKeyRoot: %v, want ErrSymlinkTarget for the link at the name", err)
	}
}

// TestKeyRootDoesNotWaitOnAFIFO checks that a FIFO put at Dir's name between
// the create and the open fails the start at once as not a directory.
func TestKeyRootDoesNotWaitOnAFIFO(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys")
	swapKeyDir(t, func(dir string) {
		if err := syscall.Mkfifo(dir, 0o600); err != nil {
			t.Error(err)
		}
	})
	var err error
	fifoNeverOpened(t, keys, func() {
		var root *os.Root
		root, err = openKeyRoot(keys, slog.New(slog.DiscardHandler))
		if root != nil {
			_ = root.Close()
		}
	})
	if !errors.Is(err, filesafe.ErrNotDirectory) {
		t.Errorf("openKeyRoot: %v, want ErrNotDirectory for the FIFO at the name", err)
	}
}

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
