package ownersock

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// plantAsUID binds a plain listener at path on a thread whose uids are uid,
// so the kernel's SO_PEERCRED names uid for every connection to it, as for a
// socket another user planted. setresuid(2) through the raw syscall changes
// this thread only, where syscall.Setresuid changes every thread; the
// goroutine ends still locked, so the runtime ends the thread with it.
func plantAsUID(t *testing.T, path string, uid int) *net.UnixListener {
	t.Helper()
	type bound struct {
		ln  *net.UnixListener
		err error
	}
	done := make(chan bound, 1)
	go func() {
		runtime.LockOSThread()
		if _, _, errno := syscall.RawSyscall(syscall.SYS_SETRESUID, uintptr(uid), uintptr(uid), uintptr(uid)); errno != 0 {
			done <- bound{err: errno}
			return
		}
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		done <- bound{ln, err}
	}()
	b := <-done
	if b.err != nil {
		t.Fatalf("binding as uid %d: %v", uid, b.err)
	}
	t.Cleanup(func() { _ = b.ln.Close() })
	return b.ln
}

// TestClient_refusesARealServerOfAnotherUser plants the socket under another
// uid in a directory that uid can write, with the real credential reader on
// both sides. Changing a thread's uids needs root.
func TestClient_refusesARealServerOfAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("binding as another uid needs root")
	}
	dir, path := sockPaths(t)
	if err := os.Chmod(filepath.Dir(dir), 0o711); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	got := acceptOne(t, plantAsUID(t, path, otherUID()))
	_, err := get(t, path)
	wantServerRefused(t, err, errServerUID, got)
}
