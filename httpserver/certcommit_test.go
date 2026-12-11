//go:build unix

package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// replayRename swaps writeKeyFile for one that leaves install's bytes at the
// name (nothing when install is nil) and reports a rename error carrying
// errno, the replay rename(2) allows on NFS.
func replayRename(t *testing.T, dir string, install []byte, errno syscall.Errno) {
	t.Helper()
	prev := writeKeyFile
	t.Cleanup(func() { writeKeyFile = prev })
	writeKeyFile = func(_ context.Context, _ *os.Root, name string, _ []byte) error {
		if install != nil {
			putFile(t, dir, name, install, 0o600)
		}
		return &filesafe.WriteError{
			Phase: filesafe.PhaseRename, Name: name,
			Err: &os.LinkError{Op: "rename", Old: "tmp", New: name, Err: errno},
		}
	}
}

func warnLines(logs *bytes.Buffer) int { return strings.Count(logs.String(), "level=WARN") }

func TestCommitTakenWithAnErrorSucceeds(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.ENOENT} {
		t.Run(errno.Error(), func(t *testing.T) {
			d, dir, logs := testKeyDir(t)
			p, b := encodedRoot(t)
			replayRename(t, dir, b, errno)
			if err := d.commit(t.Context(), candidateFileName, p, nil); err != nil {
				t.Fatalf("commit: %v, want nil once the intended pair is at the name", err)
			}
			if n := warnLines(logs); n != 1 {
				t.Errorf("%d Warn lines, want 1:\n%s", n, logs)
			}
			if !strings.Contains(logs.String(), candidateFileName) || strings.Contains(logs.String(), "PRIVATE KEY") {
				t.Errorf("Warn must name the file and carry no key material:\n%s", logs)
			}
		})
	}
}

func TestCommitLeavingThePreviousFileFails(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	old, oldBytes := encodedRoot(t)
	putFile(t, dir, rootFileName, oldBytes, 0o600)
	p, _ := encodedRoot(t)
	replayRename(t, dir, nil, syscall.EIO)
	prev := fingerprint(old.cert.Raw)
	err := d.commit(t.Context(), rootFileName, p, &prev)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("commit: %v, want the rename error", err)
	}
	if rr, ok := errors.AsType[*RootRefusalError](err); ok {
		t.Errorf("commit refused %v, want the plain write error", rr)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, rootFileName)); !bytes.Equal(got, oldBytes) {
		t.Error("the previous root file changed")
	}
}

func TestCommitLeavingNothingFails(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	p, _ := encodedRoot(t)
	replayRename(t, dir, nil, syscall.EIO)
	err := d.commit(t.Context(), candidateFileName, p, nil)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("commit: %v, want the rename error", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, candidateFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the name holds something: %v", err)
	}
}

func TestCommitBeforeTheRenameReturnsUnchanged(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	_, other := encodedRoot(t)
	p, _ := encodedRoot(t)
	prevWrite := writeKeyFile
	t.Cleanup(func() { writeKeyFile = prevWrite })
	want := &filesafe.WriteError{Phase: filesafe.PhaseTempSync, Err: syscall.EIO}
	writeKeyFile = func(_ context.Context, _ *os.Root, name string, _ []byte) error {
		putFile(t, dir, name, other, 0o600)
		return want
	}
	if err := d.commit(t.Context(), candidateFileName, p, nil); err != want {
		t.Fatalf("commit: %v, want the sync error unchanged", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, candidateFileName)); !bytes.Equal(got, other) {
		t.Error("a pre-rename failure moved the file")
	}
}

func TestCommitFindingAnotherFileMovesItAside(t *testing.T) {
	_, surprise := encodedRoot(t)
	sum := sha256.Sum256([]byte("not a pem pair"))
	for _, tc := range []struct {
		name    string
		found   []byte
		loads   bool
		sibling string
	}{
		{name: "another fingerprint", found: surprise, loads: true},
		{
			name: "does not load", found: []byte("not a pem pair"),
			sibling: candidateFileName + ".refused-unloadable-" + hex.EncodeToString(sum[:]),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, logs := testKeyDir(t)
			p, _ := encodedRoot(t)
			replayRename(t, dir, tc.found, syscall.EIO)
			err := d.commit(t.Context(), candidateFileName, p, nil)
			var rr *RootRefusalError
			if !errors.As(err, &rr) {
				t.Fatalf("commit: %v, want a *RootRefusalError", err)
			}
			if rr.Intended != fingerprint(p.cert.Raw) {
				t.Error("Intended is not the minted fingerprint")
			}
			sibling := tc.sibling
			if tc.loads {
				found, derr := decodePair(tc.found)
				if derr != nil {
					t.Fatal(derr)
				}
				fp := fingerprint(found.cert.Raw)
				sibling = candidateFileName + ".refused-" + hex.EncodeToString(fp[:])
				if rr.Found != fp || rr.File != "" {
					t.Errorf("Found %x File %q, want the surprise's fingerprint and no file", rr.Found, rr.File)
				}
			} else if rr.File != candidateFileName || rr.Found != ([sha256.Size]byte{}) {
				t.Errorf("File %q Found %x, want the file named and no fingerprint", rr.File, rr.Found)
			}
			if rr.Sibling != sibling {
				t.Errorf("Sibling %q, want %q", rr.Sibling, sibling)
			}
			var we *filesafe.WriteError
			if !errors.As(err, &we) || we.Phase != filesafe.PhaseRename {
				t.Errorf("Unwrap does not reach the rename's *filesafe.WriteError: %v", rr.Err)
			}
			if got, rerr := os.ReadFile(filepath.Join(dir, sibling)); rerr != nil || !bytes.Equal(got, tc.found) {
				t.Errorf("sibling bytes changed or missing: %v", rerr)
			}
			if _, lerr := os.Lstat(filepath.Join(dir, candidateFileName)); !errors.Is(lerr, fs.ErrNotExist) {
				t.Errorf("the name still holds a file: %v", lerr)
			}
			if !strings.Contains(logs.String(), sibling) {
				t.Errorf("no Warn names the sibling:\n%s", logs)
			}
		})
	}
}

func TestCommitMovingTheSameCertificateTwiceLosesNothing(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	_, surprise := encodedRoot(t)
	var sibling string
	for range 2 {
		p, _ := encodedRoot(t)
		replayRename(t, dir, surprise, syscall.EIO)
		var rr *RootRefusalError
		if !errors.As(d.commit(t.Context(), candidateFileName, p, nil), &rr) {
			t.Fatal("commit did not refuse")
		}
		sibling = rr.Sibling
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != sibling {
		t.Fatalf("directory holds %v, want only %s", entries, sibling)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, sibling)); !bytes.Equal(got, surprise) {
		t.Error("the sibling's bytes changed")
	}
}

func TestCommitWhoseMoveFailsCarriesBothErrors(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	_, surprise := encodedRoot(t)
	p, _ := encodedRoot(t)
	replayRename(t, dir, surprise, syscall.EIO)
	moveErr := errors.New("move failed")
	prev := renameAside
	t.Cleanup(func() { renameAside = prev })
	renameAside = func(*os.Root, string, string) error { return moveErr }
	err := d.commit(t.Context(), rootFileName, p, nil)
	var rr *RootRefusalError
	if !errors.As(err, &rr) {
		t.Fatalf("commit: %v, want a *RootRefusalError", err)
	}
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, moveErr) {
		t.Errorf("refusal %v does not carry both errors", rr.Err)
	}
	if rr.Sibling != "" {
		t.Errorf("Sibling %q, want none: the move did not take", rr.Sibling)
	}
	if !strings.Contains(err.Error(), "remove it") {
		t.Errorf("message %q does not say to remove the file", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, rootFileName)); !bytes.Equal(got, surprise) {
		t.Error("the surprise is no longer at its name")
	}
}
