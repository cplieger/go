package httpclient

import (
	"context"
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
	"reflect"
	"slices"
	"strconv"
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
func CauseOf(err error) Cause { return scanOf(err).cause() }

// isTimeout reports whether an error in err's tree timed out.
func isTimeout(err error) bool { return scanOf(err).timedOut() }

// facts is what one walk of an error tree finds, whatever the order of its
// branches (join).
type facts struct {
	hint    answer[time.Duration] // the longest RetryAfterHint wait
	status  answer[statusFact]    // the deciding status (decides)
	limit   answer[time.Duration] // the longest 429 Retry-After
	is      uint64                // bit i: probeSentinels[i] matches, as errors.Is would report
	found   finding
	verdict answer[bool] // a Transient's IsTransient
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

// statusCode is the deciding *StatusError's code, 0 for none.
func (f facts) statusCode() int {
	return f.status.v.code
}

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

// transient is [IsTransient]'s verdict.
func (f facts) transient() bool {
	switch {
	case f.found&(foundPermanent|foundRefusal|foundCut) != 0, f.limit.ok:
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
	case CauseUnknown, CauseTLS, CauseTooLarge:
	}
	return false
}

// probeSentinels are the values a walk asks an error's Is method about: the
// sentinels a reduction keeps, and the errnos [CauseOf] names.
var probeSentinels = slices.Concat(keptErrors, refusedErrnos, resetErrnos, timeoutErrnos)

var (
	eofBit      = sentinelBits(io.EOF)
	deadlineBit = sentinelBits(context.DeadlineExceeded)
	canceledBit = sentinelBits(context.Canceled)
	tlsBits     = sentinelBits(http.ErrSchemeMismatch)
	refusedBits = sentinelBits(refusedErrnos...)
	resetBits   = sentinelBits(append([]error{io.ErrUnexpectedEOF, errServerClosed}, resetErrnos...)...)
	timeoutBits = sentinelBits(timeoutErrnos...)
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

// scanBudget bounds one walk: the edges it reads, an edge to a value already
// read included. A reduction reads its input with one walk, so a reduced
// error's facts cover four times the nodes its text renders.
const scanBudget = 4 * projectBudget

// walker walks an error tree once. It reads each comparable value once,
// remembering what it found for every later edge to the same value, and asks
// each method of a value it does not know under recover.
type walker struct {
	memo seen[node]
	left int
}

// seen is a table of values by identity, its first memoInline entries kept
// inline, so a walk of a small tree allocates nothing.
type seen[T any] struct {
	inline [memoInline]seenEntry[T]
	more   []seenEntry[T]
	n      int
}

type seenEntry[T any] struct {
	v error
	t T
}

func (s *seen[T]) at(i int) *seenEntry[T] {
	if i < memoInline {
		return &s.inline[i]
	}
	return &s.more[i-memoInline]
}

// find returns the index of err, -1 when absent.
func (s *seen[T]) find(err error) int {
	for i := range s.n {
		if sameValue(s.at(i).v, err) {
			return i
		}
	}
	return -1
}

func (s *seen[T]) add(err error) int {
	if s.n < memoInline {
		s.inline[s.n] = seenEntry[T]{v: err}
	} else {
		s.more = append(s.more, seenEntry[T]{v: err})
	}
	s.n++
	return s.n - 1
}

// node is what the walk read of one value: the facts of its tree; for a
// tunnel failure's *net.OpError, its reason apart from those facts; and for
// a value from outside this package, its own net.Error and Is answers and its
// children, which a reduction keeps.
type node struct {
	one    error
	many   []error
	f      facts
	net    answer[bool]
	reason answer[ProxyConnectReason]
	is     uint64
}

// facts are the node's facts with its tunnel reason applied.
func (n *node) facts() facts {
	if !n.reason.ok {
		return n.f
	}
	return n.f.then(reasonFacts(n.reason.v, n.f))
}

func scanOf(err error) facts {
	if err == nil {
		return facts{}
	}
	s := walker{left: scanBudget}
	return s.visit(err)
}

// memoInline is how many values a walk remembers before its table moves to
// the heap; most error trees are smaller, so a walk allocates nothing.
const memoInline = 16

func (s *walker) visit(err error) facts {
	n := s.read(err)
	return n.facts()
}

// read reads err as one edge of the walk.
func (s *walker) read(err error) node {
	if err == nil {
		return node{}
	}
	if s.left == 0 {
		return node{f: facts{found: foundCut}}
	}
	s.left--
	return s.lookup(err)
}

// recall is what the walk read of err, read now as a charged edge if it has
// not been: the reduction asks it for each value it rebuilds.
func (s *walker) recall(err error) node {
	if reflect.TypeOf(err).Comparable() {
		if i := s.memo.find(err); i >= 0 {
			return s.memo.at(i).t
		}
	}
	return s.read(err)
}

// lookup returns what the walk read of err, reading it now if it has not.
// An edge back to a value still being read, a cycle, reads nothing.
func (s *walker) lookup(err error) node {
	if !reflect.TypeOf(err).Comparable() {
		return s.classify(err)
	}
	if i := s.memo.find(err); i >= 0 {
		return s.memo.at(i).t
	}
	i := s.memo.add(err)
	n := s.classify(err)
	s.memo.at(i).t = n
	return n
}

// classify reads one value: by its type when this package knows it, else by
// asking it (foreign).
func (s *walker) classify(err error) node {
	f := facts{is: identityBits(err)}
	if err == context.DeadlineExceeded { //nolint:errorlint // identity is the whole point
		f.found |= foundDeadline
	}
	switch err.(type) {
	case *diagError, *url.Error, *net.OpError, *net.DNSError, *os.SyscallError, *fs.PathError,
		*tls.CertificateVerificationError, *http.MaxBytesError, *ResponseTooLargeError, *StatusError,
		*ProxyConnectError, *permanentError, *transientError, *attemptTimeoutError, *stageError,
		*elapsedError, *retryAfterError, *ProxyError, *caFileError, *RedirectRefusedError:
		if reflect.ValueOf(err).IsNil() {
			return node{f: f}
		}
	}
	if n, ok := s.standard(err, f); ok {
		return n
	}
	if n, ok := s.ours(err, f); ok {
		return n
	}
	return s.foreign(err, f)
}

// standard reads the standard library's errors a classifier names.
func (s *walker) standard(err error, f facts) (node, bool) {
	switch e := err.(type) {
	case *url.Error:
		if e.Err == io.EOF { //nolint:errorlint // only the unwrapped value is net/http's hang-up
			f.found |= foundReset
		}
		return node{f: f.then(s.visit(e.Err))}, true
	case *net.OpError:
		reason, cause := s.op(e)
		return node{f: f.then(opFacts(e, cause)).then(cause), reason: reason}, true
	case *net.DNSError:
		f.found |= foundDNS
		if e.IsTimeout {
			f.found |= foundTimeout
		}
		cause := s.visit(e.UnwrapErr)
		f.found |= deadlineOf(cause)
		return node{f: f.then(cause)}, true
	case syscall.Errno:
		if e.Timeout() {
			f.found |= foundTimeout
		}
		return node{f: f}, true
	case *tls.CertificateVerificationError, x509.UnknownAuthorityError, x509.HostnameError,
		x509.CertificateInvalidError, tls.RecordHeaderError:
		f.found |= foundTLS
	case *http.MaxBytesError:
		f.found |= foundTooLarge
	case *os.SyscallError, *fs.PathError:
	default:
		return node{}, false
	}
	return s.children(err, f), true
}

// ours reads this package's errors and marks.
func (s *walker) ours(err error, f facts) (node, bool) {
	switch e := err.(type) {
	case *diagError:
		return node{f: e.facts}, true
	case *StatusError:
		return node{f: f.then(statusFacts(e))}, true
	case *ProxyConnectError:
		cause := s.proxyCause(e)
		return node{f: f.then(reasonFacts(e.reason, cause)).then(cause)}, true
	case *ResponseTooLargeError:
		f.found |= foundTooLarge
	case *permanentError:
		f.found |= foundPermanent
	case *transientError:
		f.verdict = answer[bool]{v: true, ok: true}
	case *attemptTimeoutError:
		f.found |= foundAttempt | foundTimeout
		f.verdict = answer[bool]{v: true, ok: true}
	case *retryAfterError:
		f.hint = answer[time.Duration]{v: e.RetryAfterHint(), ok: true}
	case *stageError, *elapsedError, *ProxyError, *caFileError, *RedirectRefusedError:
	default:
		return node{}, false
	}
	return s.children(err, f), true
}

// children reads err's children below f, charging every slot, a nil one
// included, and keeps the ones it read.
func (s *walker) children(err error, f facts) node {
	many, one := unwrapped(err)
	if one != nil {
		return node{f: f.then(s.visit(one)), one: one}
	}
	var below facts
	for i, k := range many {
		if s.left == 0 {
			below.found |= foundCut
			return node{f: f.then(below), many: many[:i]}
		}
		if k == nil {
			s.left--
			continue
		}
		below = below.join(s.visit(k))
	}
	return node{f: f.then(below), many: many}
}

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

// op reads a *net.OpError's cause and, for a tunnel's, its reason from the
// cause's facts; a SOCKS5 reply's words only when the walk reaches them.
func (s *walker) op(e *net.OpError) (answer[ProxyConnectReason], facts) {
	words := ""
	if e.Op == opSocksConnect && s.left > 0 {
		words = socksText(e.Err)
	}
	cause := s.visit(e.Err)
	reason, ok := tunnelReason(e.Op, cause, words)
	return answer[ProxyConnectReason]{v: reason, ok: ok}, cause
}

// opFacts are a *net.OpError's own facts: a TLS alert the peer sent, the Op
// "remote error" because crypto/tls keeps its alert type unexported, and a
// deadline its cause matches.
func opFacts(e *net.OpError, cause facts) facts {
	var f facts
	if e.Op == "remote error" {
		f.found |= foundTLS
	}
	f.found |= deadlineOf(cause)
	return f
}

// proxyCause reads a *ProxyConnectError's cause: of a tunnel's own
// *net.OpError, only what its cause says, since the stored reason owns the
// tunnel.
func (s *walker) proxyCause(e *ProxyConnectError) facts {
	cause := unbox(e.cause)
	if op, ok := cause.(*net.OpError); ok && op != nil && (op.Op == opProxyConnect || op.Op == opSocksConnect) {
		if s.left == 0 {
			return facts{found: foundCut}
		}
		s.left--
		return s.lookup(op).f
	}
	return s.visit(cause)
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

// foreign asks a value from outside this package what each classifier reads,
// once per question, under recover: Timeout as a net.Error (a Timeout method
// that reports true counts too), IsTransient, RetryAfterHint, Is for each
// probe sentinel, and As for each type a classifier names, whose answer is
// judged only for that type's question. Then its children. Only the value's
// own IsTransient stands over its tree: a verdict As hands out can come from a
// descendant, and over its children it would erase a sibling's refusal.
func (s *walker) foreign(err error, f facts) node {
	var n node
	switch t := err.(type) {
	case net.Error:
		v, answered := asked(t.Timeout)
		n.net = answer[bool]{v: v, ok: answered}
		if v {
			f.found |= foundTimeout
		}
	case interface{ Timeout() bool }:
		if v, _ := asked(t.Timeout); v {
			f.found |= foundTimeout
		}
	}
	if t, ok := err.(Transient); ok {
		v, answered := asked(t.IsTransient)
		f.verdict = answer[bool]{v: v, ok: answered}
	}
	if h, ok := err.(RetryAfterHint); ok {
		var wait time.Duration
		_, answered := asked(func() bool { wait = h.RetryAfterHint(); return true })
		f.hint = answer[time.Duration]{v: wait, ok: answered}
	}
	if i, ok := err.(interface{ Is(target error) bool }); ok {
		for b, target := range probeSentinels {
			if v, _ := asked(func() bool { return i.Is(target) }); v {
				n.is |= 1 << b
			}
		}
		f.is |= n.is
	}
	own := facts{verdict: f.verdict}
	f.verdict = answer[bool]{}
	var handed facts
	if a, ok := err.(asser); ok {
		handed, n.net = s.aliases(a, n.net, f.hint.ok)
	}
	kids := s.children(err, f)
	n.f, n.one, n.many = own.then(kids.f.join(handed)), kids.one, kids.many
	return n
}

// aliases asks a's As for each type a classifier names, judging each answer
// only for that type's question. own is the value's own net.Error answer and
// ownHint whether its own RetryAfterHint answered: errors.As finds the value
// itself first, so an As answer replaces neither.
func (s *walker) aliases(a asser, own answer[bool], ownHint bool) (facts, answer[bool]) {
	f := s.typeAliases(a)
	// The value an interface target gets is read as an edge of the walk, so a
	// value its Unwrap also reaches is asked once and the budget bounds a chain
	// of them.
	if t, ok := aliasValue[Transient](a); ok {
		f.verdict = s.read(t).f.verdict
	}
	if !ownHint {
		if h, ok := aliasValue[RetryAfterHint](a); ok {
			f.hint = s.read(h).f.hint
		}
	}
	if ne, ok := aliasValue[net.Error](a); ok && !own.ok {
		t := s.read(ne).net
		if !t.ok {
			// A value this package reads by type answers by its own method.
			t.v, t.ok = asked(ne.Timeout)
		}
		if t.v {
			f.found |= foundTimeout
		}
		own = t
	}
	return f, own
}

// asser is an error's As method.
type asser = interface{ As(target any) bool }

// aliasFindings are the concrete types whose As answer is a finding by
// itself; a finding already made is not asked again.
var aliasFindings = []struct {
	probe func(asser) bool
	found finding
}{
	{alias[*ResponseTooLargeError], foundTooLarge},
	{alias[*http.MaxBytesError], foundTooLarge},
	{alias[*tls.CertificateVerificationError], foundTLS},
	{alias[x509.UnknownAuthorityError], foundTLS},
	{alias[x509.HostnameError], foundTLS},
	{alias[x509.CertificateInvalidError], foundTLS},
	{alias[tls.RecordHeaderError], foundTLS},
	{alias[*permanentError], foundPermanent},
	{alias[*attemptTimeoutError], foundAttempt | foundTimeout},
}

// typeAliases asks a's As for each concrete type a classifier names.
func (s *walker) typeAliases(a asser) facts {
	var f facts
	for _, p := range aliasFindings {
		if f.found&p.found != p.found && p.probe(a) {
			f.found |= p.found
		}
	}
	if op, ok := aliasValue[*net.OpError](a); ok {
		reason, cause := s.op(op)
		f = f.then(opFacts(op, cause))
		if reason.ok {
			f = f.then(reasonFacts(reason.v, cause))
		}
	}
	if dns, ok := aliasValue[*net.DNSError](a); ok {
		f.found |= foundDNS | deadlineOf(s.visit(dns.UnwrapErr))
	}
	if u, ok := aliasValue[*url.Error](a); ok && u.Err == io.EOF { //nolint:errorlint // only the unwrapped value is net/http's hang-up
		f.found |= foundReset
	}
	if se, ok := aliasValue[*StatusError](a); ok {
		g := statusFacts(se)
		g.verdict = answer[bool]{}
		f = f.then(g)
	}
	if pce, ok := aliasValue[*ProxyConnectError](a); ok {
		f = f.then(reasonFacts(pce.reason, s.proxyCause(pce)))
	}
	return f
}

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

func alias[T any](a asser) bool {
	_, ok := aliasValue[T](a)
	return ok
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
