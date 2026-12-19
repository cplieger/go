//go:build unix

package httpserver

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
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
	return &keyDir{root: root, logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}, dir, &logs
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

// standInOwner makes checkKeyFile refuse every key file as another uid's
// after filesafe's own check of it, since a test cannot chown.
func standInOwner(t *testing.T) {
	t.Helper()
	prev := checkKeyFile
	t.Cleanup(func() { checkKeyFile = prev })
	checkKeyFile = func(f *os.File) (*filesafe.Reach, error) {
		if _, err := prev(f); err != nil {
			t.Errorf("filesafe's own check: %v", err)
		}
		return nil, fmt.Errorf("stand-in: %w", filesafe.ErrNotOwned)
	}
}

// TestKeyFileRefusesAnotherOwner checks that a key file another uid owns is
// refused with filesafe.ErrNotOwned and logs no reach line, and that the
// read-back of a commit moves it aside under its bytes' hash, whatever pair
// it holds, so it is never adopted.
func TestKeyFileRefusesAnotherOwner(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		d, dir, logs := testKeyDir(t)
		_, b := encodedRoot(t)
		putFile(t, dir, rootFileName, b, 0o640)
		standInOwner(t)
		if got, err := d.read(t.Context(), rootFileName); !errors.Is(err, filesafe.ErrNotOwned) || got != nil {
			t.Errorf("read = %d bytes, %v; want none and ErrNotOwned", len(got), err)
		}
		if strings.Contains(logs.String(), msgFileReachable) {
			t.Errorf("a refused file got a reach line:\n%s", logs)
		}
	})
	t.Run("commit read-back", func(t *testing.T) {
		d, dir, _ := testKeyDir(t)
		p, b := encodedRoot(t)
		replayRename(t, dir, b, syscall.EIO)
		standInOwner(t)
		err := d.commit(t.Context(), candidateFileName, p, nil)
		sum := sha256.Sum256(b)
		sibling := candidateFileName + ".refused-unloadable-" + hex.EncodeToString(sum[:])
		var rr *RootRefusalError
		if !errors.As(err, &rr) || rr.Sibling() != sibling {
			t.Fatalf("commit: %v, want a *RootRefusalError moving the file to %s", err, sibling)
		}
		var we *filesafe.WriteError
		if !errors.Is(err, filesafe.ErrNotOwned) || !errors.As(err, &we) || we.Phase != filesafe.PhaseRename {
			t.Errorf("commit: %v, want both the ownership refusal and the rename error underneath", err)
		}
		if got, rerr := os.ReadFile(filepath.Join(dir, sibling)); rerr != nil || !bytes.Equal(got, b) {
			t.Errorf("sibling bytes changed or missing: %v", rerr)
		}
	})
}

// TestKeyFileWritesLogToTheKeyDirLogger checks that a key-file write sends
// filesafe's lines to the store's logger and none to slog.Default. Off Linux
// filesafe proves no reach, so the write warns there once; on Linux the
// write logs nothing, so only the darwin leg can catch a lost logger.
func TestKeyFileWritesLogToTheKeyDirLogger(t *testing.T) {
	def := &captureMessages{}
	swapDefaultLogger(t, slog.New(def))
	d, _, logs := testKeyDir(t)
	p, _ := encodedRoot(t)
	if err := d.writeLeaf(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if got := def.snapshot(); len(got) != 0 {
		t.Errorf("slog.Default received %d lines, first %q; want none", len(got), got[0].Message)
	}
	if all := strings.Count(logs.String(), "filesafe: private file"); runtime.GOOS == "linux" && all != 0 {
		t.Errorf("%d file lines for an owner-only write on Linux, want none:\n%s", all, logs)
	}
	if runtime.GOOS != "linux" {
		all := strings.Count(logs.String(), "filesafe: private file")
		warns := strings.Count(logs.String(), `level=WARN msg="filesafe: private file is not shown owner-only"`)
		if all != 1 || warns != 1 {
			t.Errorf("%d file lines, %d of them Warn, on the store's logger; want one Warn:\n%s", all, warns, logs)
		}
	}
}

func TestKeyFileWriteIsOwnerOnly(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	p, _ := encodedRoot(t)
	if err := d.writeLeaf(t.Context(), p); err != nil {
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

// TestRacedRootReadIsNotAbsence checks that a root file whose lookup raced
// fails the start as unreadable instead of reading as absent, which would
// create a root over the one at the name.
func TestRacedRootReadIsNotAbsence(t *testing.T) {
	f := newCertsFixture(t)
	if err := f.mustOpen(t).Close(); err != nil {
		t.Fatal(err)
	}
	key := f.read(t, rootFileName)
	raceKeyOpens(t, rootFileName)
	c, err := f.open(t)
	if c != nil {
		t.Cleanup(func() { _ = c.Close() })
	}
	if rr, ok := errors.AsType[*RootRefusalError](err); !ok || rr.Reason() != RootFileUnreadable {
		t.Errorf("OpenCerts: %v, want RootFileUnreadable", err)
	}
	if !bytes.Equal(f.read(t, rootFileName), key) {
		t.Error("the root file was replaced")
	}
}
