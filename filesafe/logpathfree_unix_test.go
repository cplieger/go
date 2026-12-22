//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// canaryErr is the path-bearing shape an operating-system failure inside a
// root takes, naming secretPath.
var canaryErr = &fs.PathError{Op: "sync", Path: secretPath, Err: syscall.EIO}

// removeReason is the reason a removal of path in a sealed directory fails
// with here: EACCES on most filesystems, EPERM on OpenZFS with an NFSv4 list.
func removeReason(t *testing.T, path string) string {
	t.Helper()
	err := os.Remove(path)
	if err == nil {
		t.Fatalf("Remove(%s) = nil, want the sealed directory to refuse it", path)
	}
	return osreason.Reason(err)
}

// commitPending commits p, failing t when it could not be created or
// committed.
func commitPending(t *testing.T, p *PendingFile, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("new PendingFile = %v, want nil", err)
	}
	if _, err := p.Commit(t.Context()); err != nil {
		t.Fatalf("Commit = %v, want nil", err)
	}
}

// logForm is one entry point a log-line test drives: the *InRoot forms log
// the caller's root-relative name, the absolute-path forms no name at all.
type logForm struct {
	name   string
	inRoot bool
	run    func(t *testing.T, opts ...WriteOption)
}

// assertNamedLine runs form and checks its msg record: the *InRoot forms must
// carry named, the absolute-path forms no attribute under key.
func assertNamedLine(t *testing.T, form logForm, level slog.Level, msg, key, named string, want ...string) {
	t.Helper()
	h := &captureHandler{}
	form.run(t, WithLogger(slog.New(h)))
	if form.inRoot {
		want = append(want, key+"="+named)
	} else {
		refuteNameAttr(t, h, key)
	}
	assertLogLine(t, h, level, msg, want...)
}

// A parent-directory fsync failing after the rename logs the root-relative
// name (none on the absolute-path forms) and the operating system's reason,
// never the root's path or the error's. Serial: the fsyncRootDir seam is
// package state.
func TestLogPathFree_CommitDirSyncWarn(t *testing.T) {
	stubFsyncRootDir(t, canaryErr)
	data := []byte("x")
	for _, form := range []logForm{
		{name: "WriteFileInRoot", inRoot: true, run: func(t *testing.T, opts ...WriteOption) {
			root, _ := canaryRoot(t)
			if _, err := WriteFileInRoot(t.Context(), root, "f", data, opts...); err != nil {
				t.Fatalf("WriteFileInRoot = %v, want nil", err)
			}
		}},
		{name: "NewPendingFileInRoot", inRoot: true, run: func(t *testing.T, opts ...WriteOption) {
			root, _ := canaryRoot(t)
			p, err := NewPendingFileInRoot(t.Context(), root, "f", opts...)
			commitPending(t, p, err)
		}},
		{name: "WriteFile", run: func(t *testing.T, opts ...WriteOption) {
			if _, err := WriteFile(t.Context(), filepath.Join(canaryDir(t), "state.json"), data, opts...); err != nil {
				t.Fatalf("WriteFile = %v, want nil", err)
			}
		}},
		{name: "NewPendingFile", run: func(t *testing.T, opts ...WriteOption) {
			p, err := NewPendingFile(t.Context(), filepath.Join(canaryDir(t), "state.json"), opts...)
			commitPending(t, p, err)
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			assertNamedLine(t, form, slog.LevelWarn, "filesafe: parent-directory fsync failed; write is not durable",
				"path", "f", `reason="input/output error"`)
		})
	}
}

// A created directory's parent failing its fsync logs the directory's
// root-relative name (none on the absolute-path forms, whose created levels
// are the caller's own path) and the reason. Serial: the fsyncRootDir seam is
// package state.
func TestLogPathFree_CreatedDirParentSyncWarn(t *testing.T) {
	stubFsyncRootDir(t, canaryErr)
	data := []byte("x")
	mkdir := WithMkdirAll(true)
	for _, form := range []logForm{
		{name: "WriteFileInRoot", inRoot: true, run: func(t *testing.T, opts ...WriteOption) {
			root, _ := canaryRoot(t)
			if _, err := WriteFileInRoot(t.Context(), root, filepath.Join("sub", "f"), data, append(opts, mkdir)...); err != nil {
				t.Fatalf("WriteFileInRoot = %v, want nil", err)
			}
		}},
		{name: "NewPendingFileInRoot", inRoot: true, run: func(t *testing.T, opts ...WriteOption) {
			root, _ := canaryRoot(t)
			p, err := NewPendingFileInRoot(t.Context(), root, filepath.Join("sub", "f"), append(opts, mkdir)...)
			commitPending(t, p, err)
		}},
		{name: "ProbeWritableInRoot", inRoot: true, run: func(t *testing.T, opts ...WriteOption) {
			root, _ := canaryRoot(t)
			if res, err := ProbeWritableInRoot(t.Context(), root, "sub", append(opts, mkdir)...); err != nil || !res.OK() {
				t.Fatalf("ProbeWritableInRoot = %+v, %v; want OK, nil", res, err)
			}
		}},
		{name: "WriteFile", run: func(t *testing.T, opts ...WriteOption) {
			if _, err := WriteFile(t.Context(), secretShapedPath(t), data, append(opts, mkdir)...); err != nil {
				t.Fatalf("WriteFile = %v, want nil", err)
			}
		}},
		{name: "NewPendingFile", run: func(t *testing.T, opts ...WriteOption) {
			p, err := NewPendingFile(t.Context(), secretShapedPath(t), append(opts, mkdir)...)
			commitPending(t, p, err)
		}},
		{name: "ProbeWritable", run: func(t *testing.T, opts ...WriteOption) {
			dir := filepath.Dir(secretShapedPath(t))
			if res, err := ProbeWritable(t.Context(), dir, append(opts, mkdir)...); err != nil || !res.OK() {
				t.Fatalf("ProbeWritable = %+v, %v; want OK, nil", res, err)
			}
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			assertNamedLine(t, form, slog.LevelWarn, "filesafe: fsync of a created directory's parent failed; write is not durable",
				"dir", "sub", `reason="input/output error"`)
		})
	}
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
	// CleanupStaleTemps runs CleanupStaleTempsInRoot on the directory it
	// opened, so both log that function's lines.
	for _, form := range []struct {
		name   string
		inRoot bool
	}{
		{name: "CleanupStaleTemps"},
		{name: "CleanupStaleTempsInRoot", inRoot: true},
	} {
		const prefix = "filesafe.CleanupStaleTempsInRoot: "
		t.Run(form.name+"_remove_failed", func(t *testing.T) {
			dir := canaryDir(t)
			writeAgedTemp(t, dir, temp)
			sealDir(t, dir, 0o500)
			h := sweep(t, form.inRoot, dir)
			assertLogLine(t, h, slog.LevelDebug, prefix+"remove failed", temp, `reason="`+removeReason(t, filepath.Join(dir, temp))+`"`)
		})
		t.Run(form.name+"_unreadable", func(t *testing.T) {
			dir := canaryDir(t)
			sub := filepath.Join(dir, "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			sealDir(t, sub, 0)
			h := sweep(t, form.inRoot, dir, WithRecursive(true))
			assertLogLine(t, h, slog.LevelDebug, prefix+"skipping unreadable path", "path=sub", `reason="permission denied"`)
		})
	}
}

// A directory the process can list but not search fails CleanupStaleTemps
// as it fails CleanupStaleTempsInRoot: the sweep's look at its own directory
// is refused, so the error names the directory passed and matches
// fs.ErrPermission, and nothing is counted. Unprivileged: root bypasses the
// modes.
func TestCleanupStaleTemps_AListOnlyDirectoryIsRefused(t *testing.T) {
	skipIfRoot(t)
	dir := canaryDir(t)
	writeAgedTemp(t, dir, ".atomicfile-1234512345.tmp")
	sealDir(t, dir, 0o400)
	res, err := CleanupStaleTemps(t.Context(), dir, time.Hour)
	if !errors.Is(err, fs.ErrPermission) || res != (SweepResult{}) {
		t.Fatalf("CleanupStaleTemps() = (%+v, %v), want fs.ErrPermission and no count", res, err)
	}
	if name, ok := FailedName(err); !ok || name != dir {
		t.Errorf("FailedName = (%q, %t), want (%q, true)", name, ok, dir)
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
