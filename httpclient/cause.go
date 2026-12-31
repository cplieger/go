package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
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

// CauseOf names the cause one walk of err's tree finds, trying too large, TLS,
// DNS, refused, reset, then timeout, so a DNS lookup that timed out reads
// CauseDNS wherever each sits in the tree. A timeout is any error in the tree
// that reports one, or an [AttemptTimeout] mark. It sees through [Permanent]
// and [MarkTransient], reads an error's As and Is answers for the types and
// values it names, and answers CauseUnknown for nil, a canceled context and a
// status error.
func CauseOf(err error) Cause { return factsOf(err).cause() }

// isTimeout reports whether an error in err's tree timed out.
func isTimeout(err error) bool { return factsOf(err).timedOut() }

// facts is what one walk of an error tree finds, whatever the order of its
// branches (join).
type facts struct {
	hint    answer[time.Duration] // the longest RetryAfterHint wait
	status  answer[statusFact]    // the deciding status (decides)
	limit   answer[time.Duration] // the longest 429 Retry-After
	is      uint64                // bit i: probeSentinels[i] matches, as errors.Is would report
	found   finding
	verdict answer[bool]          // a Transient's IsTransient
	word    answer[string]        // what an error's CauseWord says
	errno   answer[syscall.Errno] // the outermost errno
}

// statusFact is a *StatusError's code and raw Retry-After, kept as values.
type statusFact struct {
	wait time.Duration
	code int
}

// finding is a set of facts a node can state about itself.
type finding uint16

const (
	foundTooLarge finding = 1 << iota
	foundTLS
	foundDNS
	foundReset
	foundTimeout
	foundDeadline    // context.DeadlineExceeded itself, by identity
	foundNetDeadline // a *net.OpError or *net.DNSError that matches the deadline
	foundPermanent
	foundAttempt
	foundRefusal // a status the client would not retry alone, or a proxy's refusal
	foundProxyUp // a proxy failing on its side
	foundCut     // the walk's budget ended before the tree did
	foundUnsent  // the witness saw nothing leave
	foundLeft    // a try before the witness's left
	foundSocket  // a call to a socket file, such as Docker's
)

// answer is a method's answer, and whether one was given.
type answer[T any] struct {
	v  T
	ok bool
}

func (a answer[T]) or(b answer[T]) answer[T] {
	if a.ok {
		return a
	}
	return b
}

// then is f, a value's own facts, over g, what lies below it: a verdict f
// answered stands over g's, as [MarkTransient] overrides the error it wraps.
func (f facts) then(g facts) facts {
	v := f.verdict.or(g.verdict)
	f = f.join(g)
	f.verdict = v
	return f
}

// join is f beside g, so the order of a join's branches decides nothing: a
// finding or a sentinel of either, a false verdict over a true one, the
// longer of two waits, and the status that decides.
func (f facts) join(g facts) facts {
	f.is |= g.is
	f.found |= g.found
	switch {
	case !f.verdict.ok:
		f.verdict = g.verdict
	case g.verdict.ok:
		f.verdict.v = f.verdict.v && g.verdict.v
	}
	f.hint = longest(f.hint, g.hint)
	f.limit = longest(f.limit, g.limit)
	f.status = decides(f.status, g.status)
	f.word, f.errno = f.word.or(g.word), f.errno.or(g.errno) // f is above g, or before it
	return f
}

func longest(a, b answer[time.Duration]) answer[time.Duration] {
	if !a.ok || b.ok && b.v > a.v {
		return b
	}
	return a
}

// decides is the status of a and b that decides a retry: one the client would
// not retry alone, then a 429, then the rest; the lower code among equals, then
// the longer Retry-After.
func decides(a, b answer[statusFact]) answer[statusFact] {
	switch {
	case !a.ok:
		return b
	case !b.ok:
		return a
	}
	ra, rb := statusRank(a.v.code), statusRank(b.v.code)
	if rb > ra || rb == ra && (b.v.code < a.v.code || b.v.code == a.v.code && b.v.wait > a.v.wait) {
		return b
	}
	return a
}

func statusRank(code int) int {
	switch {
	case code == http.StatusTooManyRequests:
		return 1
	case !IsRetryableStatus(code):
		return 2
	}
	return 0
}

func (f facts) has(bits uint64) bool { return f.is&bits != 0 }

// statusCode is the deciding *StatusError's code, 0 for none and for a tree
// not read whole, whose deciding status may lie past the read.
func (f facts) statusCode() int {
	if !f.whole() {
		return 0
	}
	return f.status.v.code
}

// whole reports a tree read to its end: no budget cut, no cycle.
func (f facts) whole() bool { return f.found&foundCut == 0 }

func (f facts) cause() Cause {
	switch {
	case f.found&foundTooLarge != 0:
		return CauseTooLarge
	case f.found&foundTLS != 0, f.has(tlsBits):
		return CauseTLS
	case f.found&foundDNS != 0:
		return CauseDNS
	case f.has(refusedBits):
		return CauseRefused
	case f.found&foundReset != 0, f.has(resetBits):
		return CauseReset
	case f.timedOut():
		return CauseTimeout
	}
	return CauseUnknown
}

func (f facts) timedOut() bool { return f.found&foundTimeout != 0 || f.has(timeoutBits) }

// callerContext reports the caller's own context ended. A cancellation counts
// as errors.Is reports it. A deadline counts only as the sentinel value
// itself, or as a network error that matches it, since net/http's own
// timeouts and a Dialer.Timeout match context.DeadlineExceeded without being
// the caller's (docs/timeouts.md, "How httpclient tells them apart").
func (f facts) callerContext() bool {
	return f.has(canceledBit) || f.has(deadlineBit) && f.found&(foundDeadline|foundNetDeadline) != 0
}

// transient is [IsTransient]'s verdict. A verdict a branch declares false
// wins over a mark or a proxy failing on its side beside it; a mark's own
// verdict stands over the error it wraps, so a declared false under it is no
// longer one.
func (f facts) transient() bool {
	switch {
	case f.found&(foundPermanent|foundRefusal|foundCut) != 0, f.limit.ok:
		return false
	case f.verdict.ok && !f.verdict.v:
		return false
	case f.found&foundAttempt != 0:
		return true
	case f.callerContext():
		return false
	case f.found&foundProxyUp != 0:
		return true
	case f.verdict.ok:
		return f.verdict.v
	}
	// The transient causes are failures of this connection or this attempt; a
	// TLS refusal and an oversized body repeat identically.
	switch f.cause() {
	case CauseDNS, CauseRefused, CauseReset, CauseTimeout:
		return true
	case CauseUnknown:
		return f.has(noRouteBits)
	case CauseTLS, CauseTooLarge:
	}
	return false
}

// probeSentinels are the values a walk asks an error's Is method about: the
// sentinels a reduction keeps, and the errnos [CauseOf] and [IsTransient] read.
var probeSentinels = slices.Concat(keptErrors, refusedErrnos, resetErrnos, timeoutErrnos, noRouteErrnos)

var (
	eofBit      = sentinelBits(io.EOF)
	deadlineBit = sentinelBits(context.DeadlineExceeded)
	canceledBit = sentinelBits(context.Canceled)
	tlsBits     = sentinelBits(http.ErrSchemeMismatch)
	refusedBits = sentinelBits(refusedErrnos...)
	resetBits   = sentinelBits(append([]error{io.ErrUnexpectedEOF, errServerClosed}, resetErrnos...)...)
	timeoutBits = sentinelBits(timeoutErrnos...)
	noRouteBits = sentinelBits(noRouteErrnos...)
)

func sentinelBits(errs ...error) uint64 {
	var bits uint64
	for i, s := range probeSentinels {
		if slices.Contains(errs, s) {
			bits |= 1 << i
		}
	}
	return bits
}

// identityBits are the probe sentinels err is itself.
func identityBits(err error) uint64 {
	var bits uint64
	for i, s := range probeSentinels {
		if err == s { //nolint:errorlint // identity: a node's Is answers are read apart
			bits |= 1 << i
		}
	}
	return bits
}

// scanBudget bounds one read: the slots it charges, one for each place a
// value appears, an As answer's and a nil slot of a join included. A
// reduction reads its input once, so a reduced error's facts cover four times
// the places its text renders.
const scanBudget = 4 * projectBudget

// unwrapped is err's children, nil ones included, and none when Unwrap
// panics: the slice of Unwrap() []error, or the one Unwrap() error returns.
func unwrapped(err error) (many []error, one error) {
	defer func() {
		if recover() != nil {
			many, one = nil, nil
		}
	}()
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return nil, u.Unwrap()
	case interface{ Unwrap() []error }:
		return u.Unwrap(), nil
	}
	return nil, nil
}

// opRemoteError is the Op of a TLS alert the peer sent, the one sign of it, because
// crypto/tls keeps its alert type unexported.
const opRemoteError = "remote error"

// opFacts are a *net.OpError's own facts: a TLS alert the peer sent, and a
// deadline its cause matches.
func opFacts(op, network string, cause facts) facts {
	var f facts
	if strings.HasPrefix(network, "unix") {
		f.found |= foundSocket
	}
	if op == opRemoteError {
		f.found |= foundTLS
	}
	f.found |= deadlineOf(cause)
	return f
}

// deadlineOf is a network error's finding when its cause matches the
// deadline.
func deadlineOf(cause facts) finding {
	if cause.has(deadlineBit) {
		return foundNetDeadline
	}
	return 0
}

func statusFacts(e *StatusError) facts {
	f := facts{
		status:  answer[statusFact]{v: statusFact{code: e.Code, wait: e.RetryAfter()}, ok: true},
		verdict: answer[bool]{v: e.IsTransient(), ok: true},
	}
	switch {
	case e.Code == http.StatusTooManyRequests:
		f.limit = answer[time.Duration]{v: e.RetryAfter(), ok: true}
	case !IsRetryableStatus(e.Code):
		f.found |= foundRefusal
	}
	return f
}

// reasonFacts are a failed tunnel's facts: a refusal, a proxy failing on its
// side, a TLS refusal, or a proxy that hung up, whose bare io.EOF reads as an
// empty body elsewhere.
func reasonFacts(r ProxyConnectReason, cause facts) facts {
	var f facts
	switch r {
	case ProxyAuthRequired, ProxyRefused:
		f.found |= foundRefusal
	case ProxyUnavailable:
		f.found |= foundProxyUp
	case ProxyTLSFailed:
		f.found |= foundTLS
	case ProxyDialFailed:
		if cause.has(eofBit) {
			f.found |= foundReset
		}
	case ProxyLookupFailed:
	}
	return f
}

// asser is an error's As method.
type asser = interface{ As(target any) bool }

// aliasValue asks a's As for a T once, under recover. A panic, a no, or a yes
// that left a pointer or interface target nil is no answer.
func aliasValue[T any](a asser) (T, bool) {
	var v T
	found, ok := asked(func() bool { return a.As(&v) })
	if !found || !ok {
		return v, false
	}
	switch rv := reflect.ValueOf(&v).Elem(); rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		return v, !rv.IsNil()
	}
	return v, true
}

// errServerClosed names the bare io.EOF a round trip returns when the server
// closed the connection before its first response byte (net/http
// transport.go, Transport.roundTrip, golang/go#16465), which a chain holding
// io.EOF alone cannot tell from an empty body.
var errServerClosed = fmt.Errorf("server closed the connection before responding: %w", io.EOF)

// nameHangUp returns errServerClosed for err, a round trip's error, when it is
// the bare io.EOF, and err otherwise.
func nameHangUp(err error) error {
	if err == io.EOF { //nolint:errorlint // only the unwrapped value is net/http's hang-up
		return errServerClosed
	}
	return err
}

// A peer RST gives ECONNRESET on the first write and EPIPE on every later one
// (Go ignores SIGPIPE), so which errno surfaces is a timing accident and both
// count as a reset. ETIMEDOUT needs no entry: its Errno.Timeout reports true.
var (
	refusedErrnos = []error{syscall.ECONNREFUSED}
	resetErrnos   = []error{syscall.ECONNRESET, syscall.EPIPE}
	timeoutErrnos []error
)

// noRouteErrnos are what a call gets while a host or the router before it
// restarts. They are transient and name no cause: they also end a connection
// that stood, in ETIMEDOUT's place (Linux net/ipv4/tcp_timer.c,
// tcp_write_err), and CauseRefused is read as a request that never left.
var noRouteErrnos = []error{syscall.EHOSTUNREACH, syscall.ENETUNREACH}

// CauseWord is one short word for why a call failed, such as "refused", and "" where nothing
// is known or the call was stopped. It stands in a log line beside a sentence for a person, and
// has the form that slogx.Options.Cause takes, so that an app sets it once.
//
// It is the name of [CauseOf]'s answer, or a word for what the system or a proxy said, such as
// "not_permitted" or "proxy_auth_required". An error in the tree that has a method
// CauseWord() string says its own word, the outermost first, as those of ssrf do. It has at
// most 40 lower case letters, digits and underscores, or it is no answer. Let it be one of a
// fixed set of your own, never a code that the other side sent. The word decides nothing about
// a second try.
func CauseWord(err error) string {
	if err == nil {
		return ""
	}
	c := newCapture(false)
	c.words = true
	f := c.read(err).f
	cause := f.cause()
	switch {
	case f.word.ok:
		return f.word.v
	case cause != CauseUnknown:
		return cause.String()
	case f.has(canceledBit):
		return ""
	}
	if tunnel, _ := ProxyConnectErrorOf(err); tunnel != nil {
		return tunnel.ProxyConnectReason().String()
	}
	return systemWord(f)
}

// isWord reports whether s has the form of a word for the log.
func isWord(s string) bool {
	if s == "" || len(s) > 40 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	return strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}
