package webhook

import (
	"strconv"
	"time"
)

// Outcome says what to do after a send.
type Outcome uint8

// The outcomes. The zero value is no outcome.
const (
	// Accepted means the service answered yes. It is no proof that a person
	// sees the message: some services answer yes to an unknown address.
	Accepted Outcome = iota + 1
	// Again means another try may succeed.
	Again
	// Never means this message will not get through; the next one may.
	Never
)

// String returns "accepted", "again" or "never".
func (o Outcome) String() string {
	switch o {
	case Accepted:
		return "accepted"
	case Again:
		return "again"
	case Never:
		return "never"
	default:
		return "unknown"
	}
}

// SendReason says why a message was not accepted.
type SendReason string

// String returns the reason as a log line shows it, such as "not_found".
func (r SendReason) String() string { return string(r) }

// The reasons. The set only grows.
const (
	ReasonBusy        SendReason = "busy"
	ReasonForbidden   SendReason = "forbidden"
	ReasonNotFound    SendReason = "not_found"
	ReasonRedirected  SendReason = "redirected"
	ReasonRejected    SendReason = "rejected"
	ReasonUnreachable SendReason = "unreachable"
	ReasonCertificate SendReason = "certificate"
	ReasonNotAllowed  SendReason = "not_allowed"
	ReasonProxy       SendReason = "proxy"
	ReasonSetup       SendReason = "setup"
	ReasonCanceled    SendReason = "canceled"
)

// Result is what came of one send.
type Result struct {
	// Err is nil when the message was accepted, else an [*Error].
	Err error
	// Reason is "" when the message was accepted.
	Reason SendReason
	// Host is the server, with its port when it has one.
	Host string
	// Cause says more exactly what Reason sums up, "" when nothing more is known. Of an
	// answer it holds the service's own error code and the fields that it blames, such
	// as "50035, embeds.0.title BASE_TYPE_MAX_LENGTH", and never its sentences. Without
	// an answer it is a fixed sentence, such as "The proxy refused to connect to the
	// server." It holds nothing of a secret or an address, so it is safe to log and to show.
	Cause string
	// After is how long the service asked to wait, 0 when it did not say. It is
	// not capped.
	After time.Duration
	// Status is the answer's status, 0 without an answer.
	Status  int
	Outcome Outcome
	// Unsure is set with Again when the message may have arrived already.
	Unsure bool
}

// Error is why a message was not accepted. It holds no value, no path and nothing the
// service wrote but the codes in Cause, so it is safe to log.
type Error struct {
	Reason SendReason
	Host   string
	// Cause is that of the [Result].
	Cause  string
	Status int
	// why is what httpclient knows of a send without an answer, free of every address.
	why error
}

// Unwrap returns what went wrong with a send that got no answer, nil for one that did. So
// httpclient.CauseWord has its short word for the log, such as "refused", and errors.Is
// answers for a cause of the system. It names no address.
func (e *Error) Unwrap() error { return e.why }

// Error returns the reason, with the status, the server and the cause when there are
// any.
func (e *Error) Error() string {
	s := "webhook: " + string(e.Reason)
	if e.Status != 0 {
		s += " (status " + strconv.Itoa(e.Status) + ")"
	}
	if e.Host != "" {
		s += " at " + e.Host
	}
	if e.Cause != "" {
		s += ": " + e.Cause
	}
	return s
}
