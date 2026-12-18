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
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// isWindows reports whether the test is running on Windows, where POSIX file
// mode bits are not meaningful.
func isWindows() bool { return runtime.GOOS == "windows" }

// skipModeOptions skips t on Windows, where WithMode and WithMkdirMode return
// ErrModeUnsupported before anything is created.
func skipModeOptions(t testing.TB) {
	t.Helper()
	if isWindows() {
		t.Skip("WithMode and WithMkdirMode return ErrModeUnsupported on Windows")
	}
}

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
			if v != nil && v.Path != name {
				t.Errorf("%s = %v: a *fs.PathError in its tree names %q, want %q", call, err, v.Path, name)
			}
		case *os.LinkError:
			if v != nil {
				t.Errorf("%s = %v: an *os.LinkError in its tree names %q and %q", call, err, v.Old, v.New)
			}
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
	if pe, ok := errors.AsType[*fs.PathError](err); ok && pe != nil && pe.Path != name {
		t.Errorf("%s = %v: errors.As reaches a *fs.PathError naming %q, want %q", call, err, pe.Path, name)
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok && le != nil {
		t.Errorf("%s = %v: errors.As reaches an *os.LinkError naming %q and %q", call, err, le.Old, le.New)
	}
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
// Deliberately local rather than a github.com/cplieger/go/slogx/capture
// dependency: filesafe is zero-dep, and this is ~40 lines. WithAttrs/
// WithGroup return the receiver unchanged (filesafe never uses either), and
// records are cloned verbatim with no LogValuer resolution — re-check this
// helper if production logging ever adopts them.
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

// Warning messages of the owner-only forms.
const (
	warnPrivateDir  = "filesafe: private directory is not shown owner-only"
	warnPrivateFile = "filesafe: private file is not shown owner-only"
)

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
