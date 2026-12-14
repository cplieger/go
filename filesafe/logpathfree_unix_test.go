//go:build !windows

package filesafe

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// canaryErr is the path-bearing shape an operating-system failure inside a
// root takes, naming secretPath.
var canaryErr = &fs.PathError{Op: "sync", Path: secretPath, Err: syscall.EIO}

// A parent-directory fsync failing after the rename logs the root-relative
// name and the operating system's reason, never the root's path or the
// error's. Serial: the fsyncRootDir seam is package state.
func TestLogPathFree_CommitDirSyncWarn(t *testing.T) {
	stubFsyncRootDir(t, canaryErr)
	const msg = "filesafe: parent-directory fsync failed; write is not durable"
	t.Run("WriteFileInRoot", func(t *testing.T) {
		root, _ := canaryRoot(t)
		h := &captureHandler{}
		if _, err := WriteFileInRoot(t.Context(), root, "f", []byte("x"), WithLogger(slog.New(h))); err != nil {
			t.Fatalf("WriteFileInRoot = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelWarn, msg, "path=f", `reason="input/output error"`)
	})
	t.Run("WriteFile", func(t *testing.T) {
		h := &captureHandler{}
		path := filepath.Join(canaryDir(t), "f")
		if _, err := WriteFile(t.Context(), path, []byte("x"), WithLogger(slog.New(h))); err != nil {
			t.Fatalf("WriteFile = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelWarn, msg, "path=f", `reason="input/output error"`)
	})
}

// A created directory's parent failing its fsync logs the directory's
// root-relative name and the reason. Serial: the fsyncRootDir seam is package
// state.
func TestLogPathFree_CreatedDirParentSyncWarn(t *testing.T) {
	stubFsyncRootDir(t, canaryErr)
	const msg = "filesafe: fsync of a created directory's parent failed; write is not durable"
	t.Run("WriteFileInRoot", func(t *testing.T) {
		root, _ := canaryRoot(t)
		h := &captureHandler{}
		name := filepath.Join("sub", "f")
		if _, err := WriteFileInRoot(t.Context(), root, name, []byte("x"), WithMkdirAll(true), WithLogger(slog.New(h))); err != nil {
			t.Fatalf("WriteFileInRoot = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelWarn, msg, "dir=sub", `reason="input/output error"`)
	})
	t.Run("WriteFile", func(t *testing.T) {
		h := &captureHandler{}
		path := filepath.Join(canaryDir(t), "sub", "f")
		if _, err := WriteFile(t.Context(), path, []byte("x"), WithMkdirAll(true), WithLogger(slog.New(h))); err != nil {
			t.Fatalf("WriteFile = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelWarn, msg, "dir=sub", `reason="input/output error"`)
	})
}

// EnsurePrivateDir takes only an absolute path, so its repair Warns carry no
// path at all. Serial: privateDirCreatedHook is package state.
func TestLogPathFree_PrivateDirRepairWarns(t *testing.T) {
	t.Run("created", func(t *testing.T) {
		privateDirCreatedHook = func(dir string) {
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Errorf("widen %s: %v", dir, err)
			}
		}
		t.Cleanup(func() { privateDirCreatedHook = nil })
		h := &captureHandler{}
		dir := filepath.Join(canaryDir(t), "priv")
		if _, err := EnsurePrivateDir(dir, WithLogger(slog.New(h))); err != nil {
			t.Fatalf("EnsurePrivateDir = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelWarn, msgPrivateDirRepaired, "stored=-rwxrwx---")
	})
	t.Run("pre_existing", func(t *testing.T) {
		h := &captureHandler{}
		dir := filepath.Join(canaryDir(t), "priv")
		mkdirExact(t, dir, 0o750)
		if _, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true), WithLogger(slog.New(h))); err != nil {
			t.Fatalf("EnsurePrivateDir = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelWarn, "filesafe: pre-existing directory was not private; repaired",
			"found=-rwxr-x---")
	})
}

// sealDir sets dir's mode for the test and restores 0700 at cleanup, so
// t.TempDir can remove what it holds.
func sealDir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// Every per-entry Debug line of both sweeps logs a name relative to the
// swept directory and the operating system's reason, never the directory's
// path or the error carrying it. Unprivileged: root bypasses the modes.
func TestLogPathFree_SweepDebugLines(t *testing.T) {
	skipIfRoot(t)
	const temp = ".atomicfile-1234512345.tmp"
	sweep := func(t *testing.T, inRoot bool, dir string, opts ...SweepOption) *captureHandler {
		t.Helper()
		h := &captureHandler{}
		opts = append(opts, WithLogger(slog.New(h)))
		var err error
		if inRoot {
			root, openErr := os.OpenRoot(dir)
			if openErr != nil {
				t.Fatal(openErr)
			}
			defer root.Close()
			_, err = CleanupStaleTempsInRoot(t.Context(), root, time.Hour, opts...)
		} else {
			_, err = CleanupStaleTemps(t.Context(), dir, time.Hour, opts...)
		}
		if err != nil {
			t.Fatalf("sweep = %v, want nil", err)
		}
		return h
	}
	t.Run("CleanupStaleTemps_stat_failed", func(t *testing.T) {
		dir := canaryDir(t)
		writeAgedTemp(t, dir, temp)
		sealDir(t, dir, 0o400)
		h := sweep(t, false, dir)
		assertLogLine(t, h, slog.LevelDebug, "filesafe.CleanupStaleTemps: stat failed", temp, `reason="permission denied"`)
	})
	for _, form := range []struct {
		name   string
		prefix string
		inRoot bool
	}{
		{name: "CleanupStaleTemps", prefix: "filesafe.CleanupStaleTemps: "},
		{name: "CleanupStaleTempsInRoot", prefix: "filesafe.CleanupStaleTempsInRoot: ", inRoot: true},
	} {
		t.Run(form.name+"_remove_failed", func(t *testing.T) {
			dir := canaryDir(t)
			writeAgedTemp(t, dir, temp)
			sealDir(t, dir, 0o500)
			h := sweep(t, form.inRoot, dir)
			assertLogLine(t, h, slog.LevelDebug, form.prefix+"remove failed", temp, `reason="permission denied"`)
		})
		t.Run(form.name+"_unreadable", func(t *testing.T) {
			dir := canaryDir(t)
			sub := filepath.Join(dir, "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			sealDir(t, sub, 0)
			h := sweep(t, form.inRoot, dir, WithRecursive(true))
			assertLogLine(t, h, slog.LevelDebug, form.prefix+"skipping unreadable path", "path=sub", `reason="permission denied"`)
		})
	}
}

// A reap whose parent pin is refused logs the root-relative name and no
// error value.
func TestLogPathFree_SweepPinFailedDebug(t *testing.T) {
	root, dir := canaryRoot(t)
	const temp = ".atomicfile-1234512345.tmp"
	if err := os.Mkdir(filepath.Join(dir, "live"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("live", filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	h := &captureHandler{}
	reapStaleTempInRoot(root, filepath.Join("old", temp), temp, time.Now(), slog.New(h))
	assertLogLine(t, h, slog.LevelDebug, "filesafe.CleanupStaleTempsInRoot: could not pin the parent directory",
		"path=old/"+temp)
}

// A probe teardown failure behind an earlier one logs the probe file's name
// and the reason, never the probed directory.
func TestLogPathFree_ProbeTeardownDebug(t *testing.T) {
	h := &captureHandler{}
	r := &ProbeResult{Dir: secretPath, Name: ".atomicfile-1.tmp", Phase: ProbePhaseWrite, Err: canaryErr}
	r.recordTeardown(ProbePhaseRemove, canaryErr, buildWriteCfg([]WriteOption{WithLogger(slog.New(h))}))
	assertLogLine(t, h, slog.LevelDebug, "filesafe: writability probe teardown failed",
		"name=.atomicfile-1.tmp", `phase="remove probe file"`, `reason="input/output error"`)
}

// A failed temp removal logs the root-relative name and the reason, not the
// error value.
func TestLogPathFree_TempCleanupDebug(t *testing.T) {
	root, dir := canaryRoot(t)
	if err := os.MkdirAll(filepath.Join(dir, "busy", "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := &captureHandler{}
	removeTempInRoot(root, "busy", slog.New(h))
	assertLogLine(t, h, slog.LevelDebug, msgRemoveTempFailed, "path=busy", `reason="directory not empty"`)
}
