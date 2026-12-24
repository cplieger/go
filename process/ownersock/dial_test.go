package ownersock

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Dial's hints, written out so a test fails when Dial carries another set.
const (
	dialDeniedHint      = "permission to connect to the socket was denied"
	dialUnavailableHint = "no server is listening on the socket"
	dialFailedHint      = "the socket could not be dialled"
	dialServerHint      = "the socket's server could not be shown to run as the user the caller named"
)

func wantDialError(t *testing.T, err error, code, hint string, cause error) {
	t.Helper()
	oerr := asError(t, err)
	if oerr.Code != code || oerr.Hint != hint {
		t.Errorf("Code, Hint = %q, %q, want %q, %q", oerr.Code, oerr.Hint, code, hint)
	}
	if !errors.Is(err, cause) {
		t.Errorf("errors.Is(%v, %v) = false, want the cause kept", err, cause)
	}
}

// refusedBy makes the server's uid read as uid, or fail with err, and keeps
// the connection Dial read it from, so a test can show Dial closed it.
func refusedBy(t *testing.T, uid int, err error) **net.UnixConn {
	t.Helper()
	raw := new(*net.UnixConn)
	withServerUID(t, func(c *net.UnixConn) (int, error) {
		*raw = c
		return uid, err
	})
	return raw
}

// wantDialRefused requires Dial's own refusal of the server: no connection,
// its code and hint, the cause, the dialled connection closed by Dial, and a
// planted server that got no byte.
func wantDialRefused(t *testing.T, c net.Conn, err, cause error, raw **net.UnixConn, got <-chan string) {
	t.Helper()
	if c != nil {
		t.Errorf("Dial returned a connection %T beside its error", c)
	}
	wantDialError(t, err, CodePeerRefused, dialServerHint, cause)
	if *raw == nil {
		t.Fatal("Dial never read the server's uid")
	}
	if err := (*raw).SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the dialled connection's SetDeadline = %v, want net.ErrClosed: Dial left it open", err)
	}
	if msg := <-got; msg != "" {
		t.Errorf("the planted server %s, want the dialer's close with no byte", msg)
	}
}

func TestDial_writesToAServerOfTheNamedUID(t *testing.T) {
	_, path := sockPaths(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := ln.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		s, err := ln.AcceptUnix()
		if err != nil {
			got <- "no connection: " + err.Error()
			return
		}
		defer s.Close()
		_ = s.SetDeadline(time.Now().Add(10 * time.Second))
		b, err := io.ReadAll(s)
		if err != nil {
			got <- "read error: " + err.Error()
			return
		}
		got <- string(b)
	}()
	c, err := Dial(t.Context(), path, os.Geteuid())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := c.Write([]byte("token")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if b := <-got; b != "token" {
		t.Errorf("the server read %q, want %q", b, "token")
	}
}

// The uid the caller names need not be its own: a host dialling a control
// plane of another user names the control plane's.
func TestDial_admitsTheUIDTheCallerNames(t *testing.T) {
	withServerUID(t, func(*net.UnixConn) (int, error) { return otherUID(), nil })
	_, path := sockPaths(t)
	planted(t, path)
	c, err := Dial(t.Context(), path, otherUID())
	if err != nil {
		t.Fatalf("Dial naming the server's uid: %v", err)
	}
	_ = c.Close()
}

func TestDial_refusesAServerOfAnotherUID(t *testing.T) {
	raw := refusedBy(t, otherUID(), nil)
	_, path := sockPaths(t)
	got := planted(t, path)
	c, err := Dial(t.Context(), path, os.Geteuid())
	wantDialRefused(t, c, err, errServerUID, raw, got)
}

func TestDial_refusesAServerWhoseUIDItCannotRead(t *testing.T) {
	raw := refusedBy(t, -1, os.NewSyscallError("getsockopt", syscall.EINVAL))
	_, path := sockPaths(t)
	got := planted(t, path)
	c, err := Dial(t.Context(), path, os.Geteuid())
	wantDialRefused(t, c, err, syscall.EINVAL, raw, got)
}

// Dial's dial failures carry its own hints, which give a daemon no
// command-line advice, and name no path.
func TestDial_failuresCarryDialHints(t *testing.T) {
	t.Run("nothing at the path", func(t *testing.T) {
		_, path := secretSock(t)
		_, err := Dial(t.Context(), path, os.Geteuid())
		wantDialError(t, err, CodeUnavailable, dialUnavailableHint, syscall.ENOENT)
		noSecret(t, err, "")
	})
	t.Run("denied", func(t *testing.T) {
		old := clientDial
		clientDial = func(_ context.Context, _ string, _, raddr *net.UnixAddr) (*net.UnixConn, error) {
			return nil, realDialFailure(raddr.Name, os.NewSyscallError("connect", syscall.EACCES))
		}
		t.Cleanup(func() { clientDial = old })
		_, path := secretSock(t)
		_, err := Dial(t.Context(), path, os.Geteuid())
		wantDialError(t, err, CodeDenied, dialDeniedHint, syscall.EACCES)
		noSecret(t, err, "")
	})
	t.Run("a cancelled context", func(t *testing.T) {
		_, path := sockPaths(t)
		planted(t, path)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := Dial(ctx, path, os.Geteuid())
		wantDialError(t, err, CodeDialFailed, dialFailedHint, context.Canceled)
	})
}

func TestDial_aPathTooLongCarriesNoCode(t *testing.T) {
	path := filepath.Join(shortRoot(t), secretDir, strings.Repeat("p", 200))
	_, err := Dial(t.Context(), path, os.Geteuid())
	if err == nil {
		t.Fatal("Dial on a 200-byte path succeeded")
	}
	if oerr, ok := errors.AsType[*Error](err); ok {
		t.Errorf("got code %q, want none", oerr.Code)
	}
	if msg := err.Error(); !strings.Contains(msg, strconv.Itoa(len(path))) || !strings.Contains(msg, "107") {
		t.Errorf("error %q, want the path's length and the limit", msg)
	}
	noSecret(t, err, "")
}

// A dialled connection's errors drop the address that names the path, and
// ConnContext does not take it for a connection Accept peer-checked.
func TestDial_connectionNamesNoPathAndIsNotAPeer(t *testing.T) {
	_, path := secretSock(t)
	planted(t, path)
	c, err := Dial(t.Context(), path, os.Geteuid())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, ok := Peer(ConnContext(t.Context(), c)); ok {
		t.Error("Peer reports a dialled connection as peer-checked")
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, err = c.Write([]byte("x"))
	if err == nil {
		t.Fatal("Write after Close succeeded")
	}
	if oe, ok := errors.AsType[*net.OpError](err); !ok || oe.Op != "write" || !errors.Is(err, net.ErrClosed) {
		t.Errorf("Write after Close = %#v, want a *net.OpError for the write on a closed connection", err)
	}
	noSecret(t, err, "")
	err = c.SetDeadline(time.Now().Add(time.Second))
	if err == nil {
		t.Fatal("SetDeadline after Close succeeded")
	}
	noSecret(t, err, "")
}
