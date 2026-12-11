// Package push is the Web Push surface toast calls, under the same names as
// the webpush module's, so the senders, the subscribe checks and the payload
// budget are written against it while webpush has no tag. Production uses
// the Unwired backend, which refuses every subscription and builds no
// sender; tests use toasttest's FakeSender.
package push

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// MaxPayload is the largest payload Send accepts.
const MaxPayload = 2559

// Config is what a Sender is built from.
type Config struct {
	Proxy   func(*http.Request) (*url.URL, error)
	Key     *ecdsa.PrivateKey // the VAPID signing key, on P-256
	Contact string
}

// Subscription is PushSubscription.toJSON()'s three strings.
type Subscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

// Endpoint is a checked subscription's push host.
type Endpoint struct {
	Host        string
	Declarative bool
}

// Message is one push.
type Message struct {
	Urgency Urgency
	Topic   string
	Payload []byte
	TTL     time.Duration
}

// Urgency is RFC 8030's Urgency header value.
type Urgency string

// The four urgencies of RFC 8030 section 5.3.
const (
	UrgencyVeryLow Urgency = "very-low"
	UrgencyLow     Urgency = "low"
	UrgencyNormal  Urgency = "normal"
	UrgencyHigh    Urgency = "high"
)

// Result is a push host's answer.
type Result struct {
	Host       string
	Status     int
	Outcome    Outcome
	RetryAfter time.Duration
}

// Outcome classes an answer.
type Outcome int

// The answer classes.
const (
	Accepted Outcome = iota + 1
	Gone
	Unauthorized
	TooLarge
	Limited
	Unavailable
	Rejected
)

// Reason names a refusal or a failure with no answer.
type Reason string

// The reasons.
const (
	ReasonEndpoint  Reason = "endpoint_invalid"
	ReasonHost      Reason = "host_not_allowed"
	ReasonKey       Reason = "key_invalid"
	ReasonPayload   Reason = "payload_too_large"
	ReasonTTL       Reason = "ttl_invalid"
	ReasonTopic     Reason = "topic_invalid"
	ReasonUrgency   Reason = "urgency_invalid"
	ReasonTransport Reason = "transport"
	ReasonProxy     Reason = "proxy"
)

// Error is every refusal and every failure with no answer. It has no
// Unwrap: its cause is reached only through Is.
type Error struct {
	cause  *cause
	Host   string
	Reason Reason
}

type cause struct {
	err  error
	name string
}

// NewError answers an Error with a closed cause name and a cause that only
// errors.Is reaches; either may be empty.
func NewError(host string, reason Reason, causeName string, err error) *Error {
	return &Error{Host: host, Reason: reason, cause: &cause{name: causeName, err: err}}
}

func (e *Error) Error() string {
	s := "webpush: " + e.Host + ": " + string(e.Reason)
	if n := e.Cause(); n != "" {
		s += ": " + n
	}
	return s
}

// Cause answers the closed cause name, "" for a refusal.
func (e *Error) Cause() string {
	if e.cause == nil {
		return ""
	}
	return e.cause.name
}

// Is forwards errors.Is to the cause.
func (e *Error) Is(target error) bool {
	return e.cause != nil && e.cause.err != nil && errors.Is(e.cause.err, target)
}

// Format writes Error() for every verb, so %#v reflects no cause.
func (e *Error) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, e.Error()) }

// Sender sends one message to one subscription.
type Sender interface {
	Send(ctx context.Context, sub Subscription, m Message) (Result, error)
	PublicKey() string
}

// Backend builds a Sender and checks a subscription with no network call.
type Backend struct {
	New               func(Config) (Sender, error)
	CheckSubscription func(Subscription) (Endpoint, error)
}

// Unwired is the production backend until the webpush module is wired in:
// both calls answer a ReasonTransport Error with the cause name "unwired".
var Unwired = Backend{
	New: func(Config) (Sender, error) {
		return nil, NewError("", ReasonTransport, "unwired", nil)
	},
	CheckSubscription: func(Subscription) (Endpoint, error) {
		return Endpoint{}, NewError("", ReasonTransport, "unwired", nil)
	},
}
