package filesafe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Log messages asserted by the best-effort logging tests; sharing the
// literals keeps the tests in lockstep with the production strings they pin.
// msgStaleRemoved and msgStaleRemoveFail pin the ABSENCE of two lines
// CleanupStaleTemps must not emit (SweepResult carries the counts).
const (
	msgRemoveTempFailed = "filesafe: temp file cleanup failed"
	msgStaleRemoved     = "filesafe.CleanupStaleTemps: removed stale temps"
	msgStaleRemoveFail  = "filesafe.CleanupStaleTemps: some stale temps could not be removed"
)

// assertOnlyPath fails t unless every *fs.PathError and *os.LinkError in
// err's whole unwrap tree names name: the first one errors.As finds can carry
// the caller's name while a later one keeps another spelling. An
// *os.LinkError names two paths and no call takes both from the caller, so
// any one fails. It is the oracle of security.md's rule: only a cause naming
// the path the caller passed, cleaned, may stay whole.
func assertOnlyPath(t *testing.T, call string, err error, name string) {
	t.Helper()
	var walk func(error)
	walk = func(e error) {
		switch v := e.(type) {
		case *fs.PathError:
			if v == nil {
				return
			}
			if v.Path != name {
				t.Errorf("%s = %v: a *fs.PathError in its tree names %q, want %q", call, err, v.Path, name)
			}
		case *os.LinkError:
			if v == nil {
				return
			}
			t.Errorf("%s = %v: an *os.LinkError in its tree names %q and %q", call, err, v.Old, v.New)
		}
		// A node's own As can hand errors.As a path error no Unwrap reaches.
		if as, ok := e.(interface{ As(any) bool }); ok {
			if pe := new(*fs.PathError); as.As(pe) && *pe != nil && (*pe).Path != name {
				t.Errorf("%s = %v: a node's As answers a *fs.PathError naming %q, want %q", call, err, (*pe).Path, name)
			}
			if le := new(*os.LinkError); as.As(le) && *le != nil {
				t.Errorf("%s = %v: a node's As answers an *os.LinkError naming %q and %q", call, err, (*le).Old, (*le).New)
			}
		}
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			for _, c := range u.Unwrap() {
				walk(c)
			}
		case interface{ Unwrap() error }:
			if c := u.Unwrap(); c != nil {
				walk(c)
			}
		}
	}
	walk(err)
}

// assertNoPathCause fails t when err's tree holds any *fs.PathError or
// *os.LinkError: every path it could name is one this package derived.
func assertNoPathCause(t *testing.T, call string, err error) {
	t.Helper()
	assertOnlyPath(t, call, err, "\x00no path")
}

// replaceWithNonEmptyDir deletes the file at path and puts a non-empty
// directory in its place, forcing a later removal to fail with ENOTEMPTY
// (which root does not bypass) without any permission tricks.
func replaceWithNonEmptyDir(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove temp %q = %v, want nil", path, err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("mkdir %q = %v, want nil", path, err)
	}
	child := filepath.Join(path, "child")
	if err := os.WriteFile(child, []byte("x"), 0o644); err != nil {
		t.Fatalf("write child %q = %v, want nil", child, err)
	}
}

// assertNoTempLeak fails t if dir contains any filesafe temp artifacts.
func assertNoTempLeak(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") || strings.Contains(e.Name(), "atomicfile") {
			t.Errorf("temp file leaked: %s", e.Name())
		}
	}
}

// assertContent fails t unless path exists and holds exactly want.
func assertContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v; the rename should have completed", path, err)
	}
	if string(got) != want {
		t.Errorf("file content = %q, want %q", got, want)
	}
}

// openTestRoot makes a temp dir, opens it as an *os.Root, and registers the
// root's close. It returns the root and its directory path.
func openTestRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot(%q) = %v", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

// mustOpenRoot opens dir as a root closed at the test's end.
func mustOpenRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot(%s): %v", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// plainReader wraps an io.Reader so the wrapper does NOT satisfy io.WriterTo,
// forcing WriteReader down the readerCtx (io.Copy) path.
type plainReader struct {
	r io.Reader
}

func (p plainReader) Read(b []byte) (int, error) { return p.r.Read(b) }

// errReader is an io.Reader that returns err after producing n bytes.
type errReader struct {
	err error
	n   int
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, r.err
	}
	if len(p) > r.n {
		p = p[:r.n]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.n -= len(p)
	return len(p), nil
}

// errWriterTo is an io.WriterTo that writes a partial chunk then fails, used to
// exercise the WriteReader io.WriterTo error path.
type errWriterTo struct {
	err error
}

func (e *errWriterTo) Read([]byte) (int, error) { return 0, e.err }

func (e *errWriterTo) WriteTo(w io.Writer) (int64, error) {
	n, _ := w.Write([]byte("partial"))
	return int64(n), e.err
}

// seqCancelCtx reports nil for the first cancelAt-1 calls to Err, then
// context.Canceled thereafter (1-indexed), driving cancellation to a specific
// ctx.Err() checkpoint inside finalizeTempFile's mid-barrier guards.
type seqCancelCtx struct {
	context.Context
	mu       sync.Mutex
	calls    int
	cancelAt int
}

func (c *seqCancelCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.calls >= c.cancelAt {
		return context.Canceled
	}
	return nil
}

// captureHandler is a slog.Handler that records every emitted record, letting
// the best-effort logging tests assert which Debug/Info/Warn lines fired.
// WithAttrs/WithGroup return the receiver unchanged (filesafe never uses
// either), and records are cloned verbatim with no LogValuer resolution —
// re-check this helper if production logging ever adopts them.
type captureHandler struct {
	records []slog.Record
	mu      sync.Mutex
}

func (*captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *captureHandler) WithGroup(string) slog.Handler { return h }

// Records returns a locked snapshot copy of the captured records, in order.
func (h *captureHandler) Records() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.records)
}

// CountLevelExact returns how many captured records match both level and
// message exactly. Exact match, not substring: a substring match would
// false-pass a must-emit assertion against a superstring message.
func (h *captureHandler) CountLevelExact(level slog.Level, message string) int {
	n := 0
	for _, r := range h.Records() {
		if r.Level == level && r.Message == message {
			n++
		}
	}
	return n
}

// CountLevel returns how many captured records were emitted at level,
// regardless of message — for an assertion about a level's PRESENCE or
// ABSENCE as a whole, where naming a message would let a reworded line slip through.
func (h *captureHandler) CountLevel(level slog.Level) int {
	n := 0
	for _, r := range h.Records() {
		if r.Level == level {
			n++
		}
	}
	return n
}

// captureWarn returns a logger that records Warn and above into a buffer,
// plus a function reporting what has been logged. An explicit logger passed
// through WithLogger, not a slog.Default() swap, so it needs no
// serialization of its own.
func captureWarn() (logger *slog.Logger, logged func() string) {
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})
	return slog.New(h), buf.String
}

// occupyOnRead runs occupy once, on the first Read, before delegating, to
// land a filesystem change in the window between the pre-write target guard
// and the rename so the PhaseRename arm stays reachable deterministically.
// Deliberately does NOT implement io.WriterTo, keeping the copy per-Read.
type occupyOnRead struct {
	r      io.Reader
	occupy func()
	done   bool
}

func (o *occupyOnRead) Read(p []byte) (int, error) {
	if !o.done {
		o.done = true
		o.occupy()
	}
	return o.r.Read(p)
}

// assertTooLarge requires err to be a *FileTooLargeError reporting size over
// limit.
func assertTooLarge(t *testing.T, err error, size, limit int64) {
	t.Helper()
	if !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("err = %v, want it to match ErrFileTooLarge", err)
	}
	tl, ok := errors.AsType[*FileTooLargeError](err)
	if !ok {
		t.Fatalf("err = %v, want a *FileTooLargeError", err)
	}
	if tl.Size != size || tl.Limit != limit {
		t.Errorf("FileTooLargeError = {Size: %d, Limit: %d}, want {Size: %d, Limit: %d}", tl.Size, tl.Limit, size, limit)
	}
}

// writeForm is one atomic-write entry point, writing data to name inside dir;
// root is dir opened as an *os.Root.
type writeForm struct {
	write func(ctx context.Context, root *os.Root, dir, name string, data []byte, opts ...WriteOption) (Result, error)
	name  string
}

// writeForms returns the six atomic-write entry points.
func writeForms() []writeForm {
	return []writeForm{
		{name: "WriteFile", write: func(ctx context.Context, _ *os.Root, dir, name string, data []byte, opts ...WriteOption) (Result, error) {
			return WriteFile(ctx, filepath.Join(dir, name), data, opts...)
		}},
		{name: "WriteReader", write: func(ctx context.Context, _ *os.Root, dir, name string, data []byte, opts ...WriteOption) (Result, error) {
			return WriteReader(ctx, filepath.Join(dir, name), bytes.NewReader(data), opts...)
		}},
		{name: "PendingFile", write: func(ctx context.Context, _ *os.Root, dir, name string, data []byte, opts ...WriteOption) (Result, error) {
			pf, err := NewPendingFile(ctx, filepath.Join(dir, name), opts...)
			if err != nil {
				return Result{}, err
			}
			return writeAndCommit(ctx, pf, data)
		}},
		{name: "WriteFileInRoot", write: func(ctx context.Context, root *os.Root, _, name string, data []byte, opts ...WriteOption) (Result, error) {
			return WriteFileInRoot(ctx, root, name, data, opts...)
		}},
		{name: "WriteReaderInRoot", write: func(ctx context.Context, root *os.Root, _, name string, data []byte, opts ...WriteOption) (Result, error) {
			return WriteReaderInRoot(ctx, root, name, bytes.NewReader(data), opts...)
		}},
		{name: "PendingFileInRoot", write: func(ctx context.Context, root *os.Root, _, name string, data []byte, opts ...WriteOption) (Result, error) {
			pf, err := NewPendingFileInRoot(ctx, root, name, opts...)
			if err != nil {
				return Result{}, err
			}
			return writeAndCommit(ctx, pf, data)
		}},
	}
}

// writeAndCommit writes data to pf and commits it, cleaning up on a failed write.
func writeAndCommit(ctx context.Context, pf *PendingFile, data []byte) (Result, error) {
	if _, err := pf.Write(data); err != nil {
		_ = pf.Cleanup()
		return Result{}, err
	}
	return pf.Commit(ctx)
}

// captureDefault swaps slog.Default for a capturing logger until the test
// ends. A test calling it must not be parallel: slog.Default is process
// state.
func captureDefault(t *testing.T) *captureHandler {
	t.Helper()
	h := &captureHandler{}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(old) })
	return h
}

// warnPrivateFile is the warning of a WithMode write or probe.
const warnPrivateFile = "filesafe: private file is not shown owner-only"

// assertOnlyReachWarn is assertWarnedReach for a call whose reach warning is
// its only warning.
func assertOnlyReachWarn(t *testing.T, h *captureHandler, msg string, want *Reach) {
	t.Helper()
	assertWarnedReach(t, h, msg, want)
	n := 0
	if want != nil {
		n = 1
	}
	if got := h.CountLevel(slog.LevelWarn); got != n {
		t.Errorf("%d warnings, want %d: the reach warning is the call's only one", got, n)
	}
}

// assertWarnedReach requires h to hold exactly one Warn of message msg whose
// only attribute is reach, rendering want, or none when want is nil.
func assertWarnedReach(t *testing.T, h *captureHandler, msg string, want *Reach) {
	t.Helper()
	var got []slog.Record
	for _, r := range h.Records() {
		if r.Level == slog.LevelWarn && r.Message == msg {
			got = append(got, r)
		}
	}
	if want == nil {
		if len(got) != 0 {
			t.Errorf("%d warnings %q, want none", len(got), msg)
		}
		return
	}
	if len(got) != 1 {
		t.Fatalf("%d warnings %q, want one", len(got), msg)
	}
	var attrs []string
	got[0].Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a.Key+"="+a.Value.String())
		return true
	})
	if w := "reach=" + want.String(); len(attrs) != 1 || attrs[0] != w {
		t.Errorf("warning attributes = %q, want [%q]", attrs, w)
	}
}

// judged closes the root an open form handed back, for a test of what the call
// did to the directory and said of it.
func judged(held *os.Root, reach *Reach, err error) (*Reach, error) {
	if held != nil {
		_ = held.Close()
	}
	return reach, err
}

// errOf is the error of a call that also answers a reach.
func errOf(_ *Reach, err error) error { return err }

// openFileAt creates a file, opens it read-only and then sets mode exactly,
// so a mode without the owner's read bit still yields a descriptor when the
// test runs unprivileged.
func openFileAt(t *testing.T, mode os.FileMode) (*os.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return f, path
}

// strangerUID is another user's uid, never the effective uid of the run.
var strangerUID = func() uint32 {
	if os.Geteuid() == 4242 {
		return 4243
	}
	return 4242
}()

// stubFsyncRootDir replaces the package fsyncRootDir seam with one that
// returns err, restoring the original on test end. Every write entry point
// commits through this seam. Callers must not use t.Parallel: package state.
func stubFsyncRootDir(t *testing.T, err error) {
	t.Helper()
	orig := fsyncRootDir
	t.Cleanup(func() { fsyncRootDir = orig })
	fsyncRootDir = func(*os.Root, string) error { return err }
}

// recordFsyncRootDir replaces the package fsyncRootDir seam with one that
// records every directory it is asked to sync, as a path relative to base,
// and then runs the original, restoring it on test end. Returns a function
// reporting the recorded directories in call order. Callers must not use
// t.Parallel: package state.
func recordFsyncRootDir(t *testing.T, base string) func() []string {
	t.Helper()
	orig := fsyncRootDir
	t.Cleanup(func() { fsyncRootDir = orig })
	var mu sync.Mutex
	var seen []string
	fsyncRootDir = func(root *os.Root, dir string) error {
		rel, err := filepath.Rel(base, filepath.Join(root.Name(), dir))
		if err != nil {
			t.Errorf("fsync outside %s: %v", base, err)
		}
		mu.Lock()
		seen = append(seen, rel)
		mu.Unlock()
		return orig(root, dir)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// once wraps fn so it runs only the first time, so a hook that swaps a name
// does not keep swapping it on a retry.
func once(fn func()) func(string) {
	var o sync.Once
	return func(string) { o.Do(fn) }
}

// stubSyncDirFile replaces the syncDirFile seam with one that records the
// directory it is handed and then returns err, or runs the real sync when err
// is nil, restoring the original on test end. The returned function reports
// the recorded directories in call order. Callers must not use t.Parallel:
// package state.
func stubSyncDirFile(t *testing.T, err error) func() []os.FileInfo {
	t.Helper()
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	var mu sync.Mutex
	var seen []os.FileInfo
	syncDirFile = func(d *os.File) error {
		fi, statErr := d.Stat()
		if statErr != nil {
			return statErr
		}
		mu.Lock()
		seen = append(seen, fi)
		mu.Unlock()
		if err != nil {
			return err
		}
		return orig(d)
	}
	return func() []os.FileInfo {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// sameDirs reports whether got holds exactly the directories at paths, in
// order.
func sameDirs(t *testing.T, got []os.FileInfo, paths ...string) bool {
	t.Helper()
	if len(got) != len(paths) {
		return false
	}
	for i, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(fi, got[i]) {
			return false
		}
	}
	return true
}

// withUmask sets the process umask for the test's duration and restores it
// after. Process-global, so callers must not use t.Parallel. Needed because a
// mode passed to mkdir(2) is only a REQUEST that umask narrows, and a test
// run under the usual 022 can't tell an enforced mode from a requested one.
func withUmask(t *testing.T, mask int) {
	t.Helper()
	prev := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(prev) })
}

// assertDirMode fails t unless the directory at path stores exactly want in the
// bits chmod(2) can set.
func assertDirMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q) = %v", path, err)
	}
	if !fi.IsDir() {
		t.Fatalf("Stat(%q) is not a directory (mode %s)", path, fi.Mode())
	}
	if got := chmodBits(fi.Mode()); got != want {
		t.Errorf("mode of %q = %#o, want %#o", path, got, want)
	}
}

// occupants is the Lstat of each kind of entry a refused open can meet.
type occupants struct {
	regular, dir, symlink, socket os.FileInfo
}

// lstatOccupants creates a regular file, a directory, a symlink and a Unix
// socket in a short directory and returns each one's Lstat.
func lstatOccupants(t *testing.T) occupants {
	t.Helper()
	_, dir := shortTestRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("f", filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	listenUnixForTest(t, filepath.Join(dir, "s"))
	lstat := func(name string) os.FileInfo {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	return occupants{regular: lstat("f"), dir: lstat("d"), symlink: lstat("l"), socket: lstat("s")}
}

// found is a stat func that reports fi.
func found(fi os.FileInfo) func() (os.FileInfo, error) {
	return func() (os.FileInfo, error) { return fi, nil }
}

// noFollowErrno is the errno this kernel answers for a no-follow open of the
// symlink at path, so an assertion derives the value from the running system
// instead of naming one platform's choice (ELOOP on Linux, EMLINK on FreeBSD
// and DragonFly, EFTYPE on NetBSD).
func noFollowErrno(t *testing.T, path string) syscall.Errno {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		_ = f.Close()
		t.Fatalf("a no-follow open of %s succeeded, so the fixture is not a symlink", path)
	}
	errno, ok := errors.AsType[syscall.Errno](err)
	if !ok {
		t.Fatalf("a no-follow open of %s = %v, want a syscall.Errno", path, err)
	}
	return errno
}

// fixedFileInfo is an os.FileInfo this package did not read from the
// filesystem, for a check whose verdict must not depend on inode allocation.
// os.SameFile type-asserts the standard library's own implementation, so one
// of these never matches any real file.
type fixedFileInfo struct{ mode os.FileMode }

func (fixedFileInfo) Name() string           { return "fixed" }
func (fixedFileInfo) Size() int64            { return 0 }
func (f fixedFileInfo) Mode() os.FileMode    { return f.mode }
func (fixedFileInfo) ModTime() (t time.Time) { return t }
func (f fixedFileInfo) IsDir() bool          { return f.mode.IsDir() }
func (fixedFileInfo) Sys() any               { return nil }

var _ os.FileInfo = fixedFileInfo{}
