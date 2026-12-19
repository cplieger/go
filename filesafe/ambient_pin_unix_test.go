//go:build !windows

package filesafe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
		ctx := &redirectCtx{Context: t.Context(), act: redirectOnce(t, swept, "other")}

		res, err := CleanupStaleTemps(ctx, swept, time.Hour, WithRecursive(recursive))
		if err != nil || res.Removed != 1 {
			t.Fatalf("recursive %t: CleanupStaleTemps() = (%+v, %v), want one removal", recursive, res, err)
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

// A writer of an ancestor that redirects the parent right after EnsureDataDir
// made the directory moves no step: the made directory is judged in the
// parent the create used, and the same-named directory the redirect leads to
// keeps its mode. Serial: privateDirCreatedHook is package state.
func TestEnsureDataDir_AParentRedirectedAfterTheMkdirMovesNoStep(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "p")
	mkdirStat(t, parent)
	mkdirStat(t, filepath.Join(dir, "other"))
	theirs := filepath.Join(dir, "other", "data")
	mkdirExact(t, theirs, 0o755)
	redirect := redirectOnce(t, parent, "other")
	orig := privateDirCreatedHook
	t.Cleanup(func() { privateDirCreatedHook = orig })
	privateDirCreatedHook = func(string) { redirect() }

	if _, err := EnsureDataDir(filepath.Join(parent, "data")); err != nil {
		t.Fatalf("EnsureDataDir() = %v, want nil", err)
	}
	if got := permOf(t, theirs); got != 0o755 {
		t.Errorf("the directory the redirect leads to: mode %#o, want 0755 unchanged", got)
	}
	if got := permOf(t, filepath.Join(parent+".moved", "data")); got != 0o700 {
		t.Errorf("the made directory: mode %#o, want 0700", got)
	}
}
