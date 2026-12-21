//go:build linux

package ownersock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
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

// noSecret fails when any error in err's tree, each one a target errors.As
// can reach, renders the socket directory's name through Error(), %+v, %#v
// or encoding/json.
func noSecret(t *testing.T, err error, wantPrefix string) {
	t.Helper()
	for _, e := range errTree(err) {
		js, jerr := json.Marshal(e)
		if jerr != nil {
			t.Errorf("json.Marshal(%T): %v", e, jerr)
		}
		for verb, text := range map[string]string{
			"Error()": e.Error(), "%+v": fmt.Sprintf("%+v", e), "%#v": fmt.Sprintf("%#v", e), "json": string(js),
		} {
			if strings.Contains(text, secretDir) {
				t.Errorf("%s of the %T in the error's tree renders the socket path: %s", verb, e, text)
			}
		}
	}
	if msg := err.Error(); wantPrefix != "" && !strings.HasPrefix(msg, wantPrefix) {
		t.Errorf("error %q, want it to start with %q", msg, wantPrefix)
	}
}

// errTree is err and every error below it, in the order errors.As walks.
func errTree(err error) []error {
	if err == nil {
		return nil
	}
	errs := []error{err}
	switch u := err.(type) { //nolint:errorlint // walks the tree errors.As walks, one node at a time
	case interface{ Unwrap() error }:
		errs = append(errs, errTree(u.Unwrap())...)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			errs = append(errs, errTree(e)...)
		}
	}
	return errs
}

// TestOpErrorRendersNoPath feeds opError the error Lstat returns for a
// missing path, which names the path. The message keeps the operation and the
// reason, and errors.Is still finds the cause. It stands in for the Lstat
// site, which no input from outside the package reaches.
func TestOpErrorRendersNoPath(t *testing.T) {
	_, serr := os.Lstat(filepath.Join(t.TempDir(), secretDir, "admin.sock"))
	if serr == nil || !strings.Contains(serr.Error(), secretDir) {
		t.Fatalf("Lstat's error %v does not name the path; the case proves nothing", serr)
	}
	err := newOpError("reading the socket path", serr)
	noSecret(t, err, "")
	if want := "ownersock: reading the socket path: " + syscall.ENOENT.Error(); err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("errors.Is(%v, fs.ErrNotExist) = false, want the cause kept", err)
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
	// filesafe renders no path, but its *NameError unwraps to the
	// *fs.PathError that names one.
	t.Run("a socket directory that is a file", func(t *testing.T) {
		dir, path := secretSock(t)
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, filesafe.ErrNotDirectory) {
			t.Fatalf("Listen: %v, want filesafe.ErrNotDirectory", err)
		}
		noSecret(t, err, "ownersock: socket directory: ")
	})
	t.Run("a lock file that is a symlink", func(t *testing.T) {
		dir, path := secretSock(t)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(dir, "elsewhere"), path+".lock"); err != nil {
			t.Fatal(err)
		}
		_, err := Listen(Config{Path: path})
		if !errors.Is(err, filesafe.ErrSymlinkTarget) || !errors.Is(err, syscall.ELOOP) {
			t.Fatalf("Listen: %v, want filesafe.ErrSymlinkTarget and the open's ELOOP", err)
		}
		if _, ok := errors.AsType[*fs.PathError](err); !ok {
			t.Errorf("errors.As finds no *fs.PathError in %v, want a copy without the path", err)
		}
		noSecret(t, err, "ownersock: socket lock: ")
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
	cc := &clientConn{Conn: client, decided: make(chan struct{})}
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
	if err := cc.Close(); err != nil {
		t.Fatalf("client Close: %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatalf("server Close: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	_, cerr := cc.Read(make([]byte, 1))
	_, werr := cc.Write([]byte("x"))
	_, sread := server.Read(make([]byte, 1))
	_, swrite := server.Write([]byte("x"))
	_, aerr := ln.Accept()
	sc, ok := server.(*conn)
	if !ok {
		t.Fatalf("Accept returned a %T, want the package's *conn", server)
	}
	// Each closed-socket error keeps the Op net/http reads: "read" makes a
	// peer's reset a common read error, and "accept" keeps an Accept error
	// what Serve retries or returns on.
	for name, c := range map[string]struct {
		err error
		op  string
	}{
		"client read":                {cerr, "read"},
		"client write":               {werr, "write"},
		"client Close":               {cc.Close(), "close"},
		"client SetDeadline":         {cc.SetDeadline(time.Time{}), "set"},
		"client SetReadDeadline":     {cc.SetReadDeadline(time.Time{}), "set"},
		"client SetWriteDeadline":    {cc.SetWriteDeadline(time.Time{}), "set"},
		"server read":                {sread, "read"},
		"server write":               {swrite, "write"},
		"server Close":               {server.Close(), "close"},
		"server CloseWrite":          {sc.CloseWrite(), "close"},
		"server SetDeadline":         {server.SetDeadline(time.Time{}), "set"},
		"server SetReadDeadline":     {server.SetReadDeadline(time.Time{}), "set"},
		"server SetWriteDeadline":    {server.SetWriteDeadline(time.Time{}), "set"},
		"Accept after Close":         {aerr, "accept"},
		"listener Close after Close": {ln.Close(), "close"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.err == nil {
				t.Fatal("no error, want one from a closed socket")
			}
			noSecret(t, c.err, "")
			if !errors.Is(c.err, net.ErrClosed) {
				t.Errorf("errors.Is(%v, net.ErrClosed) = false, want the cause kept", c.err)
			}
			oe, ok := c.err.(*net.OpError) //nolint:errorlint // net/http asserts this exact type
			if !ok {
				t.Fatalf("error is a %T, want a *net.OpError", c.err)
			}
			if oe.Op != c.op || oe.Net != "unix" {
				t.Errorf("Op, Net = %q, %q, want %q, \"unix\"", oe.Op, oe.Net, c.op)
			}
		})
	}
}

// TestListenChmodRefusal makes the socket's mode change fail after a good
// bind. The refusal is that one failure, path-free, and the listener it
// closed adds nothing to it.
func TestListenChmodRefusal(t *testing.T) {
	_, path := secretSock(t)
	old := chmod
	chmod = func(_ *os.Root, name string, _ os.FileMode) error {
		return &fs.PathError{Op: "chmod", Path: name, Err: syscall.EPERM}
	}
	t.Cleanup(func() { chmod = old })
	_, err := Listen(Config{Path: path})
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("Listen: %v, want the chmod's EPERM", err)
	}
	noSecret(t, err, "")
	if got, want := err.Error(), "ownersock: setting the socket's mode: "+syscall.EPERM.Error(); got != want {
		t.Errorf("Listen: %q, want exactly %q", got, want)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat after the refusal: %v, want the socket removed with the listener", err)
	}
}
