package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Cause names what went wrong below HTTP. As text, in JSON too, it is its name.
type Cause uint8

// What [CauseOf] answers.
const (
	CauseUnknown  Cause = iota // nil, a status, a canceled context, or nothing known
	CauseDNS                   // the host name did not resolve
	CauseRefused               // nothing took the connection: refused, or no way to the host
	CauseReset                 // the connection broke before the answer was whole
	CauseTimeout               // some time limit ended
	CauseTLS                   // the TLS handshake failed: a certificate, an alert, or no TLS at all
	CauseTooLarge              // the body went over its limit
)

var causeNames = [...]string{"unknown", "dns", "refused", "reset", "timeout", "tls", "too_large"}

// String returns the name, such as "refused".
func (c Cause) String() string {
	if int(c) < len(causeNames) {
		return causeNames[c]
	}
	return "Cause(" + strconv.Itoa(int(c)) + ")"
}

// MarshalText returns the name.
func (c Cause) MarshalText() ([]byte, error) {
	if int(c) >= len(causeNames) {
		return nil, fmt.Errorf("httpclient: no cause %d", uint8(c))
	}
	return []byte(causeNames[c]), nil
}

// UnmarshalText reads a name back.
func (c *Cause) UnmarshalText(text []byte) error {
	i := slices.Index(causeNames[:], string(text))
	if i < 0 {
		return errors.New("httpclient: unknown cause")
	}
	*c = Cause(i) //nolint:gosec // G115: i is an index of causeNames
	return nil
}

// CauseOf names what went wrong. When an error holds several causes, the first
// of these counts: too large, TLS, DNS, refused, reset, timeout.
func CauseOf(err error) Cause {
	cause, _ := diagnose(err)
	return cause
}

// diagnose names the cause of err and says it in words that hold nothing of the
// address and nothing a server sent, "" when there is nothing to say.
func diagnose(err error) (cause Cause, words string) {
	all := tree(err)
	if all == nil {
		return CauseUnknown, ""
	}
	if has[*ResponseTooLargeError](err) || has[*http.MaxBytesError](err) {
		return CauseTooLarge, tooLarge
	}
	if words := tlsWords(err, all); words != "" {
		return CauseTLS, words
	}
	if has[*net.DNSError](err) {
		return CauseDNS, "the host name did not resolve"
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return causeOfErrno[errno], errno.Error()
	}
	switch {
	case slices.ContainsFunc(all, hungUp):
		return CauseReset, "the server closed the connection before it answered"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return CauseReset, io.ErrUnexpectedEOF.Error()
	case has[http2StreamError](err), slices.ContainsFunc(all, lostHTTP2):
		return CauseReset, "the server ended the HTTP/2 stream or connection"
	case isTimeout(err):
		return CauseTimeout, "timed out"
	case errors.Is(err, context.Canceled):
		return CauseUnknown, context.Canceled.Error()
	}
	return CauseUnknown, ""
}

// causeOfErrno has the errnos that name a cause. A host that is off, or whose
// router is, answers "no route to host".
var causeOfErrno = map[syscall.Errno]Cause{
	syscall.ECONNREFUSED: CauseRefused,
	syscall.EHOSTUNREACH: CauseRefused,
	syscall.ENETUNREACH:  CauseRefused,
	syscall.ECONNRESET:   CauseReset,
	syscall.EPIPE:        CauseReset, // the second write after a reset
	syscall.ECONNABORTED: CauseReset,
	syscall.ETIMEDOUT:    CauseTimeout,
}

func tlsWords(err error, all []error) string {
	record, badRecord := errors.AsType[tls.RecordHeaderError](err)
	switch {
	case has[x509.HostnameError](err):
		return "tls: certificate is not valid for the host"
	case has[x509.UnknownAuthorityError](err):
		return "tls: certificate signed by unknown authority"
	case has[x509.CertificateInvalidError](err), has[*tls.CertificateVerificationError](err):
		return "tls: certificate is not valid"
	case errors.Is(err, http.ErrSchemeMismatch), badRecord && string(record.RecordHeader[:]) == "HTTP/":
		return http.ErrSchemeMismatch.Error()
	case badRecord:
		return "tls: the answer is not TLS"
	case slices.ContainsFunc(all, tlsAlert):
		return "tls: the server refused the handshake"
	}
	return ""
}

// tlsAlert reports an alert the server sent, which crypto/tls has no exported
// type for.
func tlsAlert(err error) bool {
	op, ok := err.(*net.OpError)
	return ok && op.Op == "remote error"
}

// errHungUp is what the retrying transport makes of the bare io.EOF that
// net/http returns when the server closes the connection in place of an answer.
var errHungUp = fmt.Errorf("the server closed the connection: %w", io.EOF)

// hungUp reports that hang-up: io.EOF held by the error of a request or of a
// proxy's connection. By itself io.EOF is an empty body.
func hungUp(err error) bool {
	switch e := err.(type) {
	case *url.Error:
		return e.Err == io.EOF
	case *net.OpError:
		return e.Err == io.EOF
	}
	return err == errHungUp
}

// http2StreamError takes net/http's error for a stream the server reset, whose
// As method copies it into any struct with these fields.
type http2StreamError struct { //nolint:govet // As wants the fields in this order
	StreamID uint32
	Code     uint32
	Cause    error
}

func (http2StreamError) Error() string { return "http2: stream error" }

// lostHTTP2 reports an HTTP/2 connection that ended under a request, because its
// server went silent or away. net/http has only these words for it.
func lostHTTP2(err error) bool {
	switch err.(type) {
	case interface{ Unwrap() error }, interface{ Unwrap() []error }:
		return false // the words are looked for in what it holds
	}
	text := err.Error()
	return text == "http2: client connection lost" || strings.HasPrefix(text, "http2: server sent GOAWAY")
}

// isTimeout asks every error, since a *url.Error answers for the one it holds.
func isTimeout(err error) bool {
	all := tree(err)
	return slices.ContainsFunc(all, func(e error) bool {
		t, ok := e.(interface{ Timeout() bool })
		return ok && t.Timeout()
	}) || all != nil && errors.Is(err, context.DeadlineExceeded)
}

// IsTransient reports whether err is worth another try. The first rule that fits
// decides:
//
//   - never after [Permanent], a canceled context, a status that repeats itself
//     or is a 429, or a proxy that refuses, whatever is around them;
//   - what the outermost [Transient] says when it says no, or that of one part
//     of an errors.Join;
//   - yes for the end of one attempt, no for the end of the caller's time;
//   - yes for a proxy that failed on its side, a [Transient] that says yes, and
//     the causes DNS, refused, reset and timeout.
//
// The net package has one error for every time limit, so by err alone a
// connection that took too long may have been ended by the caller, and is no. The
// retry loops know that their caller still waits, and repeat it.
func IsTransient(err error) bool { return transient(err, false) }

// transient is IsTransient; live means the caller's context has not ended.
func transient(err error, live bool) bool {
	all := tree(err)
	if all == nil || errors.Is(err, context.Canceled) || slices.ContainsFunc(all, refuses) {
		return false
	}
	verdict, judged := verdictOf(err)
	if judged && !verdict {
		return false
	}
	if IsAttemptTimeout(err) {
		return true
	}
	callerEnded := func(e error) bool {
		if e == context.DeadlineExceeded {
			return true
		}
		switch e.(type) {
		case *net.OpError, *net.DNSError:
			return !live && errors.Is(e, context.DeadlineExceeded)
		}
		return false
	}
	if slices.ContainsFunc(all, callerEnded) {
		return false
	}
	if proxy, ok := ProxyConnectErrorOf(err); judged || ok && proxy.reason == ProxyUnavailable {
		return true
	}
	switch CauseOf(err) {
	case CauseDNS, CauseRefused, CauseReset, CauseTimeout:
		return true
	}
	return false
}

// verdictOf asks the outermost Transient in err, or in each part of a join, where
// one no counts more than any yes. judged reports that there was one.
func verdictOf(err error) (transient, judged bool) {
	switch e := err.(type) {
	case Transient:
		return e.IsTransient(), true
	case *safeError:
		return verdictOf(e.err)
	case interface{ Unwrap() error }:
		return verdictOf(e.Unwrap())
	case interface{ Unwrap() []error }:
		transient = true
		for _, part := range e.Unwrap() {
			if yes, said := verdictOf(part); said {
				transient, judged = transient && yes, true
			}
		}
	}
	return transient && judged, judged
}

// refuses reports an error that no other error around it makes worth another try.
func refuses(err error) bool {
	switch e := err.(type) {
	case *permanentError:
		return true
	case *StatusError:
		return !e.IsTransient()
	case *ProxyConnectError, *net.OpError:
		proxy, ok := ProxyConnectErrorOf(e)
		return ok && (proxy.reason == ProxyAuthRequired || proxy.reason == ProxyRefused)
	}
	return false
}

// maxTree is how many errors one error may hold.
const maxTree = 1000

// tree lists err and every error in it, in the order of errors.Is, and nil for no
// error or one that must not be looked into: it has more than maxTree errors,
// most likely because it contains itself, and errors.Is would never return from
// it, or there is a nil pointer in it, returned by mistake, and errors.Is would
// crash. Ask tree before errors.Is and errors.As.
func tree(err error) []error {
	var all []error
	var add func(error) bool
	add = func(err error) bool {
		if err == nil {
			return true
		}
		if v := reflect.ValueOf(err); len(all) == maxTree || v.Kind() == reflect.Pointer && v.IsNil() {
			return false
		}
		all = append(all, err)
		switch e := err.(type) {
		case *safeError:
			return add(e.err)
		case interface{ Unwrap() error }:
			return add(e.Unwrap())
		case interface{ Unwrap() []error }:
			return !slices.ContainsFunc(e.Unwrap(), func(err error) bool { return !add(err) })
		}
		return true
	}
	if !add(err) {
		return nil
	}
	return all
}

// has reports whether err holds a T.
func has[T error](err error) bool {
	if tree(err) == nil {
		return false
	}
	_, ok := errors.AsType[T](err)
	return ok
}
