package filesafe

import (
	"errors"
	"syscall"
	"testing"
)

// watchOpens reports, each time the returned function is called, whether
// anything opened path since watchOpens ran. inotify queues IN_OPEN when an
// open completes, so a check after the call under test misses no open.
func watchOpens(t *testing.T, path string) func() bool {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify_init1: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if _, err := syscall.InotifyAddWatch(fd, path, syscall.IN_OPEN); err != nil {
		t.Fatalf("inotify_add_watch %s: %v", path, err)
	}
	return func() bool {
		buf := make([]byte, 4096)
		n, err := syscall.Read(fd, buf)
		if errors.Is(err, syscall.EAGAIN) {
			return false
		}
		if err != nil {
			t.Fatalf("read the inotify events: %v", err)
		}
		return n > 0
	}
}
