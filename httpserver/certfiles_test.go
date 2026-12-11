//go:build unix

package httpserver

import (
	"bytes"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
)

// testKeyDir is a keyDir over a fresh temporary directory, logging into the
// returned buffer.
func testKeyDir(t *testing.T) (*keyDir, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	var logs bytes.Buffer
	return &keyDir{root: root, logger: slog.New(slog.NewTextHandler(&logs, nil))}, dir, &logs
}

// putFile writes b at dir/name with exactly mode, whatever the umask.
func putFile(t *testing.T, dir, name string, b []byte, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func encodedRoot(t *testing.T) (*certPair, []byte) {
	t.Helper()
	p, err := newRoot(rand.Reader, time.Now(), "keyfiles.test")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.encode()
	if err != nil {
		t.Fatal(err)
	}
	return p, b
}

func TestKeyFileReadsAPairAtMode0600(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	p, b := encodedRoot(t)
	putFile(t, dir, rootFileName, b, 0o600)
	got, err := d.load(t.Context(), rootFileName)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if fingerprint(got.cert.Raw) != fingerprint(p.cert.Raw) {
		t.Error("load returned another certificate")
	}
}

func TestKeyFileRefusesAnyOtherMode(t *testing.T) {
	for _, tc := range []struct {
		octal string
		mode  os.FileMode
	}{{"0640", 0o640}, {"0400", 0o400}, {"0700", 0o700}} {
		t.Run(tc.octal, func(t *testing.T) {
			d, dir, _ := testKeyDir(t)
			_, b := encodedRoot(t)
			putFile(t, dir, rootFileName, b, tc.mode)
			_, err := d.read(t.Context(), rootFileName)
			if err == nil {
				t.Fatalf("read at %s: nil error, want a mode refusal", tc.octal)
			}
			msg := err.Error()
			for _, want := range []string{rootFileName, tc.octal, "0600"} {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q does not name %q", msg, want)
				}
			}
		})
	}
}

func TestKeyFileRefusesASymlink(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	_, b := encodedRoot(t)
	putFile(t, dir, "real.pem", b, 0o600)
	if err := os.Symlink("real.pem", filepath.Join(dir, rootFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.read(t.Context(), rootFileName); !errors.Is(err, filesafe.ErrSymlinkTarget) {
		t.Errorf("read through a symlink: %v, want ErrSymlinkTarget", err)
	}
}

func TestKeyFileRefusesAFIFO(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	if err := syscall.Mkfifo(filepath.Join(dir, rootFileName), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.read(t.Context(), rootFileName); !errors.Is(err, filesafe.ErrNotRegular) {
		t.Errorf("read of a FIFO: %v, want ErrNotRegular", err)
	}
}

// fakeInfo is a FileInfo whose owner a test sets, since tests run as root.
type fakeInfo struct {
	sys  any
	mode os.FileMode
}

func (f fakeInfo) Name() string      { return rootFileName }
func (fakeInfo) Size() int64         { return 0 }
func (f fakeInfo) Mode() os.FileMode { return f.mode }
func (fakeInfo) ModTime() time.Time  { return time.Time{} }
func (fakeInfo) IsDir() bool         { return false }
func (f fakeInfo) Sys() any          { return f.sys }
func (fakeInfo) String() string      { return "" }

func TestKeyFileRefusesAnotherOwner(t *testing.T) {
	const euid = 1000
	for _, tc := range []struct {
		name  string
		sys   any
		owner int64
	}{
		{name: "another uid", sys: &syscall.Stat_t{Uid: 4242}, owner: 4242},
		{name: "no stat", sys: nil, owner: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkKeyFile(rootFileName, fakeInfo{sys: tc.sys, mode: 0o600}, euid)
			if !errors.Is(err, filesafe.ErrNotOwned) {
				t.Fatalf("checkKeyFile: %v, want ErrNotOwned", err)
			}
			var ne *filesafe.NotOwnedError
			if !errors.As(err, &ne) || ne.Owner != tc.owner || ne.EUID != euid || ne.Name != rootFileName {
				t.Errorf("checkKeyFile = %#v, want owner %d, euid %d, name %s", ne, tc.owner, euid, rootFileName)
			}
		})
	}
	if err := checkKeyFile(rootFileName, fakeInfo{sys: &syscall.Stat_t{Uid: euid}, mode: 0o600}, euid); err != nil {
		t.Errorf("checkKeyFile for the owner at 0600: %v", err)
	}
}

func TestKeyFileWriteIsOwnerOnly(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	p, _ := encodedRoot(t)
	if err := d.write(t.Context(), leafFileName, p); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, leafFileName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("written mode %v, want 0600", fi.Mode().Perm())
	}
	if _, err := d.load(t.Context(), leafFileName); err != nil {
		t.Errorf("load of the written file: %v", err)
	}
}
