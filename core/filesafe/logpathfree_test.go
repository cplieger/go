package filesafe

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe/internal/osreason"
)

// canaryDir creates a directory whose own path holds a credential-shaped
// element of secretPath, so a log line rendering it fails assertLogLine.
func canaryDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// canaryRoot opens a root at a fresh canaryDir, so a log line rendering
// root.Name() fails assertLogLine.
func canaryRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := canaryDir(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

// renderRecord renders r the way a text handler writes it to an operator's
// log, every attribute value through its own formatting.
func renderRecord(t *testing.T, r slog.Record) string {
	t.Helper()
	var buf bytes.Buffer
	th := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	if err := th.Handle(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// assertLogLine fails unless h captured a record at level with message msg
// whose rendering holds every want, and fails when any captured record
// renders part of secretPath or carries an error value, whose text can name
// a path.
func assertLogLine(t *testing.T, h *captureHandler, level slog.Level, msg string, want ...string) {
	t.Helper()
	found := false
	for _, r := range h.Records() {
		line := renderRecord(t, r)
		assertPathFree(t, "log record", line)
		r.Attrs(func(a slog.Attr) bool {
			if _, isErr := a.Value.Any().(error); isErr || a.Key == "error" || a.Key == "err" {
				t.Errorf("log record = %q, want no error value (attribute %q)", line, a.Key)
			}
			return true
		})
		if r.Level != level || r.Message != msg {
			continue
		}
		found = true
		for _, w := range want {
			if !strings.Contains(line, w) {
				t.Errorf("log record = %q, want it to hold %q", line, w)
			}
		}
	}
	if !found {
		t.Errorf("no %v record %q captured", level, msg)
	}
}

// secretShapedPath returns a path under a fresh temp directory whose levels
// below it end in secretPath's, none of them created yet.
func secretShapedPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "run", "secrets", "tok3n-abc123", "state.json")
}

// refuteNameAttr fails when any record h captured carries one of keys, the
// attributes that would name an absolute-path call's own argument.
func refuteNameAttr(t *testing.T, h *captureHandler, keys ...string) {
	t.Helper()
	for _, r := range h.Records() {
		r.Attrs(func(a slog.Attr) bool {
			if slices.Contains(keys, a.Key) {
				t.Errorf("log record %q carries %s=%v, want no name from the caller's path", r.Message, a.Key, a.Value)
			}
			return true
		})
	}
}

// A Cleanup whose temp close fails logs the temp's root-relative name, never
// the descriptor's absolute path the close error carries.
func TestLogPathFree_PendingCleanupCloseDebug(t *testing.T) {
	h := &captureHandler{}
	p, err := NewPendingFile(t.Context(), filepath.Join(canaryDir(t), "f"), WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("NewPendingFile = %v, want nil", err)
	}
	if err := p.File.Close(); err != nil {
		t.Fatalf("close the staged descriptor: %v", err)
	}
	if err := p.Cleanup(); err != nil {
		t.Fatalf("Cleanup = %v, want nil", err)
	}
	assertLogLine(t, h, slog.LevelDebug, "filesafe: pending file close during cleanup failed", "path=.atomicfile-")
}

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
