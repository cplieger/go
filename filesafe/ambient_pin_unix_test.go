//go:build !windows

package filesafe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// redirectCtx is a context whose second Err call, the first a sweep makes
// after it opened its directory, runs act; the first is the sweep's own
// check before it opens anything.
type redirectCtx struct {
	context.Context
	act   func()
	calls int
}

func (c *redirectCtx) Err() error {
	c.calls++
	if c.calls == 2 {
		c.act()
	}
	return c.Context.Err()
}

// A writer of an ancestor that redirects the swept directory after the sweep
// opened it moves no removal: the aged temp in the directory the sweep opened
// is removed, and the same-named one in the directory the redirect leads to
// stays, flat and recursive alike.
func TestCleanupStaleTemps_AnAncestorRedirectedAfterTheOpenMovesNoRemoval(t *testing.T) {
	const temp = ".atomicfile-1234512345.tmp"
	for _, recursive := range []bool{false, true} {
		dir := t.TempDir()
		swept, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
		mine, theirs := swept, other
		if recursive {
			mine, theirs = filepath.Join(swept, "s"), filepath.Join(other, "s")
		}
		for _, d := range []string{swept, other, mine, theirs} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		writeAgedTemp(t, mine, temp)
		writeAgedTemp(t, theirs, temp)
		before := lstatT(t, swept)
		ctx := &redirectCtx{Context: t.Context(), act: redirectOnce(t, swept, "other")}

		res, err := CleanupStaleTemps(ctx, swept, time.Hour, WithRecursive(recursive))
		if err != nil || res.Removed != 1 {
			t.Fatalf("recursive %t: CleanupStaleTemps() = (%+v, %v), want one removal", recursive, res, err)
		}
		if moved := lstatT(t, swept+".moved"); !os.SameFile(before, moved) {
			t.Fatalf("recursive %t: the redirect did not run: %s is not the swept directory", recursive, swept+".moved")
		}
		if _, err := os.Lstat(filepath.Join(theirs, temp)); err != nil {
			t.Errorf("recursive %t: the temp in the redirect target: lstat = %v, want it kept", recursive, err)
		}
		moved := filepath.Join(swept+".moved", filepath.Base(mine))
		if !recursive {
			moved = swept + ".moved"
		}
		if _, err := os.Lstat(filepath.Join(moved, temp)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("recursive %t: the temp in the swept directory: lstat = %v, want it removed", recursive, err)
		}
	}
}

// A writer of an ancestor that redirects the parent while EnsureDataDir runs
// moves no step: the directory is made or found, judged and synced in the
// parent the call opened, and the same-named directory the redirect leads to
// keeps its mode. Serial: privateDirCreatedHook, pinOpenHook and syncDirFile
// are package state.
func TestEnsureDataDir_AParentRedirectedDuringTheCallMovesNoStep(t *testing.T) {
	for _, found := range []bool{false, true} {
		dir := t.TempDir()
		parent := filepath.Join(dir, "p")
		mkdirStat(t, parent)
		mkdirStat(t, filepath.Join(dir, "other"))
		theirs := filepath.Join(dir, "other", "data")
		mkdirExact(t, theirs, 0o755)
		if found {
			mkdirExact(t, filepath.Join(parent, "data"), 0o700)
		}
		redirect := redirectOnce(t, parent, "other")
		origMade, origOpen := privateDirCreatedHook, pinOpenHook
		t.Cleanup(func() { privateDirCreatedHook, pinOpenHook = origMade, origOpen })
		privateDirCreatedHook = func(string) { redirect() }
		pinOpenHook = func(string) { redirect() }
		synced := stubSyncDirFile(t, nil)

		reach, err := EnsureDataDir(filepath.Join(parent, "data"))
		// An owner-only directory: no reach, or unproven with no mode class
		// where the platform reads no access-control list.
		ownerOnly := reach == nil || reach.Kind == ReachUnproven && reach.Principals&(PrincipalGroupBits|PrincipalOtherBits) == 0
		if err != nil || !ownerOnly {
			t.Fatalf("found %t: EnsureDataDir() = (%v, %v), want the owner-only directory the call opened", found, reach, err)
		}
		if got := permOf(t, theirs); got != 0o755 {
			t.Errorf("found %t: the directory the redirect leads to: mode %#o, want 0755 unchanged", found, got)
		}
		if got := permOf(t, filepath.Join(parent+".moved", "data")); got != 0o700 {
			t.Errorf("found %t: the directory the call made or found: mode %#o, want 0700", found, got)
		}
		if !sameDirs(t, synced(), parent+".moved") {
			t.Errorf("found %t: synced %d directories, want only the parent the call opened", found, len(synced()))
		}
	}
}

// EnsureDataDir's final look reads the leaf again in the parent it opened: a
// leaf replaced there just before that look is ErrRaced, for a directory the
// call found and one it created. Serial: confirmPinHook is package state.
func TestEnsureDataDir_ALeafReplacedBeforeTheFinalLookIsRaced(t *testing.T) {
	for _, found := range []bool{false, true} {
		data := filepath.Join(t.TempDir(), "data")
		if found {
			mkdirExact(t, data, 0o700)
		}
		confirmPinHook = func(string) {
			mustRename(t, data, data+".old")
			mkdirExact(t, data, 0o700)
		}
		t.Cleanup(func() { confirmPinHook = nil })
		if _, err := EnsureDataDir(data); !errors.Is(err, ErrRaced) {
			t.Errorf("found %t: EnsureDataDir() = %v, want ErrRaced", found, err)
		}
		confirmPinHook = nil
	}
}

// A missing parent is fs.ErrNotExist named by the path the caller gave, with
// no *fs.PathError: the parent is a name this package derived.
func TestEnsureDataDir_AMissingParentIsNamedByThePathWithNoPathCause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tok3n-abc123", "state.json")
	_, err := EnsureDataDir(path)
	assertNamedCause(t, "EnsureDataDir(a missing parent)", err, path, fs.ErrNotExist)
	assertNoPathCause(t, "EnsureDataDir(a missing parent)", err)
}

// "/" is judged as its own directory, with no parent to create in or to
// flush: its owner decides the verdict, and no directory is synced. Serial:
// syncDirFile is package state.
func TestEnsureDataDir_TheRootDirectoryIsItsOwnLeafAndSyncsNothing(t *testing.T) {
	synced := stubSyncDirFile(t, nil)
	_, err := EnsureDataDir("/")
	st, ok := lstatT(t, "/").Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no Stat_t for /")
	}
	if int64(st.Uid) == int64(os.Geteuid()) {
		if err != nil {
			t.Errorf("EnsureDataDir(/) = %v, want nil: / is this user's", err)
		}
	} else if !errors.Is(err, ErrNotOwned) {
		t.Errorf("EnsureDataDir(/) = %v, want ErrNotOwned: / is another user's", err)
	}
	if n := len(synced()); n != 0 {
		t.Errorf("EnsureDataDir(/) synced %d directories, want none", n)
	}
}

// lstatT is os.Lstat that fails t.
func lstatT(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}
