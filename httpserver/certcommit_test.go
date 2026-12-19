//go:build unix

package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// replayRename swaps writeKeyFile for one that leaves install's bytes at the
// name at 0600 (nothing when install is nil) and reports a rename error
// carrying errno, the replay rename(2) allows on NFS.
func replayRename(t *testing.T, dir string, install []byte, errno syscall.Errno) {
	t.Helper()
	replayRenameAt(t, dir, install, 0o600, errno)
}

func replayRenameAt(t *testing.T, dir string, install []byte, mode os.FileMode, errno syscall.Errno) {
	t.Helper()
	prev := writeKeyFile
	t.Cleanup(func() { writeKeyFile = prev })
	writeKeyFile = func(_ context.Context, _ *os.Root, name string, _ []byte, _ *slog.Logger) error {
		if install != nil {
			putFile(t, dir, name, install, mode)
		}
		return writeFailure(filesafe.PhaseRename, &os.LinkError{Op: "rename", Old: "tmp", New: name, Err: errno})
	}
}

// raceKeyOpens swaps openKeyFile for one that answers name's open as a
// lookup that raced, whose cause is ENOENT, as filesafe answers a file
// present before and after the open but not at it.
func raceKeyOpens(t *testing.T, name string) {
	t.Helper()
	prev := openKeyFile
	t.Cleanup(func() { openKeyFile = prev })
	openKeyFile = func(root *os.Root, n string) (*os.File, os.FileInfo, error) {
		if n == name {
			return nil, nil, fmt.Errorf("%w: %w", filesafe.ErrRaced, syscall.ENOENT)
		}
		return prev(root, n)
	}
}

// TestCommitReadBackAtAWiderModeSucceeds checks that the read-back adopts the
// intended pair whatever its mode, with the rename's warning and no reach
// line: the read-back judges content, not mode.
func TestCommitReadBackAtAWiderModeSucceeds(t *testing.T) {
	d, dir, logs := testKeyDir(t)
	p, b := encodedRoot(t)
	replayRenameAt(t, dir, b, 0o640, syscall.EIO)
	if err := d.commit(t.Context(), candidateFileName, p, nil); err != nil {
		t.Fatalf("commit: %v, want nil once the intended pair is at the name", err)
	}
	if n := warnLines(logs); n != 1 {
		t.Errorf("%d Warn lines, want the rename's only:\n%s", n, logs)
	}
	if strings.Contains(logs.String(), msgFileReachable) {
		t.Errorf("the read-back logged a reach line:\n%s", logs)
	}
}

// TestCommitReadBackThatRacedIsNotAbsence checks that a read-back whose
// lookup raced decides nothing: the commit fails with both causes, neither
// taken for an empty name nor moving what the name holds.
func TestCommitReadBackThatRacedIsNotAbsence(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	p, b := encodedRoot(t)
	replayRename(t, dir, b, syscall.EIO)
	raceKeyOpens(t, candidateFileName)
	err := d.commit(t.Context(), candidateFileName, p, nil)
	if !errors.Is(err, filesafe.ErrRaced) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("commit: %v, want the rename error and the race", err)
	}
	if rr, ok := errors.AsType[*RootRefusalError](err); ok {
		t.Errorf("commit refused %v, want nothing moved", rr)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, candidateFileName)); !bytes.Equal(got, b) {
		t.Error("the file at the name changed")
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
	want := writeFailure(filesafe.PhaseTempSync, syscall.EIO)
	writeKeyFile = func(_ context.Context, _ *os.Root, name string, _ []byte, _ *slog.Logger) error {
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
				if rr.Found != fp || rr.File() != "" {
					t.Errorf("Found %x File %q, want the surprise's fingerprint and no file", rr.Found, rr.File())
				}
			} else if rr.File() != candidateFileName || rr.Found != ([sha256.Size]byte{}) {
				t.Errorf("File %q Found %x, want the file named and no fingerprint", rr.File(), rr.Found)
			}
			if rr.Sibling() != sibling {
				t.Errorf("Sibling %q, want %q", rr.Sibling(), sibling)
			}
			var we *filesafe.WriteError
			if !errors.As(err, &we) || we.Phase != filesafe.PhaseRename {
				t.Errorf("Unwrap does not reach the rename's *filesafe.WriteError: %v", err)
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
		sibling = rr.Sibling()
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
		t.Errorf("refusal %v does not carry both errors", err)
	}
	if rr.Sibling() != "" {
		t.Errorf("Sibling %q, want none: the move did not take", rr.Sibling())
	}
	if !strings.Contains(err.Error(), "remove it") {
		t.Errorf("message %q does not say to remove the file", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, rootFileName)); !bytes.Equal(got, surprise) {
		t.Error("the surprise is no longer at its name")
	}
}

// unreadableSibling matches the name a file that cannot be read is moved to:
// its own name, ".refused-unreadable-" and 32 lowercase hex digits.
var unreadableSibling = regexp.MustCompile(`^` + regexp.QuoteMeta(candidateFileName) + `\.refused-unreadable-[0-9a-f]{32}$`)

func TestCommitMovingTwoUnreadableFilesKeepsBoth(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	moved := map[string][]byte{}
	for _, fill := range []byte{'a', 'b'} {
		over := bytes.Repeat([]byte{fill}, maxKeyFileBytes+1)
		p, _ := encodedRoot(t)
		replayRename(t, dir, over, syscall.EIO)
		var rr *RootRefusalError
		if !errors.As(d.commit(t.Context(), candidateFileName, p, nil), &rr) {
			t.Fatal("commit did not refuse")
		}
		if !unreadableSibling.MatchString(rr.Sibling()) || rr.File() != candidateFileName {
			t.Fatalf("Sibling %q File %q, want a random unreadable sibling and the file named", rr.Sibling(), rr.File())
		}
		moved[rr.Sibling()] = over
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || len(moved) != 2 {
		t.Fatalf("directory holds %v, want both moved files", entries)
	}
	for sibling, want := range moved {
		if got, _ := os.ReadFile(filepath.Join(dir, sibling)); !bytes.Equal(got, want) {
			t.Errorf("%s does not hold the file moved to it", sibling)
		}
	}
}

// commitUnreadableAmongTaken commits over an unreadable file with the first
// taken of two fixed draws already held by earlier siblings, and returns the
// refusal, the bytes left at the name and the oversized file's bytes.
func commitUnreadableAmongTaken(t *testing.T, taken int) unreadableCommit {
	t.Helper()
	d, dir, _ := testKeyDir(t)
	for _, s := range unreadableDraws[:taken] {
		putFile(t, dir, candidateFileName+".refused-unreadable-"+s, earlierMove, 0o600)
	}
	prev := unreadableSuffix
	t.Cleanup(func() { unreadableSuffix = prev })
	n := 0
	unreadableSuffix = func() string { n++; return unreadableDraws[min(n, len(unreadableDraws))-1] }
	over := bytes.Repeat([]byte{'a'}, maxKeyFileBytes+1)
	p, _ := encodedRoot(t)
	replayRename(t, dir, over, syscall.EIO)
	err := d.commit(t.Context(), candidateFileName, p, nil)
	var rr *RootRefusalError
	if !errors.As(err, &rr) {
		t.Fatalf("commit: %v, want a *RootRefusalError", err)
	}
	for _, s := range unreadableDraws[:taken] {
		if got, _ := os.ReadFile(filepath.Join(dir, candidateFileName+".refused-unreadable-"+s)); !bytes.Equal(got, earlierMove) {
			t.Errorf("the earlier sibling %s was replaced", s)
		}
	}
	atName, _ := os.ReadFile(filepath.Join(dir, candidateFileName))
	return unreadableCommit{rr: rr, err: err, atName: atName, over: over, dir: dir}
}

type unreadableCommit struct {
	err    error
	rr     *RootRefusalError
	dir    string
	atName []byte
	over   []byte
}

var (
	unreadableDraws = []string{strings.Repeat("0", 32), strings.Repeat("1", 32)}
	earlierMove     = []byte("an earlier move")
)

func TestCommitUnreadableFileTakesASecondDraw(t *testing.T) {
	c := commitUnreadableAmongTaken(t, 1)
	want := candidateFileName + ".refused-unreadable-" + unreadableDraws[1]
	if c.rr.Sibling() != want || c.atName != nil {
		t.Errorf("Sibling %q, name holds %d bytes; want the move to %q", c.rr.Sibling(), len(c.atName), want)
	}
	if got, _ := os.ReadFile(filepath.Join(c.dir, want)); !bytes.Equal(got, c.over) {
		t.Error("the second draw does not hold the moved file")
	}
}

func TestCommitUnreadableFileStaysWhenBothDrawsAreTaken(t *testing.T) {
	c := commitUnreadableAmongTaken(t, 2)
	if c.rr.Sibling() != "" || !bytes.Equal(c.atName, c.over) {
		t.Errorf("Sibling %q, name holds %d bytes; want the file left at its name", c.rr.Sibling(), len(c.atName))
	}
	if !errors.Is(c.err, fs.ErrExist) || !errors.Is(c.err, syscall.EIO) {
		t.Errorf("refusal %v does not carry the taken name and the rename error", c.err)
	}
}

// writeFailure fakes a failed key file write at phase over cause. It joins
// the two because only that compiles against filesafe dev.3 and the next
// tag; switch to filesafetest.WriteError at the bump.
func writeFailure(phase filesafe.WritePhase, cause error) error {
	return errors.Join(&filesafe.WriteError{Phase: phase}, cause)
}
