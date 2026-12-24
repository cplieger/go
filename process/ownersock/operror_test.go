package ownersock

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// realDialFailure is the error the standard dialer returns.
func realDialFailure(addr string, cause error) error {
	return &net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Name: addr, Net: "unix"}, Err: cause}
}

func wantPrefix(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error %v, want it to start with %q", err, want)
	}
}

// TestListenRefusalsNameTheStep drives each Listen site that reaches the
// operating system with an outside input, on every uid, through the probe
// seam: the probe runs between the first bind and the removal of a dead
// socket, so it can change what the later steps find.
func TestListenRefusalsNameTheStep(t *testing.T) {
	t.Run("the probe's own dial error", func(t *testing.T) {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		withProbeDial(t, func(_ context.Context, _, addr string) (net.Conn, error) {
			return nil, realDialFailure(addr, os.NewSyscallError("connect", syscall.EAGAIN))
		})
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("Listen: %v, want the probe's EAGAIN", err)
		}
		wantPrefix(t, err, "ownersock: probing the socket")
	})
	t.Run("the second bind", func(t *testing.T) {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		withProbeDial(t, func(_ context.Context, _, addr string) (net.Conn, error) {
			if err := os.RemoveAll(dir); err != nil {
				t.Errorf("removing the socket directory: %v", err)
			}
			return nil, realDialFailure(addr, os.NewSyscallError("connect", syscall.ENOENT))
		})
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Listen: %v, want the second bind's ENOENT", err)
		}
		wantPrefix(t, err, "ownersock: binding the socket")
	})
	t.Run("removing the dead socket", func(t *testing.T) {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		withProbeDial(t, func(_ context.Context, _, addr string) (net.Conn, error) {
			// A directory that is not empty takes the socket's place, so the
			// removal fails with ENOTEMPTY whatever the uid.
			if err := os.Remove(path); err != nil {
				t.Errorf("removing the socket: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
				t.Errorf("planting a directory: %v", err)
			}
			return nil, realDialFailure(addr, os.NewSyscallError("connect", syscall.ECONNREFUSED))
		})
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, syscall.ENOTEMPTY) {
			t.Fatalf("Listen: %v, want the removal's ENOTEMPTY", err)
		}
		wantPrefix(t, err, "ownersock: removing a dead socket")
	})
	t.Run("a socket directory that is a file", func(t *testing.T) {
		dir, path := sockPaths(t)
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, filesafe.ErrNotFolder) {
			t.Fatalf("Listen: %v, want filesafe.ErrNotFolder", err)
		}
		wantPrefix(t, err, "ownersock: socket directory: ")
	})
	t.Run("a lock file that is a symlink", func(t *testing.T) {
		dir, path := sockPaths(t)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(dir, "elsewhere"), path+".lock"); err != nil {
			t.Fatal(err)
		}
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, filesafe.ErrLink) {
			t.Fatalf("Listen: %v, want filesafe.ErrLink", err)
		}
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != path+".lock" {
			t.Errorf("Listen: %v, want the lock file's path in it", err)
		}
		wantPrefix(t, err, "ownersock: socket lock: ")
	})
}

// TestListenChmodRefusal makes the socket's mode change fail after a good
// bind. The refusal is that one failure, and the listener it closed adds
// nothing to it.
func TestListenChmodRefusal(t *testing.T) {
	_, path := sockPaths(t)
	old := chmod
	chmod = func(_ *os.Root, name string, _ os.FileMode) error {
		return &fs.PathError{Op: "chmod", Path: name, Err: syscall.EPERM}
	}
	t.Cleanup(func() { chmod = old })
	_, err := Listen(Config{Path: path})
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("Listen: %v, want the chmod's EPERM", err)
	}
	wantPrefix(t, err, "ownersock: setting the socket's mode: ")
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat after the refusal: %v, want the socket removed with the listener", err)
	}
}
