package callgate

import (
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// Kind is what an error from a call says about the service and its
// credential. Which upstream answer means which Kind is the app's classifier
// table; the gate names no status.
type Kind uint8

// The kinds. A success is a nil error, which never reaches Classify.
const (
	// OK is an error that says nothing about the service's health or the
	// credential: a refusal of this request alone, such as a permission
	// the credential lacks or a permanent 4xx. It changes no state.
	OK Kind = iota + 1
	// Refused is the credential refused.
	Refused
	// Limited is the upstream's own rate-limit answer.
	Limited
	// Transient is no answer (an httpclient.Cause other than CauseUnknown)
	// or a retryable status (httpclient.IsRetryableStatus).
	Transient
	// Deferred is the app's own client holding the call and sending nothing.
	Deferred
)

// Answer is the classifier's reading of one error.
type Answer struct {
	// Reset is, for Limited, the end the answer itself states, zero when
	// none.
	Reset time.Time
	// Pool is, for Limited and Deferred, the pool the answer's limit or
	// deferral applies to, empty for the whole service.
	Pool string
	// RetryAfter is, for Limited, the upstream's Retry-After, 0 when none.
	RetryAfter time.Duration
	// Status is the HTTP status, 0 when none.
	Status int
	Kind   Kind
	// Cause is, for Transient, why no answer came.
	Cause httpclient.Cause
	// Attributed is, for Transient, a status the client attributes to the upstream
	// itself, so a write it refused did not run.
	Attributed bool
	// Unsure is the client saying the call may have run whatever its status.
	Unsure bool
	// Scope is, for Limited, how far the hold reaches.
	Scope Scope
}

// Scope is how far a Limited answer's hold reaches.
type Scope uint8

// The scopes.
const (
	// ScopeGate holds this gate alone: the answer's pool, or its whole
	// service.
	ScopeGate Scope = iota
	// ScopeGroup holds every gate of this gate's group (see InGroup),
	// whatever Pool reads. A gate in no group holds its whole service.
	ScopeGroup
)

// Class is who a call is for, which decides its place in the slots and the
// rules that refuse it.
type Class uint8

// The classes.
const (
	// Person is a person's press, search, test or write: first in line,
	// never spaced, and it passes a cooldown and the time cap.
	Person Class = iota + 1
	// Background is a poller, a drainer or a sweep: spaced, stopped at the
	// time cap and refused while the service cools down.
	Background
	// Held is a long poll the upstream holds open: it takes no slot and is
	// still refused by a hold.
	Held
)
