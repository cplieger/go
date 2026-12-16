package scheduler

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func lockPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), ".test.lock")
}

func TestTryLockMutualExclusion(t *testing.T) {
	t.Parallel()
	path := lockPath(t)

	first, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("first TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}

	// flock is per open-file-description, so a second acquisition contends even
	// within the same process.
	second, ok, err := TryLock(path)
	if err != nil {
		t.Fatalf("second TryLock err = %v, want nil", err)
	}
	if ok {
		second.Unlock()
		t.Fatal("second TryLock acquired the lock while the first still held it")
	}

	first.Unlock()

	third, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("third TryLock after unlock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	third.Unlock()
}

func TestTryLockOpenError(t *testing.T) {
	t.Parallel()
	// A path whose parent does not exist cannot be created or opened.
	path := filepath.Join(t.TempDir(), "tok3n-abc123", ".lock")
	_, ok, err := TryLock(path)
	if err == nil {
		t.Fatal("TryLock on an uncreatable path err = nil, want an error")
	}
	if ok {
		t.Fatal("TryLock on an uncreatable path ok = true, want false")
	}
	wantPathError(t, err, path, fs.ErrNotExist)
}

// wantPathError fails the test unless err is an *Error whose message omits
// path while its cause stays whole: errors.As reaches the *fs.PathError
// naming path, the caller's own, and errors.Is matches cause.
func wantPathError(t *testing.T, err error, path string, cause error) {
	t.Helper()
	if strings.Contains(err.Error(), "tok3n-abc123") {
		t.Errorf("error = %q, must not render the path", err)
	}
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Fatalf("error %v is not an *Error", err)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != path {
		t.Errorf("errors.As to *fs.PathError = (%v, %v), want the cause naming %q", pe, ok, path)
	}
	if !errors.Is(err, cause) {
		t.Errorf("errors.Is(%v, %v) = false, want the cause kept", err, cause)
	}
}

// wantDerivedError fails the test unless err is an *Error on a file this
// package derived: its message names the file by name and holds no other part
// of its path, errors.As reaches no *fs.PathError, and errors.Is still
// matches errno and each of its fs sentinels.
func wantDerivedError(t *testing.T, err error, name string, errno syscall.Errno, sentinels ...error) {
	t.Helper()
	if strings.Contains(err.Error(), "tok3n-abc123") {
		t.Errorf("error = %q, must not render the path", err)
	}
	if !strings.Contains(err.Error(), name) {
		t.Errorf("error = %q, want it to name the file %s", err, name)
	}
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Fatalf("error %v is not an *Error", err)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reached %#v, want no *fs.PathError on a derived path", pe)
	}
	for _, target := range append([]error{errno}, sentinels...) {
		if !errors.Is(err, target) {
			t.Errorf("errors.Is(%v, %v) = false, want the errno kept", err, target)
		}
	}
}

// TestErrorRendersNoPath pins where the path sits, not only what the message
// says: the cause behind Unwrap, so no rendering of the struct reaches it. The
// cause is the one os.OpenFile answers with at lock.go's call site, whose own
// exported Path field holds the caller's path.
func TestErrorRendersNoPath(t *testing.T) {
	t.Parallel()
	const path = "/srv/state/tok3n-abc123/.lock"
	cause := &fs.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
	err := fileFault("open lock file", cause)

	if got := fmt.Sprintf("%#v", err); strings.Contains(got, path) {
		t.Errorf("%%#v of the error = %s, must not render the path", got)
	}
	if got := fmt.Sprintf("%+v", *err); strings.Contains(got, path) {
		t.Errorf("%%+v of the dereferenced error = %s, must not render the path", got)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Error("lock not taken", "err", *err)
	if strings.Contains(buf.String(), path) {
		t.Errorf("log record %s, must not render the path", buf.String())
	}
	if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe != cause {
		t.Errorf("errors.As to *fs.PathError = (%v, %v), want the cause the call site passed", pe, ok)
	}
}

func TestReadHolder(t *testing.T) {
	t.Parallel()
	path := lockPath(t)

	before := time.Now()
	lock, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer lock.Unlock()

	since, known := ReadHolder(path)
	if !known {
		t.Fatal("ReadHolder after acquire known = false, want true")
	}
	// The recorded time is written at acquisition, so it sits between the
	// pre-acquire timestamp and now (allowing a small clock slack).
	if since.Before(before.Add(-time.Second)) || since.After(time.Now().Add(time.Second)) {
		t.Errorf("ReadHolder since = %s, want near %s", since, before)
	}
}

func TestReadHolderMissingFile(t *testing.T) {
	t.Parallel()
	_, known := ReadHolder(filepath.Join(t.TempDir(), "never-created.lock"))
	if known {
		t.Error("ReadHolder(missing) known = true, want false")
	}
}

func TestReadHolderTornOrGarbageLine(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".torn.lock")
	if err := os.WriteFile(path, []byte("not-a-timestamp\n"), 0o644); err != nil {
		t.Fatalf("seeding lock file: %v", err)
	}
	since, known := ReadHolder(path)
	if known {
		t.Errorf("ReadHolder(garbage) known = true, want false")
	}
	if !since.IsZero() {
		t.Errorf("ReadHolder(garbage) since = %s, want zero time", since)
	}
}

func TestReadHolderUnreadablePath(t *testing.T) {
	t.Parallel()
	// Opening a directory succeeds but ReadAt fails with a non-EOF error, so
	// ReadHolder must report the holder as unknown rather than parse garbage.
	since, known := ReadHolder(t.TempDir())
	if known {
		t.Errorf("ReadHolder(directory) known = true, want false")
	}
	if !since.IsZero() {
		t.Errorf("ReadHolder(directory) since = %s, want zero time", since)
	}
}

// TestReadHolderFileLongerThanTheReadWindow pins that the fixed read buffer is
// a window, not a size requirement: a lock file long enough to fill it without
// reaching EOF still yields the holder timestamp, so a short read is the
// tolerated case rather than the required one.
func TestReadHolderFileLongerThanTheReadWindow(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".padded.lock")
	want := time.Date(2026, 8, 21, 10, 30, 0, 0, time.UTC)
	padded := want.Format(time.RFC3339Nano) + strings.Repeat(" ", 80)
	if err := os.WriteFile(path, []byte(padded), 0o644); err != nil {
		t.Fatalf("seeding lock file: %v", err)
	}

	since, known := ReadHolder(path)
	if !known {
		t.Fatalf("ReadHolder(%d-byte file) known = false, want true", len(padded))
	}
	if !since.Equal(want) {
		t.Errorf("ReadHolder(%d-byte file) since = %s, want %s", len(padded), since, want)
	}
}

func TestWriteHolderTruncatesStaleTail(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".holder.lock")
	// Seed a longer valid line than writeHolder produces, plus a tail. If
	// writeHolder skipped Truncate, the shorter new line would leave the
	// tail behind and ReadHolder would fail to parse the mixed content.
	seed := "2099-12-31T23:59:59.999999999Z\nleftover-stale-tail-bytes\n"
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatalf("seeding lock file: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = f.Close() }()

	writeHolder(f)

	since, known := ReadHolder(path)
	if !known {
		t.Fatal("ReadHolder after writeHolder over a longer line: known = false, want true (stale tail not truncated)")
	}
	if d := time.Since(since); d < 0 || d > time.Minute {
		t.Errorf("ReadHolder since = %s (age %s), want a fresh near-now timestamp", since, d)
	}
}
