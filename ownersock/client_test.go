//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package ownersock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const runAsTheServersUser = "docker exec --user <PUID>:<PGID>"

func asError(t *testing.T, err error) *Error {
	t.Helper()
	oerr, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("error %v (%T) is not an *ownersock.Error", err, err)
	}
	return oerr
}

func wantUnavailable(t *testing.T, err error, path string, cause syscall.Errno) {
	t.Helper()
	oerr := asError(t, err)
	if oerr.Code != CodeUnavailable {
		t.Errorf("Code = %q, want %q", oerr.Code, CodeUnavailable)
	}
	for _, want := range []string{"running", "in-process"} {
		if !strings.Contains(oerr.Hint, want) {
			t.Errorf("hint %q, want it to carry %q", oerr.Hint, want)
		}
	}
	if strings.Contains(oerr.Hint, path) {
		t.Errorf("hint %q names the path", oerr.Hint)
	}
	if !errors.Is(err, cause) {
		t.Errorf("error %v does not match %v", err, cause)
	}
}

func TestClient_reportsNoServer(t *testing.T) {
	t.Run("nothing at the path (ENOENT)", func(t *testing.T) {
		_, path := sockPaths(t)
		_, err := get(t, path)
		wantUnavailable(t, err, path, syscall.ENOENT)
	})
	t.Run("a dead server's socket (ECONNREFUSED)", func(t *testing.T) {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		_, err := get(t, path)
		wantUnavailable(t, err, path, syscall.ECONNREFUSED)
	})
}

func TestClient_reportsARefusedPeer(t *testing.T) {
	withPeerUID(t, func(*net.UnixConn) (int, error) { return otherUID(), nil })
	trustServer(t)
	_, path := sockPaths(t)
	s := serve(t, listens(t, path, nil))
	_, err := get(t, path)
	oerr := asError(t, err)
	if oerr.Code != CodePeerRefused {
		t.Errorf("Code = %q, want %q", oerr.Code, CodePeerRefused)
	}
	denied := asError(t, dialError(os.NewSyscallError("connect", syscall.EACCES)))
	if oerr.Hint != denied.Hint || !strings.Contains(oerr.Hint, runAsTheServersUser) {
		t.Errorf("hint %q, want admin_denied's %q", oerr.Hint, denied.Hint)
	}
	if n := s.hits.Load(); n != 0 {
		t.Errorf("%d requests reached the handler, want 0", n)
	}
}

// A body larger than the socket buffers makes net/http's write loop fail
// first, with EPIPE or with the read loop's close; both must still carry the
// refusal's code. Repeated because which loop's error wins is a race.
func TestClient_reportsARefusedPeerSendingABody(t *testing.T) {
	withPeerUID(t, func(*net.UnixConn) (int, error) { return otherUID(), nil })
	trustServer(t)
	_, path := sockPaths(t)
	s := serve(t, listens(t, path, nil))
	for i := range 20 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://admin/peer",
			bytes.NewReader(make([]byte, 8<<20)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := Client(path).Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatalf("request %d: a refused peer's POST succeeded", i)
		}
		if oerr, ok := errors.AsType[*Error](err); !ok || oerr.Code != CodePeerRefused {
			t.Errorf("request %d: %v, want %s", i, err, CodePeerRefused)
		}
	}
	if n := s.hits.Load(); n != 0 {
		t.Errorf("%d requests reached the handler, want 0", n)
	}
}

// closedConn is a connection the server closed before any answer: reads end
// at once with zero bytes, and writes fail with the OS's error for it.
type closedConn struct {
	net.Conn
	readErr, writeErr error
}

func (c closedConn) Read([]byte) (int, error)  { return 0, c.readErr }
func (c closedConn) Write([]byte) (int, error) { return 0, c.writeErr }

// net/http may return the write loop's error rather than the read loop's,
// and each OS names a write to a closed peer its own way.
func TestClientConn_aWriteAfterTheRefusalCarriesTheCode(t *testing.T) {
	for name, writeErr := range map[string]error{
		"EPIPE":      syscall.EPIPE,
		"ECONNRESET": syscall.ECONNRESET,
		"ENOTCONN":   syscall.ENOTCONN,
	} {
		t.Run(name, func(t *testing.T) {
			c := &clientConn{
				Conn:    closedConn{readErr: io.EOF, writeErr: os.NewSyscallError("write", writeErr)},
				decided: make(chan struct{}),
			}
			_, rerr := c.Read(make([]byte, 1))
			if rerr == nil {
				t.Fatal("Read of a closed connection succeeded")
			}
			_, werr := c.Write([]byte("POST /peer HTTP/1.1\r\n"))
			for op, err := range map[string]error{"Read": rerr, "Write": werr} {
				if oerr, ok := errors.AsType[*Error](err); !ok || oerr.Code != CodePeerRefused {
					t.Errorf("%s: %v, want %s", op, err, CodePeerRefused)
				}
				// The peer's close is the refusal's cause, and Unwrap is the
				// only way to it.
				if !errors.Is(err, io.EOF) {
					t.Errorf("%s: errors.Is(%v, io.EOF) = false, want the cause kept", op, err)
				}
			}
		})
	}
}

// acceptOne accepts one connection on ln and sends what its first read
// found: "" for the client's close with no byte written, else what came
// instead. Both waits end after 10 seconds, so a client that never dials or
// never closes fails the test instead of hanging it.
func acceptOne(t *testing.T, ln *net.UnixListener) <-chan string {
	t.Helper()
	if err := ln.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		c, err := ln.AcceptUnix()
		if err != nil {
			got <- "no connection: " + err.Error()
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		n, err := c.Read(make([]byte, 512))
		if n != 0 || !errors.Is(err, io.EOF) {
			got <- fmt.Sprintf("read %d bytes and %v", n, err)
			return
		}
		got <- ""
	}()
	return got
}

// planted binds a plain listener at path, a socket no ownersock server
// stands behind, such as another user could bind in a directory it can
// write.
func planted(t *testing.T, path string) <-chan string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return acceptOne(t, ln)
}

// wantServerRefused requires the Client's own refusal: its code, a hint
// that names both cases (the command run as another user, a socket that is
// not the app's), the cause, and a planted server that got no byte.
func wantServerRefused(t *testing.T, err, cause error, got <-chan string) {
	t.Helper()
	oerr := asError(t, err)
	if oerr.Code != CodePeerRefused {
		t.Errorf("Code = %q, want %q", oerr.Code, CodePeerRefused)
	}
	for _, want := range []string{runAsTheServersUser, "the socket at the path is not the app's"} {
		if !strings.Contains(oerr.Hint, want) {
			t.Errorf("hint %q, want it to carry %q", oerr.Hint, want)
		}
	}
	if !errors.Is(err, cause) {
		t.Errorf("errors.Is(%v, %v) = false, want the cause kept", err, cause)
	}
	if msg := <-got; msg != "" {
		t.Errorf("the planted server %s, want the client's close with no byte", msg)
	}
}

func TestClient_refusesAServerOfAnotherUser(t *testing.T) {
	withServerUID(t, func(*net.UnixConn) (int, error) { return otherUID(), nil })
	_, path := sockPaths(t)
	got := planted(t, path)
	_, err := get(t, path)
	wantServerRefused(t, err, errServerUID, got)
}

func TestClient_refusesAServerWhoseUserItCannotRead(t *testing.T) {
	withServerUID(t, func(*net.UnixConn) (int, error) {
		return -1, os.NewSyscallError("getsockopt", syscall.EINVAL)
	})
	_, path := sockPaths(t)
	got := planted(t, path)
	_, err := get(t, path)
	wantServerRefused(t, err, syscall.EINVAL, got)
	if msg := err.Error(); !strings.Contains(msg, syscall.EINVAL.Error()) {
		t.Errorf("error %q, want the operating system's reason", msg)
	}
}

func TestClient_answersOnAServedSocket(t *testing.T) {
	withPeerUID(t, func(*net.UnixConn) (int, error) { return os.Geteuid(), nil })
	trustServer(t)
	_, path := sockPaths(t)
	serve(t, listens(t, path, nil))
	for range 2 {
		if _, err := get(t, path); err != nil {
			t.Errorf("a request to a live server: %v", err)
		}
	}
}

func TestDialError_classifies(t *testing.T) {
	path := "/run/app/admin.sock"
	dial := func(errno syscall.Errno) error {
		return &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", errno)}
	}
	t.Run("EACCES is admin_denied", func(t *testing.T) {
		err := dialError(dial(syscall.EACCES))
		oerr := asError(t, err)
		if oerr.Code != CodeDenied {
			t.Errorf("Code = %q, want %q", oerr.Code, CodeDenied)
		}
		if !strings.Contains(oerr.Hint, runAsTheServersUser) {
			t.Errorf("hint %q, want it to carry %q", oerr.Hint, runAsTheServersUser)
		}
		if strings.Contains(oerr.Hint, path) {
			t.Errorf("hint %q names the path", oerr.Hint)
		}
		if !errors.Is(err, syscall.EACCES) {
			t.Errorf("error %v does not match EACCES", err)
		}
	})
	t.Run("ENOENT is admin_unavailable", func(t *testing.T) {
		wantUnavailable(t, dialError(dial(syscall.ENOENT)), path, syscall.ENOENT)
	})
	t.Run("ECONNREFUSED is admin_unavailable", func(t *testing.T) {
		wantUnavailable(t, dialError(dial(syscall.ECONNREFUSED)), path, syscall.ECONNREFUSED)
	})
	t.Run("any other error is admin_dial_failed", func(t *testing.T) {
		err := dialError(dial(syscall.EMFILE))
		oerr := asError(t, err)
		if oerr.Code != CodeDialFailed {
			t.Errorf("Code = %q, want %q", oerr.Code, CodeDialFailed)
		}
		if !errors.Is(err, syscall.EMFILE) {
			t.Errorf("error %v does not match EMFILE", err)
		}
		if msg := err.Error(); strings.Contains(msg, path) || !strings.Contains(msg, "too many open files") {
			t.Errorf("error %q, want the operating system's reason and no path", msg)
		}
	})
}

func TestClient_aPathTooLongToDialCarriesNoCode(t *testing.T) {
	path := filepath.Join(shortRoot(t), strings.Repeat("p", 200))
	_, err := get(t, path)
	if err == nil {
		t.Fatal("a request on a 200-byte path succeeded")
	}
	if oerr, ok := errors.AsType[*Error](err); ok {
		t.Errorf("got code %q, want none", oerr.Code)
	}
	msg := err.Error()
	if strings.Contains(msg, path) {
		t.Errorf("error %q names the path", msg)
	}
	if !strings.Contains(msg, strconv.Itoa(len(path))) || !strings.Contains(msg, "107") {
		t.Errorf("error %q, want the path's length and the limit", msg)
	}
}

// credSock shapes a socket path like a credential, so any part of it that
// reaches a message is visible in the test's output.
const credSock = "api-key-AKIAIOSFODNN7EXAMPLE.sock"

// TestCredentialShapedPath checks the ruling on every code a dial answers: no
// message, hint, JSON or fmt rendering of the struct holds the socket path
// or its name, and the operating system's reason still matches with
// errors.Is.
func TestCredentialShapedPath(t *testing.T) {
	path := filepath.Join(shortRoot(t), credSock)
	// The dialer's own error names the address it dialled, as net's does.
	dial := func(errno syscall.Errno) error {
		return &net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Name: path, Net: "unix"}, Err: os.NewSyscallError("connect", errno)}
	}
	for _, tc := range []struct {
		name  string
		errno syscall.Errno
		code  string
	}{
		{name: "denied", errno: syscall.EACCES, code: CodeDenied},
		{name: "unavailable", errno: syscall.ENOENT, code: CodeUnavailable},
		{name: "dial failed", errno: syscall.EMFILE, code: CodeDialFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := dialError(dial(tc.errno))
			oerr := asError(t, err)
			if oerr.Code != tc.code {
				t.Errorf("Code = %q, want %q", oerr.Code, tc.code)
			}
			// json and fmt's verbs must leave the path out too, not only
			// Error(): a caller may marshal or %#v an error it logs.
			js, jerr := json.Marshal(oerr)
			if jerr != nil {
				t.Fatalf("json.Marshal: %v", jerr)
			}
			for name, text := range map[string]string{"json": string(js), "%#v": fmt.Sprintf("%#v", oerr), "%+v": fmt.Sprintf("%+v", *oerr)} {
				if strings.Contains(text, credSock) {
					t.Errorf("%s of the error %s names the socket", name, text)
				}
			}
			for _, leak := range []string{path, credSock} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error %q names %q", err, leak)
				}
				if strings.Contains(oerr.Hint, leak) {
					t.Errorf("hint %q names %q", oerr.Hint, leak)
				}
			}
			if !errors.Is(err, tc.errno) {
				t.Errorf("error %v does not match %v", err, tc.errno)
			}
		})
	}
}

// TestClientFailuresRenderNoPath drives every Client failure class on a path
// that names a secret, through the real dialer where the class can be
// reached as root and the dial seam where it cannot. noSecret checks every
// error in the tree, so the *net.OpError the dialer returns is covered too.
func TestClientFailuresRenderNoPath(t *testing.T) {
	seam := func(t *testing.T, errno syscall.Errno) {
		t.Helper()
		old := clientDial
		clientDial = func(_ context.Context, _ string, _, raddr *net.UnixAddr) (*net.UnixConn, error) {
			return nil, realDialFailure(raddr.Name, os.NewSyscallError("connect", errno))
		}
		t.Cleanup(func() { clientDial = old })
	}
	for _, tc := range []struct {
		setup func(t *testing.T, dir, path string)
		name  string
		code  string
		cause error
	}{
		{name: "nothing at the path", code: CodeUnavailable, cause: syscall.ENOENT},
		{
			name: "a dead server's socket", code: CodeUnavailable, cause: syscall.ECONNREFUSED,
			setup: deadSocket,
		},
		{
			name: "denied", code: CodeDenied, cause: syscall.EACCES,
			setup: func(t *testing.T, _, _ string) { seam(t, syscall.EACCES) },
		},
		{
			name: "any other dial failure", code: CodeDialFailed, cause: syscall.EMFILE,
			setup: func(t *testing.T, _, _ string) { seam(t, syscall.EMFILE) },
		},
		{
			name: "a refused peer", code: CodePeerRefused, cause: nil,
			setup: func(t *testing.T, _, path string) {
				withPeerUID(t, func(*net.UnixConn) (int, error) { return otherUID(), nil })
				trustServer(t)
				serve(t, listens(t, path, nil))
			},
		},
		{
			name: "a server of another user", code: CodePeerRefused, cause: errServerUID,
			setup: func(t *testing.T, _, path string) {
				withServerUID(t, func(*net.UnixConn) (int, error) { return otherUID(), nil })
				serve(t, listens(t, path, nil))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, path := secretSock(t)
			if tc.setup != nil {
				tc.setup(t, dir, path)
			}
			_, err := get(t, path)
			if oerr := asError(t, err); oerr.Code != tc.code {
				t.Errorf("Code = %q, want %q", oerr.Code, tc.code)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("errors.Is(%v, %v) = false, want the cause kept", err, tc.cause)
			}
			if oe, ok := errors.AsType[*net.OpError](err); tc.cause != nil && !errors.Is(tc.cause, errServerUID) && (!ok || oe.Op != "dial" || oe.Net != "unix") {
				t.Errorf("errors.As finds %#v, want the dial's *net.OpError with Op and Net kept", oe)
			}
			noSecret(t, err, "")
		})
	}
	// The end-to-end refused peer's first read is usually io.EOF, which names
	// no address; a reset names the path.
	t.Run("a refused peer's reset", func(t *testing.T) {
		_, path := secretSock(t)
		cc := &clientConn{Conn: resetConn{addr: path}, decided: make(chan struct{})}
		_, err := cc.Read(make([]byte, 1))
		if oerr := asError(t, err); oerr.Code != CodePeerRefused {
			t.Errorf("Code = %q, want %q", oerr.Code, CodePeerRefused)
		}
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Errorf("errors.Is(%v, ECONNRESET) = false, want the cause kept", err)
		}
		noSecret(t, err, "")
	})
	t.Run("a path too long to dial", func(t *testing.T) {
		path := filepath.Join(shortRoot(t), secretDir, strings.Repeat("p", 200))
		_, err := get(t, path)
		if err == nil {
			t.Fatal("a request on a 200-byte path succeeded")
		}
		noSecret(t, err, "")
	})
}

// resetConn is a connection whose peer reset it, failing Read with the
// *net.OpError the standard library returns, which names addr.
type resetConn struct {
	net.Conn
	addr string
}

func (c resetConn) Read([]byte) (int, error) {
	return 0, &net.OpError{
		Op: "read", Net: "unix", Addr: &net.UnixAddr{Name: c.addr, Net: "unix"},
		Err: os.NewSyscallError("read", syscall.ECONNRESET),
	}
}
