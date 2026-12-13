package ownersock

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// secretDir is a socket directory whose name looks like a credential, so a
// message that renders the path is caught by the secret it would print.
const secretDir = "run-sk_live_SECRET123"

// TestOpErrorRendersNoPath feeds opError the errors the operating system
// returns for each operation on a socket path. Every one of them names the
// path in its own text; the message must keep only the operation and the
// reason, and errors.Is must still find the cause.
func TestOpErrorRendersNoPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), secretDir, "admin.sock")
	_, lerr := net.ListenUnix("unix", &net.UnixAddr{Name: missing, Net: "unix"})
	_, serr := os.Lstat(missing)
	cerr := os.Chmod(missing, 0o600)
	rerr := os.Remove(missing)
	for _, c := range []struct {
		op  string
		err error
	}{
		{"binding the socket", lerr},
		{"reading the socket path", serr},
		{"setting the socket's mode", cerr},
		{"removing a dead socket", rerr},
	} {
		t.Run(c.op, func(t *testing.T) {
			if c.err == nil || !strings.Contains(c.err.Error(), secretDir) {
				t.Fatalf("the operating system's error %v does not name the path; the case proves nothing", c.err)
			}
			err := &opError{op: c.op, err: c.err}
			if msg := err.Error(); strings.Contains(msg, secretDir) {
				t.Errorf("Error() = %q, renders the socket path", msg)
			}
			if want := "ownersock: " + c.op + ": " + syscall.ENOENT.Error(); err.Error() != want {
				t.Errorf("Error() = %q, want %q", err.Error(), want)
			}
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("errors.Is(%v, fs.ErrNotExist) = false, want the cause kept", err)
			}
		})
	}
	if got, want := (&opError{op: "binding the socket", err: errors.New("x")}).Error(), "ownersock: binding the socket failed"; got != want {
		t.Errorf("Error() with no errno = %q, want %q", got, want)
	}
}

// TestListenBindRefusalRendersNoPath makes the bind itself fail: the lock
// file exists, so the lease opens it, but the directory is read-only, so
// the socket cannot be created there. root ignores the mode, so the test
// needs another user.
func TestListenBindRefusalRendersNoPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory's mode, so the bind cannot fail this way")
	}
	dir := filepath.Join(shortRoot(t), secretDir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	ln, err := Listen(Config{Path: path})
	if err == nil {
		_ = ln.Close()
		t.Fatal("Listen succeeded in a read-only directory, want refused")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Listen: %v, want it to match fs.ErrPermission", err)
	}
	if msg := err.Error(); strings.Contains(msg, secretDir) || !strings.HasPrefix(msg, "ownersock: binding the socket") {
		t.Errorf("Listen: %q, want the bind refusal and no path", msg)
	}
}
