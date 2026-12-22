//go:build unix

package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/cplieger/go/filesafe/filesafetest"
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
		return filesafetest.WriteError(filesafe.PhaseRename, &os.LinkError{Op: "rename", Old: "tmp", New: name, Err: errno})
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
	d, dir, _ := testKeyDir(t)
	var logs bytes.Buffer
	d.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	p, b := encodedRoot(t)
	replayRenameAt(t, dir, b, 0o640, syscall.EIO)
	if err := d.commit(t.Context(), candidateFileName, p, nil); err != nil {
		t.Fatalf("commit: %v, want nil once the intended pair is at the name", err)
	}
	var lines []map[string]any
	for dec := json.NewDecoder(&logs); dec.More(); {
		var line map[string]any
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	want := map[string]any{"level": "WARN", "msg": "httpserver: a key file write reported an error after it took effect", "file": candidateFileName, "phase": filesafe.PhaseRename.String()}
	if len(lines) != 1 || !matches(lines[0], want) {
		t.Errorf("lines %v, want the rename's Warn alone with %v and no reach line", lines, want)
	}
}

// matches reports whether line holds every key of want with its value.
func matches(line, want map[string]any) bool {
	for k, v := range want {
		if line[k] != v {
			return false
		}
	}
	return true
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
	if !errors.Is(err, filesafe.ErrRaced) || !errors.Is(err, syscall.ENOENT) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("commit: %v, want the rename error and the race with its cause", err)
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
	want := filesafetest.WriteError(filesafe.PhaseTempSync, syscall.EIO)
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

// movedCommit is a commit's refusal after a move aside, its error, the key
// directory and the surprise file's bytes.
type movedCommit struct {
	rr       *RootRefusalError
	err      error
	dir      string
	surprise []byte
}

// moveAsideWith swaps renameAside for move, commits over a surprise file the
// write left at root.pem, its rename reporting EIO, and answers the refusal.
func moveAsideWith(t *testing.T, move func(root *os.Root, dir, name, sibling string) error) movedCommit {
	t.Helper()
	d, dir, _ := testKeyDir(t)
	_, surprise := encodedRoot(t)
	p, _ := encodedRoot(t)
	replayRename(t, dir, surprise, syscall.EIO)
	prev := renameAside
	t.Cleanup(func() { renameAside = prev })
	renameAside = func(root *os.Root, name, sibling string) error { return move(root, dir, name, sibling) }
	err := d.commit(t.Context(), rootFileName, p, nil)
	rr, ok := errors.AsType[*RootRefusalError](err)
	if !ok {
		t.Fatalf("commit: %v, want a *RootRefusalError", err)
	}
	return movedCommit{rr: rr, err: err, dir: dir, surprise: surprise}
}

// TestCommitMoveThatTookDespiteItsErrorIsMovedAside checks that a move whose
// rename reports an error after taking effect is reported as moved, naming
// the sibling that holds the file, with the rename's error in the cause.
func TestCommitMoveThatTookDespiteItsErrorIsMovedAside(t *testing.T) {
	c := moveAsideWith(t, func(_ *os.Root, dir, name, sibling string) error {
		if err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, sibling)); err != nil {
			t.Fatal(err)
		}
		return syscall.EBUSY
	})
	if c.rr.Reason() != RootKeyFileMovedAside || c.rr.Sibling() == "" {
		t.Fatalf("refusal %v with Sibling %q, want RootKeyFileMovedAside", c.rr.Reason(), c.rr.Sibling())
	}
	if !errors.Is(c.err, syscall.EBUSY) {
		t.Errorf("refusal %v does not carry the rename's error", c.err)
	}
	if got, _ := os.ReadFile(filepath.Join(c.dir, c.rr.Sibling())); !bytes.Equal(got, c.surprise) {
		t.Error("the sibling does not hold the moved file")
	}
}

// TestCommitMoveWhoseSourceVanishedIsNotMoved checks that a failed rename
// whose source was removed meanwhile, leaving the name empty and nothing at
// the sibling, is not reported as a move to that sibling.
func TestCommitMoveWhoseSourceVanishedIsNotMoved(t *testing.T) {
	var sib string
	c := moveAsideWith(t, func(_ *os.Root, dir, name, sibling string) error {
		sib = sibling
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		return syscall.ENOENT
	})
	if c.rr.Reason() != RootKeyFileNotMoved || c.rr.Sibling() != "" {
		t.Errorf("refusal %v with Sibling %q, want RootKeyFileNotMoved and none", c.rr.Reason(), c.rr.Sibling())
	}
	if !errors.Is(c.err, syscall.ENOENT) {
		t.Errorf("refusal %v does not carry the rename error", c.err)
	}
	if _, lerr := os.Lstat(filepath.Join(c.dir, sib)); !errors.Is(lerr, fs.ErrNotExist) {
		t.Errorf("the sibling %q exists: %v", sib, lerr)
	}
}

// TestCommitMoveOverAnEarlierArchiveIsNotConfirmed checks that a sibling
// an earlier move left with the same content does not count as proof of a
// later move whose rename failed and whose source vanished.
func TestCommitMoveOverAnEarlierArchiveIsNotConfirmed(t *testing.T) {
	d, dir, _ := testKeyDir(t)
	_, surprise := encodedRoot(t)
	commitOver := func() *RootRefusalError {
		t.Helper()
		p, _ := encodedRoot(t)
		replayRename(t, dir, surprise, syscall.EIO)
		rr, ok := errors.AsType[*RootRefusalError](d.commit(t.Context(), rootFileName, p, nil))
		if !ok {
			t.Fatal("commit did not refuse")
		}
		return rr
	}
	if rr := commitOver(); rr.Reason() != RootKeyFileMovedAside {
		t.Fatalf("first commit: %v, want the surprise moved aside", rr.Reason())
	}
	prev := renameAside
	t.Cleanup(func() { renameAside = prev })
	renameAside = func(_ *os.Root, name, _ string) error {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		return syscall.EIO
	}
	if rr := commitOver(); rr.Reason() != RootKeyFileNotMoved || rr.Sibling() != "" {
		t.Errorf("second commit: %v with Sibling %q, want RootKeyFileNotMoved and none", rr.Reason(), rr.Sibling())
	}
}

// TestCommitMoveOntoAHardLinkIsNotMoved checks that a rename that returns nil
// but leaves the name in place, as rename(2) does for two links to one file,
// is not reported as a move.
func TestCommitMoveOntoAHardLinkIsNotMoved(t *testing.T) {
	c := moveAsideWith(t, func(root *os.Root, dir, name, sibling string) error {
		if err := os.Link(filepath.Join(dir, name), filepath.Join(dir, sibling)); err != nil {
			t.Fatal(err)
		}
		return root.Rename(name, sibling)
	})
	if c.rr.Reason() != RootKeyFileNotMoved || c.rr.Sibling() != "" {
		t.Errorf("refusal %v with Sibling %q, want RootKeyFileNotMoved and none", c.rr.Reason(), c.rr.Sibling())
	}
	if got, _ := os.ReadFile(filepath.Join(c.dir, rootFileName)); !bytes.Equal(got, c.surprise) {
		t.Error("the surprise is no longer at its name")
	}
}

// TestCommitMoveLookupErrorIsKept checks that a lookup of the name after a
// failed rename, failing for another reason than absence, reaches the
// refusal beside the write's and the rename's errors.
func TestCommitMoveLookupErrorIsKept(t *testing.T) {
	c := moveAsideWith(t, func(root *os.Root, _, _, _ string) error {
		if err := root.Close(); err != nil {
			t.Fatal(err)
		}
		return syscall.EXDEV
	})
	if c.rr.Reason() != RootKeyFileNotMoved {
		t.Errorf("refusal %v, want RootKeyFileNotMoved", c.rr.Reason())
	}
	for _, want := range []error{syscall.EIO, syscall.EXDEV, os.ErrClosed} {
		if !errors.Is(c.err, want) {
			t.Errorf("refusal %v does not carry %v", c.err, want)
		}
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
