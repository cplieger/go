package webpush

import (
	"errors"
	"fmt"
	"io"
)

// Error is every refusal and every failure with no answer. Its text names
// the push host, the Reason and, for a failure, a closed cause name; it
// never carries the endpoint, a key or the peer's bytes. The cause itself
// is reachable only through errors.Is: Error has no Unwrap, so errors.As
// finds nothing behind it.
type Error struct {
	c *cause
	// Host is the push host, or "" when the endpoint failed a check before
	// the host-list check passed.
	Host   string
	Reason Reason
}

// cause sits behind a pointer so neither %#v nor a dereferenced Error value
// reflects the wrapped error: net/http returns http2.GoAwayError by value,
// with the peer's debug data in an exported field. fmt follows one pointer for
// a verb it does not know, such as %s on a copy, so err stands behind another.
type cause struct {
	err  *error
	name string
}

// Reason classifies an Error.
type Reason string

// The reasons an Error carries. ReasonTransport and ReasonProxy follow a
// send that got no answer; every other reason refuses the message before
// anything is sent.
const (
	ReasonEndpoint  Reason = "endpoint_invalid"  // scheme, port, userinfo, fragment, length, host form
	ReasonHost      Reason = "host_not_allowed"  // off the push-host list
	ReasonKey       Reason = "key_invalid"       // p256dh or auth
	ReasonPayload   Reason = "payload_too_large" // over MaxPayload
	ReasonTTL       Reason = "ttl_invalid"       // under 1 s
	ReasonTopic     Reason = "topic_invalid"
	ReasonUrgency   Reason = "urgency_invalid"
	ReasonTransport Reason = "transport" // connect, TLS, timeout, a proxy's network failure
	ReasonProxy     Reason = "proxy"     // the proxy setting is unusable
)

func newError(host string, r Reason, err error, name string) *Error {
	return &Error{Host: host, Reason: r, c: &cause{err: new(err), name: name}}
}

func refusal(host string, r Reason) *Error { return &Error{Host: host, Reason: r} }

// Error renders "webpush: <host>: <reason>[: <cause name>]", without the
// host segment when Host is "".
func (e *Error) Error() string {
	s := "webpush: "
	if e.Host != "" {
		s += e.Host + ": "
	}
	s += string(e.Reason)
	if name := e.Cause(); name != "" {
		s += ": " + name
	}
	return s
}

// Cause is the closed name of the failure behind a ReasonTransport or
// ReasonProxy error (an ssrf refusal kind or proxy reason, or an
// httpclient cause such as "reset" or "timeout"), and "" for a refusal.
func (e *Error) Cause() string {
	if e.c == nil {
		return ""
	}
	return e.c.name
}

// Is forwards errors.Is to the cause, so errors.Is(err,
// context.DeadlineExceeded) and context.Canceled still match.
func (e *Error) Is(target error) bool {
	return e.c != nil && errors.Is(*e.c.err, target)
}

// Format writes Error() for every verb, %#v included.
func (e *Error) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, e.Error())
}
