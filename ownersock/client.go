package ownersock

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/cplieger/go/core/slogx"
)

// The codes an [*Error] from [Dial] or [Client] carries: stable strings a
// program may match and map to its own sentences.
const (
	// CodePeerRefused: the server is not the caller's to talk to. The dial
	// found the socket served by another uid than the one it wants, or could
	// not read the server's uid, and wrote nothing; or, from [Client] only,
	// the server closed the connection before any answer, as it does to a
	// caller of another uid.
	CodePeerRefused = "admin_peer_refused"
	// CodeUnavailable: no server listens at the path (ENOENT, ECONNREFUSED).
	CodeUnavailable = "admin_unavailable"
	// CodeDenied: the socket's directory or file refused the caller (EACCES).
	CodeDenied = "admin_denied"
	// CodeDialFailed: the dial failed for any other reason.
	CodeDialFailed = "admin_dial_failed"
)

// hints holds the sentence an [*Error] carries for each failure. None names
// the socket path, which the caller passed to [Dial] or [Client].
type hints struct {
	denied, unavailable, dialFailed, server string
}

// clientHints are [Client]'s, each a sentence a command-line tool prints as
// it is.
var clientHints = hints{
	denied: "only the server's user can use the admin socket; " +
		"run the command as that user (docker exec --user <PUID>:<PGID>)",
	unavailable: "no server is listening on the admin socket; is the app running? " +
		"A command runs in-process only when the app cannot start",
	dialFailed: "the admin socket could not be dialled; check the path and whether the app is running",
	server: "the admin socket's server could not be shown to run as this command's user; " +
		"run the command as the app's user (docker exec --user <PUID>:<PGID>), " +
		"and if it already does, the socket at the path is not the app's",
}

// dialHints are [Dial]'s, which state the failure and give no advice: the
// caller may be a daemon, and only it knows the user each side runs as.
var dialHints = hints{
	denied:      "permission to connect to the socket was denied",
	unavailable: "no server is listening on the socket",
	dialFailed:  "the socket could not be dialled",
	server:      "the socket's server could not be shown to run as the user the caller named",
}

// Error is a [Dial] or [Client] failure with a stable code and a hint:
// [Client]'s tells a command-line user what to do, [Dial]'s states the
// failure. Its cause matches with errors.Is and errors.As.
// It holds no exported path or cause, so encoding/json, fmt's verbs and
// slog's handlers show no socket path the caller passed.
type Error struct {
	cause error
	Code  string
	Hint  string
}

// Error renders the code, the hint and the operating system's reason for
// the cause, never the cause's own text.
func (e *Error) Error() string {
	msg := "ownersock: " + e.Code
	if e.Hint != "" {
		msg += ": " + e.Hint
	}
	if reason := slogx.Reason(e.cause); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

// Client returns an *http.Client that dials the socket at path whatever a
// request's host, with keep-alives off. Before a connection writes a byte,
// the uid SO_PEERCRED recorded at the server's listen(2) must equal the
// caller's effective uid, read after that credential. Errors match
// [*Error]: [CodePeerRefused] when the caller's uid is not the server's,
// [CodeUnavailable] when no server listens, [CodeDenied] when the caller may
// not reach the socket, [CodeDialFailed] for any other failure. A path that no
// socket can have fails before the dial with [ErrPathTooLong] or [ErrBadPath].
// It sets no timeout: bound a call with its request's context or Timeout.
func Client(path string) *http.Client {
	d := newDialer(clientHints)
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := d.dial(ctx, path, os.Geteuid)
			if err != nil {
				return nil, err
			}
			return &clientConn{Conn: c, decided: make(chan struct{})}, nil
		},
		DisableKeepAlives: true,
	}}
}

// Dial connects to the socket at path, ctx bounding the dial, and returns the
// connection, which names no address in its errors, only once the effective
// uid SO_PEERCRED recorded at the server's listen(2), as this user namespace
// reads it, is serverUID. Otherwise it closes having written nothing, with an
// [*Error]: [CodePeerRefused] for another or unreadable uid, [CodeUnavailable],
// [CodeDenied] or [CodeDialFailed] as for [Client]. A path that no
// socket can have fails before the dial with [ErrPathTooLong] or [ErrBadPath].
func Dial(ctx context.Context, path string, serverUID int) (net.Conn, error) {
	return newDialer(dialHints).dial(ctx, path, func() int { return serverUID })
}

// dialer is one caller's dial: the test seams read when it was made, and the
// hints its errors carry.
type dialer struct {
	connect   func(context.Context, string, *net.UnixAddr, *net.UnixAddr) (*net.UnixConn, error)
	serverUID func(*net.UnixConn) (int, error)
	hints     hints
}

func newDialer(h hints) *dialer {
	return &dialer{connect: clientDial, serverUID: serverPeerUID, hints: h}
}

// dial connects to path and closes the connection, having written nothing,
// unless the server's uid reads as want(), called after that read.
func (d *dialer) dial(ctx context.Context, path string, want func() int) (net.Conn, error) {
	if err := checkPath(path); err != nil {
		return nil, err
	}
	c, err := d.connect(ctx, "unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, d.hints.dialError(withoutAddr(err))
	}
	uid, err := d.serverUID(c)
	if err == nil && uid != want() {
		err = errServerUID
	}
	if err != nil {
		_ = c.Close()
		return nil, &Error{Code: CodePeerRefused, Hint: d.hints.server, cause: err}
	}
	return unixConn{c: c}, nil
}

var errServerUID = errors.New("ownersock: the socket's server runs as another user")

func (h hints) dialError(err error) error {
	switch {
	case errors.Is(err, syscall.EACCES):
		return &Error{Code: CodeDenied, Hint: h.denied, cause: err}
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ECONNREFUSED):
		return &Error{Code: CodeUnavailable, Hint: h.unavailable, cause: err}
	}
	return &Error{Code: CodeDialFailed, Hint: h.dialFailed, cause: err}
}

// verdictWait bounds how long a failed write waits for the first read's
// verdict. net/http's read loop reads from the moment the connection is
// dialed, and a peer that closed makes that read return at once.
const verdictWait = time.Second

// clientConn turns the server's refusal into a [CodePeerRefused] error on
// every read and write of the refused connection, so the code survives
// whichever error net/http returns: with a large body the write loop's error
// wins, often a net.ErrClosed after the read loop closed the connection.
// The first read that ends decides: zero bytes and the peer's close is a
// refusal, and any byte read is an answer.
type clientConn struct {
	net.Conn
	refusal error
	decided chan struct{}
	once    sync.Once
}

func (c *clientConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 || err != nil {
		c.once.Do(func() {
			if n == 0 && closedByPeer(err) {
				c.refusal = &Error{Code: CodePeerRefused, Hint: clientHints.denied, cause: withoutAddr(err)}
			}
			close(c.decided)
		})
	}
	if err != nil && c.refusal != nil {
		return n, c.refusal
	}
	return n, withoutAddr(err)
}

func (c *clientConn) Close() error { return withoutAddr(c.Conn.Close()) }
func (c *clientConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil || !closedByPeer(err) && !errors.Is(err, net.ErrClosed) {
		return n, withoutAddr(err)
	}
	t := time.NewTimer(verdictWait)
	defer t.Stop()
	select {
	case <-c.decided:
		if c.refusal != nil {
			return n, c.refusal
		}
	case <-t.C:
	}
	return n, withoutAddr(err)
}

func closedByPeer(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}
