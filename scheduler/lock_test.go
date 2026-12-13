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

	"github.com/cplieger/go/filesafe"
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

// wantPathError fails the test unless err's message omits path while
// errors.As reaches it on *Error.Path() and errors.Is still matches cause.
func wantPathError(t *testing.T, err error, path string, cause error) {
	t.Helper()
	if strings.Contains(err.Error(), "tok3n-abc123") {
		t.Errorf("error = %q, must not render the path", err)
	}
	se, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("error %v is not an *Error", err)
	}
	if se.Path() != path {
		t.Errorf("Error.Path() = %q, want %q", se.Path(), path)
	}
	if !errors.Is(err, cause) {
		t.Errorf("errors.Is(%v, %v) = false, want the cause kept", err, cause)
	}
}

// TestErrorRendersNoPath pins where the path sits, not only what the message
// says: the operand behind Path() and the cause behind Unwrap, so no rendering
// of the struct reaches either. The cause is the one os.OpenFile answers with
// at lock.go's call site, whose own exported Path field holds that operand.
func TestErrorRendersNoPath(t *testing.T) {
	t.Parallel()
	const path = "/srv/state/tok3n-abc123/.lock"
	cause := &fs.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
	err := pathFault("open lock file", path, cause)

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
	if err.Path() != path {
		t.Errorf("Error.Path() = %q, want %q", err.Path(), path)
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
	if err := os.WriteFile(holderPath(path), []byte("not-a-timestamp\n"), 0o600); err != nil {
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
	path := filepath.Join(t.TempDir(), ".dir.lock")
	if err := os.Mkdir(holderPath(path), 0o700); err != nil {
		t.Fatalf("blocking the holder path: %v", err)
	}
	since, known := ReadHolder(path)
	if known {
		t.Errorf("ReadHolder(holder is a directory) known = true, want false")
	}
	if !since.IsZero() {
		t.Errorf("ReadHolder(holder is a directory) since = %s, want zero time", since)
	}
}

func TestWriteHolderReplacesALongerLine(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".holder.lock")
	seed := "2099-12-31T23:59:59.999999999Z\nleftover-stale-tail\n"
	if err := os.WriteFile(holderPath(path), []byte(seed), 0o600); err != nil {
		t.Fatalf("seeding holder file: %v", err)
	}

	writeHolder(holderPath(path))

	since, known := ReadHolder(path)
	if !known {
		t.Fatal("ReadHolder after writeHolder over a longer line: known = false, want true")
	}
	if d := time.Since(since); d < 0 || d > time.Minute {
		t.Errorf("ReadHolder since = %s (age %s), want a fresh near-now timestamp", since, d)
	}
}

func TestTryLockRefusesASymlinkAtPath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".lock")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	l, ok, err := TryLock(path)
	if ok {
		l.Unlock()
		t.Fatal("TryLock(symlink) acquired the lock, want a refusal")
	}
	if err == nil {
		t.Fatal("TryLock(symlink) err = nil, want a refusal")
	}
	wantPathError(t, err, path, filesafe.ErrSymlinkTarget)
	if raw, rerr := os.ReadFile(target); rerr != nil || string(raw) != "keep\n" {
		t.Errorf("symlink target after TryLock = (%q, %v), want it untouched", raw, rerr)
	}
	if _, serr := os.Lstat(holderPath(path)); !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("holder file after a refused TryLock: lstat err = %v, want none written", serr)
	}
}

// TestTryLockRefusesAFileOthersCanOpen pins the group/other-access refusal: a
// lock file another user can open could be held against its owner.
func TestTryLockRefusesAFileOthersCanOpen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "tok3n-abc123.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	l, ok, err := TryLock(path)
	if ok {
		l.Unlock()
		t.Fatal("TryLock(0644 file) acquired the lock, want a refusal")
	}
	if err == nil {
		t.Fatal("TryLock(0644 file) err = nil, want a refusal")
	}
	wantPathError(t, err, path, filesafe.ErrModeTooOpen)
}

func TestTryLockCreatesPrivateFiles(t *testing.T) {
	t.Parallel()
	path := lockPath(t)
	l, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer l.Unlock()

	for _, p := range []string{path, holderPath(path)} {
		fi, serr := os.Lstat(p)
		if serr != nil {
			t.Errorf("lstat %s: %v", filepath.Base(p), serr)
			continue
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want a regular file at 0600", filepath.Base(p), fi.Mode())
		}
	}
}

// TestTryLockRelativePath pins that a relative path resolves against the
// working directory. t.Chdir rules out t.Parallel.
func TestTryLockRelativePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	l, ok, err := TryLock(".rel.lock")
	if err != nil || !ok {
		t.Fatalf("TryLock(relative) = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer l.Unlock()
	if _, serr := os.Stat(filepath.Join(dir, ".rel.lock")); serr != nil {
		t.Errorf("lock file under the working directory: %v", serr)
	}
	if _, known := ReadHolder(".rel.lock"); !known {
		t.Error("ReadHolder(relative) known = false, want true")
	}
}
