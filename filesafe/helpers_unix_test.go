//go:build !windows

package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

// msgPrivateDirRepaired is the line EnsurePrivateDir logs after repairing a
// created directory's mode.
const msgPrivateDirRepaired = "filesafe: created directory did not keep the requested mode; repaired"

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
// records every dir it is asked to sync and then runs the original,
// restoring it on test end. Returns a function reporting the recorded dirs
// in call order. Callers must not use t.Parallel: package state.
func recordFsyncRootDir(t *testing.T) func() []string {
	t.Helper()
	orig := fsyncRootDir
	t.Cleanup(func() { fsyncRootDir = orig })
	var mu sync.Mutex
	var seen []string
	fsyncRootDir = func(root *os.Root, dir string) error {
		mu.Lock()
		seen = append(seen, dir)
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

// stubFsyncDir replaces the package fsyncDir seam with fn, restoring the
// original on test end. Callers must not use t.Parallel: package state.
func stubFsyncDir(t *testing.T, fn func(dir string) error) {
	t.Helper()
	orig := fsyncDir
	t.Cleanup(func() { fsyncDir = orig })
	fsyncDir = fn
}

// recordFsyncDir replaces the package fsyncDir seam with one that records
// every dir it is asked to sync and then runs the original, restoring it on
// test end. Returns a function reporting the recorded dirs in call order.
// Callers must not use t.Parallel: package state.
func recordFsyncDir(t *testing.T) func() []string {
	t.Helper()
	orig := fsyncDir
	t.Cleanup(func() { fsyncDir = orig })
	var mu sync.Mutex
	var seen []string
	fsyncDir = func(dir string) error {
		mu.Lock()
		seen = append(seen, dir)
		mu.Unlock()
		return orig(dir)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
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

// assertModeTooOpen requires err to be a *ModeTooOpenError naming name with
// mode want, then widens path to 0777 and requires the error to still report
// want: the refusal describes what was checked, not what is there now.
func assertModeTooOpen(t *testing.T, err error, path, name string, want os.FileMode) {
	t.Helper()
	if !errors.Is(err, ErrModeTooOpen) {
		t.Errorf("err = %v, want it to match ErrModeTooOpen", err)
	}
	mt, ok := errors.AsType[*ModeTooOpenError](err)
	if !ok {
		t.Fatalf("err = %v, want a *ModeTooOpenError", err)
	}
	if mt.Name() != name || mt.Mode != want {
		t.Errorf("ModeTooOpenError = {Name: %q, Mode: %#o}, want {Name: %q, Mode: %#o}", mt.Name(), uint32(mt.Mode), name, uint32(want))
	}
	msg := err.Error()
	if err := os.Chmod(path, 0o777); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
	if mt.Mode != want || err.Error() != msg {
		t.Errorf("after chmod 0777: Mode %#o, message %q; want Mode %#o and message %q unchanged", uint32(mt.Mode), err.Error(), uint32(want), msg)
	}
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
