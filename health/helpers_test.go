package health

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// clock is a settable stand-in for now. Tests that use it swap a package
// global, so they never call t.Parallel.
type clock struct {
	t  time.Time
	mu sync.Mutex
}

var epoch = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func useClock(t *testing.T) *clock {
	t.Helper()
	c := &clock{t: epoch}
	prev := now
	now = c.now
	t.Cleanup(func() { now = prev })
	return c
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// jsonLog returns a logger writing JSON lines to the returned buffer.
func jsonLog() (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return slog.New(slog.NewJSONHandler(buf, nil)), buf
}

// records decodes every JSON line in buf.
func records(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(buf.String()) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

// withMsg returns the records in buf whose message is msg.
func withMsg(t *testing.T, buf *bytes.Buffer, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range records(t, buf) {
		if r["msg"] == msg {
			out = append(out, r)
		}
	}
	return out
}

var discard = slog.New(slog.DiscardHandler)

// captureLogs makes a text handler over a fresh buffer slog's default for the
// test's duration and returns the buffer. Callers must be serial (no
// t.Parallel): the default logger is a process global.
//
// slog.SetDefault also points the standard log package at the installed
// handler, and skips that redirect when the logger being installed carries
// slog's own default handler, so reinstalling the previous logger does not
// undo it: the writer and flags are restored explicitly, after slog.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
	return buf
}

// TestCaptureLogsRestoresLogGlobals pins the restore in captureLogs: without
// it, one test silences slog for the rest of the package, because slog's own
// default handler writes through log.Output.
func TestCaptureLogsRestoresLogGlobals(t *testing.T) {
	wantWriter, wantFlags := log.Writer(), log.Flags()

	t.Run("swap", func(t *testing.T) {
		captureLogs(t)
		if log.Writer() == wantWriter {
			t.Fatal("captureLogs did not redirect log.Writer(); the restore under test would guard nothing")
		}
	})

	if got := log.Writer(); got != wantWriter {
		t.Errorf("log.Writer() after captureLogs cleanup = %#v, want the original %#v", got, wantWriter)
	}
	if got := log.Flags(); got != wantFlags {
		t.Errorf("log.Flags() after captureLogs cleanup = %d, want %d", got, wantFlags)
	}
}

// blockMarker puts a non-empty directory at path, so creating the marker
// (EISDIR) and removing it (ENOTEMPTY) both fail, for any user, root
// included, on every platform. A file in place of the folder fails a remove
// only on Unix (ENOTDIR): Windows answers ERROR_PATH_NOT_FOUND, which Go reads
// as fs.ErrNotExist, an absent marker
// (https://github.com/golang/go/blob/master/src/syscall/syscall_windows.go, Errno.Is).
func blockMarker(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "occupant"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// unblockMarker undoes blockMarker.
func unblockMarker(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// openErr is the platform's own error opening path for writing; it fails the
// test unless that open fails for a reason other than absence.
func openErr(t *testing.T, path string) error {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err == nil {
		_ = f.Close()
	}
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fixture: open %s for writing = %v, want a failure that is not absence", path, err)
	}
	return err
}

// removeErr is the platform's own error removing path; it fails the test
// unless that remove fails for a reason other than absence.
func removeErr(t *testing.T, path string) error {
	t.Helper()
	err := os.Remove(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fixture: remove %s = %v, want a failure that is not absence", path, err)
	}
	return err
}

// exists reports whether something is at path, without following a symlink.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return err == nil
}

// probeCode is the exit code RunProbe would give path.
func probeCode(path string, opts ...ProbeOption) int {
	code, _ := probeCheck(path, opts...)
	return code
}

// childGORACE is the GORACE entry for a re-executed test binary: the inherited
// options plus atexit_sleep_ms=0, since a race-enabled binary otherwise sleeps
// 1 s before it exits (https://go.dev/doc/articles/race_detector#Options). It
// goes after os.Environ() in cmd.Env, because os/exec keeps a key's last value.
func childGORACE() string {
	return "GORACE=" + strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0")
}

// lstatErr is the platform's own error stating path without following a
// symlink; it fails the test unless that stat fails for a reason other than
// absence, because the fixture is then wrong.
func lstatErr(t *testing.T, path string) error {
	t.Helper()
	_, err := os.Lstat(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fixture: os.Lstat(%s) = %v, want a stat error that is not absence", path, err)
	}
	return err
}

// dirErr is the platform's own error for creating a file in the folder holding
// path, the operation probeHealthDir performs: Windows reports a missing folder
// as ERROR_PATH_NOT_FOUND there and as ERROR_FILE_NOT_FOUND when it is opened.
// It fails the test unless the create fails, because the fixture is then wrong.
func dirErr(t *testing.T, path string) error {
	t.Helper()
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".health-fixture-*")
	if err == nil {
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name) // #nosec G703 -- name generated by os.CreateTemp above
		t.Fatalf("fixture: create a file in %s = nil, want a failure", dir)
	}
	return err
}

// errnoText is the operating system's own text for err's errno, which is the
// one part of a filesystem error that names no path. It fails the test when err
// carries no errno, because the fixture then cannot pin what a line may say.
func errnoText(t *testing.T, err error) string {
	t.Helper()
	errno, ok := errors.AsType[syscall.Errno](err)
	if !ok {
		t.Fatalf("fixture: %v carries no syscall.Errno", err)
	}
	return errno.Error()
}

// assertNoPathAttrs fails when record r carries a filesystem path or a raw
// error. A marker line names no path: an operator's log pipeline may ship it
// off the host, and the path can hold a secret the caller put in the app name.
func assertNoPathAttrs(t *testing.T, msg string, r map[string]any, path string) {
	t.Helper()
	for _, key := range []string{"path", "dir", "error", "err"} {
		if v, ok := r[key]; ok {
			t.Errorf("%q line carries a %q attribute = %v, want it dropped", msg, key, v)
		}
	}
	for key, val := range r {
		s, ok := val.(string)
		if !ok {
			continue
		}
		if strings.Contains(s, path) {
			t.Errorf("%q line attribute %q = %q, want no part of the marker path %q", msg, key, s, path)
		}
		if dir := filepath.Dir(path); strings.Contains(s, dir) {
			t.Errorf("%q line attribute %q = %q, want no part of the marker folder %q", msg, key, s, dir)
		}
	}
}
