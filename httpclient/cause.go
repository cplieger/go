package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
)

// Cause names why a request failed below HTTP. Status answers are
// [CheckStatus]'s; a Cause names only what happened to the connection or
// the body. It encodes as text by its name, so a JSON log field or stored
// state carries "refused", never the number.
type Cause uint8

// The causes [CauseOf] reports.
const (
	CauseUnknown  Cause = iota // nil, or an error no other cause names
	CauseDNS                   // the host name did not resolve
	CauseRefused               // nothing accepted the connection
	CauseReset                 // the peer reset or closed the connection mid-exchange
	CauseTimeout               // a deadline or timeout expired
	CauseTLS                   // the TLS handshake failed: a certificate, an alert, or a plain-HTTP answer
	CauseTooLarge              // a body went over its cap
)

var causeNames = [...]string{"unknown", "dns", "refused", "reset", "timeout", "tls", "too_large"}

// String returns the cause's snake_case name, or Cause(n) for a value outside
// the constants.
func (c Cause) String() string {
	if int(c) < len(causeNames) {
		return causeNames[c]
	}
	return "Cause(" + strconv.Itoa(int(c)) + ")"
}

// MarshalText returns the cause's name, and refuses a value outside the
// constants.
func (c Cause) MarshalText() ([]byte, error) {
	if int(c) >= len(causeNames) {
		return nil, fmt.Errorf("httpclient: no cause %d", uint8(c))
	}
	return []byte(causeNames[c]), nil
}

// UnmarshalText reads a name [Cause.MarshalText] writes, and refuses any
// other with [ErrUnknownCause]. The refused text is stored or transmitted
// state this package did not write, so the refusal quotes none of it.
func (c *Cause) UnmarshalText(text []byte) error {
	for i, name := range causeNames {
		if string(text) == name {
			*c = Cause(i)
			return nil
		}
	}
	return ErrUnknownCause
}

// ErrUnknownCause is [Cause.UnmarshalText]'s refusal of text no
// [Cause.MarshalText] writes.
var ErrUnknownCause = errors.New("httpclient: unknown cause")

// CauseOf names the first cause it recognizes in err's chain, trying too large,
// TLS, DNS, refused, reset, then timeout, so a DNS lookup that timed out reads
// CauseDNS. A timeout is any error in the tree that reports one, a *url.Error
// over a wrapped timeout included, or an [AttemptTimeout] mark. It sees
// through [Permanent] and [MarkTransient], and answers CauseUnknown for nil, a
// canceled context and a status error.
func CauseOf(err error) Cause {
	switch {
	case isTooLarge(err):
		return CauseTooLarge
	case isTLSFailure(err), isProxyTLSFailure(err):
		return CauseTLS
	case isDNSFailure(err):
		return CauseDNS
	case isErrno(err, refusedErrnos):
		return CauseRefused
	case isReset(err), isProxyHangUp(err):
		return CauseReset
	case isTimeout(err):
		return CauseTimeout
	}
	return CauseUnknown
}

func isTooLarge(err error) bool {
	if _, ok := errors.AsType[*ResponseTooLargeError](err); ok {
		return true
	}
	_, ok := errors.AsType[*http.MaxBytesError](err)
	return ok
}

// isTLSFailure reports a handshake the peer or the verifier refused. A peer's
// fatal alert is a *net.OpError with Op "remote error" because crypto/tls keeps
// its alert type unexported (crypto/tls/conn.go, readRecordOrCCS).
func isTLSFailure(err error) bool {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return true
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return true
	}
	if errors.Is(err, http.ErrSchemeMismatch) {
		return true
	}
	if inTree(err, remoteAlert) {
		return true
	}
	op, ok := errors.AsType[*net.OpError](err)
	return ok && op.Op == "remote error"
}

// remoteAlert reports the *net.OpError crypto/tls returns for an alert the
// peer sent, wherever it sits in the tree.
func remoteAlert(err error) bool {
	op, ok := err.(*net.OpError)
	return ok && op != nil && op.Op == "remote error"
}

// isProxyTLSFailure reports an https proxy's TLS refusal: a
// *ProxyConnectError whose reason says so anywhere in the tree, or the one
// ProxyConnectErrorOf builds. A raw proxyconnect error's TLS cause under it is
// isTLSFailure's to find.
func isProxyTLSFailure(err error) bool {
	if inTree(err, func(e error) bool {
		pce, ok := e.(*ProxyConnectError)
		return ok && pce != nil && pce.reason == ProxyTLSFailed
	}) {
		return true
	}
	pce, ok := ProxyConnectErrorOf(err)
	return ok && pce.reason == ProxyTLSFailed
}

// isProxyHangUp reports a proxy that closed the connection before the tunnel
// was up, whose bare io.EOF under the *net.OpError reads as an empty body
// elsewhere: a tunnel failure anywhere in the tree over io.EOF, or the one
// ProxyConnectErrorOf builds.
func isProxyHangUp(err error) bool {
	if inTree(err, tunnelHangUp) {
		return true
	}
	pce, ok := ProxyConnectErrorOf(err)
	return ok && pce.reason == ProxyDialFailed && errors.Is(unbox(pce.cause), io.EOF)
}

// tunnelHangUp reads err itself as a tunnel that ended on io.EOF. It asks no
// cause of a SOCKS5 reply, so nested tunnels cost one walk each.
func tunnelHangUp(err error) bool {
	switch e := err.(type) {
	case *ProxyConnectError:
		return e != nil && e.reason == ProxyDialFailed && errors.Is(unbox(e.cause), io.EOF)
	case *net.OpError:
		return e != nil && (e.Op == opProxyConnect || e.Op == opSocksConnect) && errors.Is(e.Err, io.EOF)
	}
	return false
}

func isDNSFailure(err error) bool {
	_, ok := errors.AsType[*net.DNSError](err)
	return ok
}

// isReset reports a connection the peer is no longer on.
func isReset(err error) bool {
	return inTree(err, hangUp) || errors.Is(err, errServerClosed) ||
		isErrno(err, resetErrnos) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}

// isErrno takes its errnos already boxed: boxing a syscall.Errno above 255 on
// each call allocates, and every Winsock code is above 255.
func isErrno(err error, errnos []error) bool {
	return slices.ContainsFunc(errnos, func(e error) bool { return errors.Is(err, e) })
}

// errServerClosed names the bare io.EOF a round trip returns when the server
// closed the connection before its first response byte (net/http
// transport.go, Transport.roundTrip, golang/go#16465), which a chain holding
// io.EOF alone cannot tell from an empty body.
var errServerClosed = fmt.Errorf("server closed the connection before responding: %w", io.EOF)

// hangUp reports net/http's hang-up: the bare io.EOF directly under a
// *url.Error, at any depth of the tree.
func hangUp(err error) bool {
	u, ok := err.(*url.Error)
	return ok && u != nil && u.Err == io.EOF //nolint:errorlint // only the unwrapped value is net/http's hang-up
}

// nameHangUp returns errServerClosed for err, a round trip's error, when it is
// the bare io.EOF, and err otherwise.
func nameHangUp(err error) error {
	if err == io.EOF { //nolint:errorlint // only the unwrapped value is net/http's hang-up
		return errServerClosed
	}
	return err
}

// isTimeout reports whether an error in err's tree timed out by its own
// verdict (timedOut), or carries a timeout errno. A context deadline counts:
// context.DeadlineExceeded is a net.Error whose Timeout reports true.
func isTimeout(err error) bool {
	return inTree(err, timedOut) || isErrno(err, timeoutErrnos)
}

// timedOut is one node's verdict. A wrapper whose Timeout forwards to the
// child the walk visits next answers no; a net.Error answers by its Timeout;
// any other error yes when a Timeout method reports true, else by the
// net.Error its As gives. A reduced error answers what it recorded.
func timedOut(err error) bool {
	switch e := err.(type) {
	case *attemptTimeoutError:
		return true
	case *diagError:
		return e.timedOut
	case *url.Error, *net.OpError, *os.SyscallError, *fs.PathError,
		*permanentError, *transientError, *ProxyConnectError, *stageError, *elapsedError:
		return false
	case net.Error:
		return e.Timeout()
	}
	if t, ok := err.(interface{ Timeout() bool }); ok && t.Timeout() {
		return true
	}
	a, ok := err.(interface{ As(target any) bool })
	if !ok {
		return false
	}
	var behind net.Error
	return a.As(&behind) && behind.Timeout()
}
