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
	"time"
)

// secretDir is a socket directory whose name looks like a credential, so a
// message that renders the path is caught by the secret it would print.
const secretDir = "run-sk_live_SECRET123"

// secretSock is a socket path, not yet created, inside a secretDir.
func secretSock(t *testing.T) (dir, path string) {
	t.Helper()
	dir = filepath.Join(shortRoot(t), secretDir)
	return dir, filepath.Join(dir, "s.sock")
}

// realDialFailure is the error the standard dialer returns, whose text names
// the address it dialled.
func realDialFailure(addr string, cause error) error {
	return &net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Name: addr, Net: "unix"}, Err: cause}
}

// noSecret fails when err's text holds the socket directory's name.
func noSecret(t *testing.T, err error, wantPrefix string) {
	t.Helper()
	msg := err.Error()
	if strings.Contains(msg, secretDir) {
		t.Errorf("error %q renders the socket path", msg)
	}
	if wantPrefix != "" && !strings.HasPrefix(msg, wantPrefix) {
		t.Errorf("error %q, want it to start with %q", msg, wantPrefix)
	}
}

// TestOpErrorRendersNoPath feeds opError the errors the operating system
// returns for each operation Listen makes on a socket path. Every one of
// them names the path; the message keeps the operation and the reason, and
// errors.Is still finds the cause. It stands in for the Lstat and chmod
// sites, which no input from outside the package reaches.
func TestOpErrorRendersNoPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), secretDir, "admin.sock")
	_, serr := os.Lstat(missing)
	cerr := os.Chmod(missing, 0o600)
	for _, c := range []struct {
		op  string
		err error
	}{
		{"reading the socket path", serr},
		{"setting the socket's mode", cerr},
	} {
		t.Run(c.op, func(t *testing.T) {
			if c.err == nil || !strings.Contains(c.err.Error(), secretDir) {
				t.Fatalf("the operating system's error %v does not name the path; the case proves nothing", c.err)
			}
			err := &opError{op: c.op, err: c.err}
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

// TestListenRefusalsRenderNoPath drives each Listen site that reaches the
// operating system with an outside input, on every uid, through the probe
// seam: the probe runs between the first bind and the removal of a dead
// socket, so it can change what the later steps find.
func TestListenRefusalsRenderNoPath(t *testing.T) {
	t.Run("the probe's own dial error", func(t *testing.T) {
		dir, path := secretSock(t)
		deadSocket(t, dir, path)
		withProbeDial(t, func(_ context.Context, _, addr string) (net.Conn, error) {
			return nil, realDialFailure(addr, os.NewSyscallError("connect", syscall.EAGAIN))
		})
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("Listen: %v, want the probe's EAGAIN", err)
		}
		noSecret(t, err, "ownersock: probing the socket")
	})
	t.Run("the second bind", func(t *testing.T) {
		dir, path := secretSock(t)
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
		noSecret(t, err, "ownersock: binding the socket")
	})
	t.Run("removing the dead socket", func(t *testing.T) {
		dir, path := secretSock(t)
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
		noSecret(t, err, "ownersock: removing a dead socket")
	})
}

// TestConnectionErrorsRenderNoPath covers the errors a served listener and
// its connections return, on both ends. Each must keep its *net.OpError type
// and its cause, which net/http reads, and drop the address.
func TestConnectionErrorsRenderNoPath(t *testing.T) {
	_, path := secretSock(t)
	ln := listens(t, path, nil)
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			t.Errorf("Accept: %v", err)
		}
		accepted <- c
	}()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := <-accepted
	if server == nil {
		t.FailNow()
	}
	cc := &clientConn{Conn: client, decided: make(chan struct{}), path: path}
	// A deadline that has passed fails a live connection's write and read
	// with a timeout, the errors a closed one never returns.
	past := time.Now().Add(-time.Second)
	if err := cc.SetWriteDeadline(past); err != nil {
		t.Fatal(err)
	}
	if err := server.SetReadDeadline(past); err != nil {
		t.Fatal(err)
	}
	_, ctimeout := cc.Write([]byte("x"))
	_, stimeout := server.Read(make([]byte, 1))
	for name, err := range map[string]error{"client write past its deadline": ctimeout, "server read past its deadline": stimeout} {
		t.Run(name, func(t *testing.T) {
			if err == nil {
				t.Fatal("no error, want a timeout")
			}
			noSecret(t, err, "")
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("errors.Is(%v, os.ErrDeadlineExceeded) = false, want the cause kept", err)
			}
			if ne, ok := err.(net.Error); !ok || !ne.Timeout() { //nolint:errorlint // net/http asserts net.Error directly
				t.Errorf("error %v is not a net.Error reporting Timeout, which net/http reads", err)
			}
		})
	}
	_ = cc.Close()
	_ = server.Close()
	if err := ln.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	_, cerr := cc.Read(make([]byte, 1))
	_, werr := cc.Write([]byte("x"))
	_, sread := server.Read(make([]byte, 1))
	_, swrite := server.Write([]byte("x"))
	_, aerr := ln.Accept()
	for name, err := range map[string]error{
		"client read":           cerr,
		"client write":          werr,
		"server read":           sread,
		"server write":          swrite,
		"Accept after Close":    aerr,
		"second listener Close": ln.Close(),
		"second server Close":   server.Close(),
	} {
		t.Run(name, func(t *testing.T) {
			if err == nil {
				t.Fatal("no error, want one from a closed socket")
			}
			noSecret(t, err, "")
			if !errors.Is(err, net.ErrClosed) {
				t.Errorf("errors.Is(%v, net.ErrClosed) = false, want the cause kept", err)
			}
			if _, ok := err.(*net.OpError); !ok { //nolint:errorlint // net/http asserts this exact type
				t.Errorf("error is a %T, want a *net.OpError", err)
			}
		})
	}
}
