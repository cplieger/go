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

	"github.com/cplieger/go/slogx"
)

// The codes an [*Error] from [Client] carries: stable strings a
// command-line tool may match and map to its own sentences.
const (
	// CodePeerRefused: the caller's uid is not the server's. Either the
	// server closed the connection before any answer, or the client found the
	// socket served by another uid, or could not read the server's uid, and
	// wrote nothing.
	CodePeerRefused = "admin_peer_refused"
	// CodeUnavailable: no server listens at the path (ENOENT, ECONNREFUSED).
	CodeUnavailable = "admin_unavailable"
	// CodeDenied: the socket's directory or file refused the caller (EACCES).
	CodeDenied = "admin_denied"
	// CodeDialFailed: the dial failed for any other reason.
	CodeDialFailed = "admin_dial_failed"
)

// The hints an [*Error] carries, each a sentence a command-line tool prints
// as it is. None names the socket path, which the caller passed to [Client].
const (
	deniedHint = "only the server's user can use the admin socket; " +
		"run the command as that user (docker exec --user <PUID>:<PGID>)"
	unavailableHint = "no server is listening on the admin socket; is the app running? " +
		"A command runs in-process only when the app cannot start"
	dialFailedHint = "the admin socket could not be dialled; check the path and whether the app is running"
	serverHint     = "the admin socket's server could not be shown to run as this command's user; " +
		"run the command as the app's user (docker exec --user <PUID>:<PGID>), " +
		"and if it already does, the socket at the path is not the app's"
)

// Error is a [Client] failure with a stable code and a hint a command-line
// tool can print as it is. Its cause matches with errors.Is and errors.As.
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
// request's host, with keep-alives off so each request has its own
// connection. Each connection is peer-checked before a byte is written: on
// Linux the server's uid, read with SO_PEERCRED, must equal the caller's
// effective uid, and on every other OS every connection is refused. So a
// socket another user bound at the path, in a directory that user can
// write, never receives a request. Its errors match [*Error] with errors.As
// when the caller's uid is not the server's ([CodePeerRefused]), no server
// listens ([CodeUnavailable]), the caller may not reach the socket
// ([CodeDenied]) or the dial failed any other way ([CodeDialFailed]). It
// sets no timeout: the caller bounds a call with its request's context or
// Client's Timeout.
func Client(path string) *http.Client {
	dial, serverUID := clientDial, serverPeerUID
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := checkPathLen(path); err != nil {
				return nil, err
			}
			c, err := dial(ctx, "unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
			if err != nil {
				return nil, dialError(withoutAddr(err))
			}
			if err := checkServer(c, serverUID); err != nil {
				_ = c.Close()
				return nil, err
			}
			return &clientConn{Conn: c, decided: make(chan struct{})}, nil
		},
		DisableKeepAlives: true,
	}}
}

// errServerUID is the cause of a [CodePeerRefused] the client decided: the
// socket's server runs as another uid than the caller.
var errServerUID = errors.New("ownersock: the socket's server runs as another user")

// checkServer refuses a connection whose server's uid is not the caller's
// effective uid, or cannot be read.
func checkServer(c *net.UnixConn, serverUID func(*net.UnixConn) (int, error)) error {
	uid, err := serverUID(c)
	if err != nil {
		return &Error{Code: CodePeerRefused, Hint: serverHint, cause: err}
	}
	if uid != os.Geteuid() {
		return &Error{Code: CodePeerRefused, Hint: serverHint, cause: errServerUID}
	}
	return nil
}

func dialError(err error) error {
	switch {
	case errors.Is(err, syscall.EACCES):
		return &Error{Code: CodeDenied, Hint: deniedHint, cause: err}
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ECONNREFUSED):
		return &Error{Code: CodeUnavailable, Hint: unavailableHint, cause: err}
	}
	return &Error{Code: CodeDialFailed, Hint: dialFailedHint, cause: err}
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
				c.refusal = &Error{Code: CodePeerRefused, Hint: deniedHint, cause: withoutAddr(err)}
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

// closedByPeer includes ENOTCONN, which darwin's write(2) returns on a unix
// socket whose peer has closed.
func closedByPeer(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ENOTCONN)
}
