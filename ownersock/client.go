package ownersock

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"
)

// The codes an [*Error] from [Client] carries: stable strings a
// command-line tool may match and map to its own sentences.
const (
	// CodePeerRefused: the server closed the connection before any answer,
	// because the caller's uid is not the server's.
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
)

// osReason returns the operating system's own reason for err, "" when err
// holds none. A syscall.Errno's text is a fixed table entry, so it names no
// path, unlike the *net.OpError or *os.SyscallError around it.
func osReason(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	return ""
}

// Error is a [Client] failure with a stable code and a hint a command-line
// tool can print as it is. Its cause matches with errors.Is and errors.As.
// It holds no exported path or cause, so no rendering of the struct, such
// as json.Marshal or %#v, shows the socket path the caller passed.
type Error struct {
	cause error
	Code  string
	Hint  string
}

// Error renders the code, the hint and the operating system's reason for
// the cause, never the cause's own text, which names the socket path.
func (e *Error) Error() string {
	msg := "ownersock: " + e.Code
	if e.Hint != "" {
		msg += ": " + e.Hint
	}
	if reason := osReason(e.cause); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

// Client returns an *http.Client that dials the socket at path whatever a
// request's host, with keep-alives off so each request has its own
// connection. Its errors match [*Error] with errors.As when the server
// refused the caller's uid ([CodePeerRefused]), no server listens
// ([CodeUnavailable]), the caller may not reach the socket ([CodeDenied]) or
// the dial failed any other way ([CodeDialFailed]). It sets no timeout:
// the caller bounds a call with its request's context or Client's Timeout.
func Client(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := checkPathLen(path); err != nil {
				return nil, err
			}
			c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
			if err != nil {
				return nil, dialError(err)
			}
			return &clientConn{Conn: c, decided: make(chan struct{})}, nil
		},
		DisableKeepAlives: true,
	}}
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
				c.refusal = &Error{Code: CodePeerRefused, Hint: deniedHint, cause: err}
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
