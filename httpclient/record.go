package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"syscall"
	"time"
)

// One read of an error tree answers every question httpclient asks of it:
// the retry verdict, [IsTransient], [CauseOf], [LogSafeError],
// [ProxyConnectErrorOf], the observer and the log line. The read samples each
// value once (a pointer once per read, any other value at each place it
// appears), asks each of its methods once per question under recover, and
// folds what it found up the tree. A door that needs more than the facts keeps
// the read as a record, and every view of the error is built from it.

// kind is how the read treats a value.
type kind uint8

const (
	kForeign   kind = iota // a value httpclient asks: from outside, or a standard sentinel
	kNil                   // a nil pointer of a type below
	kURL                   // *url.Error
	kOp                    // *net.OpError
	kDNS                   // *net.DNSError
	kErrno                 // syscall.Errno
	kTLS                   // a certificate or TLS record failure
	kMaxBytes              // *http.MaxBytesError
	kSyscall               // *os.SyscallError
	kPath                  // *fs.PathError
	kView                  // *diagError, read from its record and never sampled
	kStatus                // *StatusError
	kPCE                   // *ProxyConnectError
	kTooLarge              // *ResponseTooLargeError
	kPermanent             // Permanent's mark
	kMark                  // MarkTransient's mark
	kAttempt               // AttemptTimeout's mark
	kSend                  // the witness's mark
	kExhausted             // GetBytes's error once its retries ran out
	kStage                 // *stageError
	kElapsed               // *elapsedError
	kRedirect              // *RedirectRefusedError
	kProxy                 // *ProxyError
	kCAFile                // *caFileError
)

// kinds are the types the read knows; every other value is foreign.
var kinds = map[reflect.Type]kind{
	reflect.TypeFor[*url.Error]():                        kURL,
	reflect.TypeFor[*net.OpError]():                      kOp,
	reflect.TypeFor[*net.DNSError]():                     kDNS,
	reflect.TypeFor[syscall.Errno]():                     kErrno,
	reflect.TypeFor[*tls.CertificateVerificationError](): kTLS,
	reflect.TypeFor[x509.UnknownAuthorityError]():        kTLS,
	reflect.TypeFor[x509.HostnameError]():                kTLS,
	reflect.TypeFor[x509.CertificateInvalidError]():      kTLS,
	reflect.TypeFor[tls.RecordHeaderError]():             kTLS,
	reflect.TypeFor[*http.MaxBytesError]():               kMaxBytes,
	reflect.TypeFor[*os.SyscallError]():                  kSyscall,
	reflect.TypeFor[*fs.PathError]():                     kPath,
	reflect.TypeFor[*diagError]():                        kView,
	reflect.TypeFor[*StatusError]():                      kStatus,
	reflect.TypeFor[*ProxyConnectError]():                kPCE,
	reflect.TypeFor[*ResponseTooLargeError]():            kTooLarge,
	reflect.TypeFor[*permanentError]():                   kPermanent,
	reflect.TypeFor[*transientError]():                   kMark,
	reflect.TypeFor[*attemptTimeoutError]():              kAttempt,
	reflect.TypeFor[*sendError]():                        kSend,
	reflect.TypeFor[*exhaustedError]():                   kExhausted,
	reflect.TypeFor[*hintedExhaustedError]():             kExhausted,
	reflect.TypeFor[*stageError]():                       kStage,
	reflect.TypeFor[*elapsedError]():                     kElapsed,
	reflect.TypeFor[*RedirectRefusedError]():             kRedirect,
	reflect.TypeFor[*ProxyError]():                       kProxy,
	reflect.TypeFor[*caFileError]():                      kCAFile,
}

func kindOf(err error) kind {
	t := reflect.TypeOf(err)
	k, ok := kinds[t]
	switch {
	case !ok:
		return kForeign
	case t.Kind() == reflect.Pointer && reflect.ValueOf(err).IsNil():
		return kNil
	}
	return k
}

// target is a type an As method is asked for.
type target uint8

const (
	tTooLarge target = iota
	tMaxBytes
	tCertificate
	tAuthority
	tHostname
	tInvalid
	tRecordHeader
	tPermanent
	tAttempt
	tDNS
	tOp
	tURL
	tStatus
	tPCE
	tTransient
	tHint
	tNetError
	nTargets
)

// asFor asks a's As for each target once, under recover; nil is no answer.
var asFor = [nTargets]func(asser) error{
	tTooLarge:     asError[*ResponseTooLargeError],
	tMaxBytes:     asError[*http.MaxBytesError],
	tCertificate:  asError[*tls.CertificateVerificationError],
	tAuthority:    asError[x509.UnknownAuthorityError],
	tHostname:     asError[x509.HostnameError],
	tInvalid:      asError[x509.CertificateInvalidError],
	tRecordHeader: asError[tls.RecordHeaderError],
	tPermanent:    asError[*permanentError],
	tAttempt:      asError[*attemptTimeoutError],
	tDNS:          asError[*net.DNSError],
	tOp:           asError[*net.OpError],
	tURL:          asError[*url.Error],
	tStatus:       asError[*StatusError],
	tPCE:          asError[*ProxyConnectError],
	tTransient:    asError[Transient],
	tHint:         asError[RetryAfterHint],
	tNetError:     asError[net.Error],
}

// targetFinding is what an As answer for a concrete target the read only
// names adds by itself.
var targetFinding = [nTargets]finding{
	tTooLarge:     foundTooLarge,
	tMaxBytes:     foundTooLarge,
	tCertificate:  foundTLS,
	tAuthority:    foundTLS,
	tHostname:     foundTLS,
	tInvalid:      foundTLS,
	tRecordHeader: foundTLS,
	tPermanent:    foundPermanent,
	tAttempt:      foundAttempt | foundTimeout,
	tDNS:          foundDNS,
}

func asError[T error](a asser) error {
	if v, ok := aliasValue[T](a); ok {
		return v
	}
	return nil
}

// sample is what the read asked of one value. A replay and a view read only
// what it holds, so an edit of the original after the read changes neither.
type sample struct {
	v       error
	snap    error                      // a kept read's copy of one of this package's errors with settable fields
	kid     error                      // its one child: Unwrap() error, or a proxy error's cause
	label   string                     // an operation's Op, a syscall error's Syscall, a stage's step
	network string                     // an operation's Net
	kids    []error                    // Unwrap() []error, nil slots included, held only while reading
	local   facts                      // its own facts, without its children's
	reason  answer[ProxyConnectReason] // a tunnel operation's, read at its first place; a proxy error's own
	hands   span                       // its As answers in the read's hand list
	elapsed time.Duration              // an exhaustion's
	tmo     answer[bool]
	kind    kind
	dns     [3]bool // a DNS error's IsTimeout, IsTemporary and IsNotFound
	multi   bool    // kids is Unwrap() []error
	ptr     bool    // merged by pointer identity
	isNet   bool    // a net.Error itself
	read    bool    // reason has been read
	active  bool    // its tree is being read: an edge back to it is a cycle
}

// span is a range of a list.
type span struct{ first, n int }

// hand is one As answer: the target asked and the value it gave.
type hand struct {
	v error
	t target
}

// store is a list whose first entries live inline, so the read of a small
// tree allocates nothing.
type store[T any] struct {
	inline [16]T
	more   []T
	n      int
}

func (s *store[T]) at(i int) *T {
	if i < len(s.inline) {
		return &s.inline[i]
	}
	return &s.more[i-len(s.inline)]
}

func (s *store[T]) add(t T) int {
	if s.n < len(s.inline) {
		s.inline[s.n] = t
	} else {
		s.more = append(s.more, t)
	}
	s.n++
	return s.n - 1
}

// place is one occurrence of a value in a kept read, in preorder: its As
// answers' places, then its children's.
type place struct {
	alias  error // the value an As answer gave for this place, which ProxyConnectErrorOf's lookup reads for tPCE
	kids   []int // its children's places; noPlace for a nil slot
	hands  []handAt
	f      facts
	s      int          // its sample, or noPlace where the read was cut
	tmo    answer[bool] // its Timeout, as a wrapper above it reads it
	ntmo   answer[bool] // the net.Error answer errors.As finds on it
	via    target       // the target an As answer gave it for, structural for a child
	inHand bool         // it lies under an As answer, which errors.As never enters
	hidden bool         // an earlier view did not show it
	free   bool         // a door's mark, which no read charges
	unpaid bool         // a cut where the budget ran out, which charged nothing
}

// uncharged reports a place no read charges: a door's mark, or a cut where
// the budget ran out.
func (p *place) uncharged() bool { return p.free || p.s == noPlace && p.unpaid }

// structural is the via of a place that is no As answer.
const structural = nTargets

type handAt struct {
	at int
	t  target
}

const noPlace = -1

// record is a kept read: every place and the sample each one read.
type record struct {
	samples []sample
	places  []place
}

// source is the place of a kept read a value a view emitted stands for, with
// that view's visibility; a read of the value replays the place. raw marks a
// door's raw return, which a read replays and LogSafeError still reduces.
type source struct {
	rec    *record
	shown  []bool
	at     int
	parent int // for a network copy's cause, the copy's place; else noPlace
	raw    bool
}

// sourceOf is the place err stands for, nil when it stands for none. Only the
// exact types a view emits count: a type of yours that embeds one of them
// stands for no place, so it is read and reduced as itself.
func sourceOf(err error) *source {
	switch err.(type) {
	case *diagError, *permanentError, *transientError, *attemptTimeoutError, *sendError, *stageError,
		*elapsedError, *exhaustedError, *hintedExhaustedError, *ProxyConnectError:
	default:
		return nil
	}
	if reflect.ValueOf(err).IsNil() {
		return nil
	}
	if p, ok := err.(placed); ok {
		if src := p.placeOf(); src != nil && src.rec != nil {
			return src
		}
	}
	return nil
}

// placed is a value a view can emit: one of this package's errors and marks.
type placed interface{ placeOf() *source }

// result is what reading one place found.
type result struct {
	f      facts
	base   facts // an operation's facts before its tunnel reason, a proxy error's cause's
	reason answer[ProxyConnectReason]
	at     int
	tmo    answer[bool]
	alias  finding // what its value states for an As answer of its own type
	cut    bool    // the place was not read
}

// capture reads one error tree. A kept capture also writes the places a
// record keeps; top names the root's sample and place and, under a *url.Error
// at the root, its child's, which the doors' marks and the tunnel rewrite
// read.
type capture struct {
	places  []place
	samples store[sample]
	hands   store[hand]
	left    int
	depth   int
	top     [2]int
	topAt   [2]int
	inHand  int    // the As answers being read above the next place
	via     target // what the next place is read for
	keep    bool
	words   bool // ask for CauseWord, which a verdict about a second try never does
}

func newCapture(keep bool) capture {
	return capture{left: scanBudget, keep: keep, words: keep, via: structural, top: [2]int{noPlace, noPlace}, topAt: [2]int{noPlace, noPlace}}
}

// factsOf is the facts one read of err finds.
func factsOf(err error) facts {
	if err == nil {
		return facts{}
	}
	c := newCapture(false)
	return c.read(err).f
}

// read reads err at a new place, charging one slot; a nil err is no place. A
// value that stands for a place of a kept read replays it, charged as that
// read charged it.
func (c *capture) read(err error) result {
	if err == nil {
		return result{at: noPlace}
	}
	if src := sourceOf(err); src != nil {
		return c.replayAt(src.rec, src.at, src.shown)
	}
	if c.left == 0 {
		return c.cut(false)
	}
	c.left--
	i, back := c.sampleOf(err)
	if back {
		return c.cut(true)
	}
	return c.visit(i)
}

// cut is the place where the read stops: its budget ran out (unpaid), or an
// edge led back to a value still being read (paid). Either way the tree was
// not read whole.
func (c *capture) cut(paid bool) result {
	r := result{f: facts{found: foundCut}, at: noPlace, cut: true}
	if c.keep {
		r.at = len(c.places)
		c.places = append(c.places, place{s: noPlace, f: r.f, via: c.via, inHand: c.inHand > 0, unpaid: !paid})
	}
	c.via = structural
	return r
}

// sampleOf returns err's sample, reading it now unless err is a pointer
// already read; back reports an edge to a pointer whose tree is being read.
func (c *capture) sampleOf(err error) (i int, back bool) {
	ptr := reflect.TypeOf(err).Kind() == reflect.Pointer
	if ptr {
		for j := range c.samples.n {
			if s := c.samples.at(j); s.ptr && s.v == err {
				return j, s.active
			}
		}
	}
	s := sample{v: err, kind: kindOf(err), ptr: ptr}
	freeze(&s)
	c.sample(&s)
	return c.samples.add(s), false
}

// freeze keeps the fields of a known type that a replay and a view read.
func freeze(s *sample) {
	if s.kind == kNil {
		return
	}
	switch e := s.v.(type) {
	case *net.OpError:
		s.label, s.network = e.Op, e.Net
	case *net.DNSError:
		s.dns = [3]bool{e.IsTimeout, e.IsTemporary, e.IsNotFound}
	case *os.SyscallError:
		s.label = e.Syscall
	case *stageError:
		s.label = e.stage
	case *exhaustedError:
		s.elapsed = e.elapsed
	case *hintedExhaustedError:
		s.elapsed = e.elapsed
	case *ProxyConnectError:
		s.reason = answer[ProxyConnectReason]{v: e.reason, ok: true}
	}
}

// sample asks s's value what each question needs, once.
func (c *capture) sample(s *sample) {
	_, s.isNet = s.v.(net.Error)
	s.local.is = identityBits(s.v)
	if s.v == context.DeadlineExceeded { //nolint:errorlint // identity is the whole point
		s.local.found |= foundDeadline
	}
	switch s.kind {
	case kStatus, kRedirect, kProxy:
		if c.keep {
			s.snap = fresh(s.v)
		}
		ownFacts(s)
		return
	case kNil, kErrno, kTooLarge:
		ownFacts(s)
		return
	case kPCE:
		pce, _ := s.v.(*ProxyConnectError)
		s.kid = unbox(pce.cause)
		return
	case kForeign:
		c.ask(s)
	default:
		ownFacts(s)
	}
	s.kids, s.kid = unwrapped(s.v)
	s.multi = s.kids != nil
	if s.kid == errNoCause && (s.kind == kOp || s.kind == kSyscall) { //nolint:errorlint // identity: a copy's own placeholder
		s.kid = nil
	}
}

// kindFinding is what a value's kind alone says.
var kindFinding = map[kind]finding{
	kTLS:       foundTLS,
	kMaxBytes:  foundTooLarge,
	kTooLarge:  foundTooLarge,
	kPermanent: foundPermanent,
	kAttempt:   foundAttempt | foundTimeout,
}

// ownFacts are the facts a value of a type the read knows states about
// itself.
func ownFacts(s *sample) {
	if s.kind == kNil {
		return
	}
	switch e := s.v.(type) {
	case *url.Error:
		if e.Err == io.EOF { //nolint:errorlint // only the unwrapped value is net/http's hang-up
			s.local.found |= foundReset
		}
	case *net.DNSError:
		s.local.found |= foundDNS
		s.tmo = answer[bool]{v: e.IsTimeout, ok: true}
	case syscall.Errno:
		s.tmo = answer[bool]{v: e.Timeout(), ok: true}
		s.local.errno = answer[syscall.Errno]{v: e, ok: true}
	case *StatusError:
		s.local = s.local.join(statusFacts(e))
	case *sendError:
		s.local.found |= foundUnsent
		if e.left {
			s.local.found = foundLeft
		}
	case *hintedExhaustedError:
		if h := unbox(e.hint); h > 0 {
			s.local.hint = answer[time.Duration]{v: h, ok: true}
		}
	}
	if s.tmo.v {
		s.local.found |= foundTimeout
	}
	s.local.found |= kindFinding[s.kind]
	if s.kind == kMark || s.kind == kAttempt {
		s.local.verdict = answer[bool]{v: true, ok: true}
	}
}

// ask asks a value from outside this package each question once, under
// recover: Timeout (a net.Error's, or any Timeout method), IsTransient,
// RetryAfterHint, CauseWord, Is for each probe sentinel, and As for each target.
func (c *capture) ask(s *sample) {
	if t, ok := s.v.(interface{ Timeout() bool }); ok {
		v, answered := asked(t.Timeout)
		s.tmo = answer[bool]{v: v, ok: answered}
		if v {
			s.local.found |= foundTimeout
		}
	}
	if t, ok := s.v.(Transient); ok {
		v, answered := asked(t.IsTransient)
		s.local.verdict = answer[bool]{v: v, ok: answered}
	}
	if h, ok := s.v.(RetryAfterHint); ok {
		var wait time.Duration
		_, answered := asked(func() bool { wait = h.RetryAfterHint(); return true })
		s.local.hint = answer[time.Duration]{v: wait, ok: answered}
	}
	if n, ok := s.v.(interface{ CauseWord() string }); ok && c.words {
		var word string
		_, answered := asked(func() bool { word = n.CauseWord(); return true })
		s.local.word = answer[string]{v: word, ok: answered && isWord(word)}
	}
	if i, ok := s.v.(interface{ Is(target error) bool }); ok {
		for b, sentinel := range probeSentinels {
			if v, _ := asked(func() bool { return i.Is(sentinel) }); v {
				s.local.is |= 1 << b
			}
		}
	}
	if a, ok := s.v.(asser); ok {
		c.askAs(s, a)
	}
}

// askAs asks a's As for each target the value does not implement itself,
// which errors.As finds before asking As, and keeps each answer.
func (c *capture) askAs(s *sample, a asser) {
	_, transient := s.v.(Transient)
	_, hinted := s.v.(RetryAfterHint)
	first := c.hands.n
	for t := range nTargets {
		if t == tTransient && transient || t == tHint && hinted || t == tNetError && s.isNet {
			continue
		}
		if v := asFor[t](a); v != nil {
			c.hands.add(hand{v: v, t: t})
		}
	}
	s.hands = span{first: first, n: c.hands.n - first}
}

// open starts the place sample i is read at, and names the root and the
// child of a *url.Error at the root.
func (c *capture) open(i int) int {
	at := noPlace
	if c.keep {
		at = len(c.places)
		c.places = append(c.places, place{s: i, via: c.via, inHand: c.inHand > 0})
	}
	if c.keep && c.via != structural {
		c.inHand++
	}
	c.via = structural
	switch {
	case c.depth == 0:
		c.top[0], c.topAt[0] = i, at
	case c.depth == 1 && c.top[1] == noPlace && c.samples.at(c.top[0]).kind == kURL:
		c.top[1], c.topAt[1] = i, at
	}
	return at
}

func (c *capture) kidAt(at, kid int) {
	if at != noPlace {
		c.places[at].kids = append(c.places[at].kids, kid)
	}
}

func (c *capture) handAt(at int, t target, h int) {
	if at != noPlace {
		c.places[at].hands = append(c.places[at].hands, handAt{at: h, t: t})
	}
}

// close records what place at found.
func (c *capture) close(at int, s *sample, r *result, handNet answer[bool]) result {
	r.at = at
	if at != noPlace && c.places[at].via != structural {
		c.inHand-- // the As answer opened at at is read
	}
	if at != noPlace {
		p := &c.places[at]
		p.f, p.tmo, p.ntmo = r.f, r.tmo, handNet
		if s.isNet {
			p.ntmo = r.tmo
		}
	}
	return *r
}

// below is what a place's As answers and children found.
type below struct {
	child   result // its one child, when it has one
	f       facts  // every child's
	handed  facts  // its As answers' contributions
	handNet answer[bool]
}

func (b *below) hand(t target, r *result) {
	b.handed = b.handed.join(contribution(t, r))
	if t == tNetError {
		b.handNet = r.tmo
	}
}

// visit reads sample i's tree at a new place: its As answers, then its
// children, as errors.As orders them.
func (c *capture) visit(i int) result {
	s := c.samples.at(i)
	s.active = s.ptr
	at := c.open(i)
	c.depth++
	var b below
	hs := s.hands
	for j := range hs.n {
		h := *c.hands.at(hs.first + j)
		c.via = h.t
		r := c.read(h.v)
		c.aliasAt(r.at, h.v)
		b.hand(h.t, &r)
		c.handAt(at, h.t, r.at)
	}
	words := c.socksWords(c.samples.at(i))
	if s = c.samples.at(i); s.multi {
		c.readKids(at, s.kids, &b)
	} else if s.kid != nil {
		b.child = c.read(s.kid)
		b.f = b.child.f
		c.kidAt(at, b.child.at)
	}
	c.depth--
	s = c.samples.at(i)
	s.active = false
	if s.kind == kOp && !s.read {
		s.reason, s.read = recordedReason(s), true
		if !s.reason.ok {
			reason, tunnel := tunnelReason(s.label, b.child.f, words)
			s.reason = answer[ProxyConnectReason]{v: reason, ok: tunnel}
		}
	}
	r := fold(s, &b)
	return c.close(at, s, &r, b.handNet)
}

// recordedReason is the tunnel reason an earlier read recorded for the
// operation s copies unedited, which the copy's cause names; a reason is read
// once, where the tunnel is read.
func recordedReason(s *sample) answer[ProxyConnectReason] {
	src := sourceOf(s.kid)
	if src == nil || src.parent == noPlace {
		return answer[ProxyConnectReason]{}
	}
	if p := src.rec.placed(src.parent); p != nil && p.kind == kOp && p.read && p.label == s.label && p.network == s.network {
		return p.reason
	}
	return answer[ProxyConnectReason]{}
}

func (c *capture) aliasAt(at int, v error) {
	if at != noPlace {
		c.places[at].alias = v
	}
}

// socksWords is a SOCKS5 reply's text under an operation the read meets
// first, and only while a slot is left to read it.
func (c *capture) socksWords(s *sample) string {
	if s.kind == kOp && !s.read && s.label == opSocksConnect && c.left > 0 {
		return socksText(s.kid)
	}
	return ""
}

// readKids reads the slots of an Unwrap() []error, a nil one charged; the
// first slot the budget cannot pay for cuts the rest, and a place no read
// charges is read past it.
func (c *capture) readKids(at int, kids []error, b *below) {
	for _, k := range kids {
		switch {
		case c.left == 0 && !uncharged(k):
			r := c.cut(false)
			b.f.found |= foundCut
			c.kidAt(at, r.at)
			return
		case k == nil:
			c.left--
			c.kidAt(at, noPlace)
			continue
		}
		r := c.read(k)
		b.f = b.f.join(r.f)
		c.kidAt(at, r.at)
	}
}

// replay reads place p of an earlier record, a sampled one, at a new place,
// already charged: no method is called again, and a place an earlier view did
// not show stays hidden.
func (c *capture) replay(rec *record, p int, shown []bool) result {
	old := &rec.places[p]
	s := rec.samples[old.s]
	s.ptr, s.active, s.hands = false, false, span{}
	i := c.samples.add(s)
	at := c.open(i)
	if at != noPlace {
		c.places[at].hidden = old.hidden || p < len(shown) && !shown[p]
		c.places[at].free = old.free
	}
	c.depth++
	var b below
	for _, h := range old.hands {
		c.via = h.t
		r := c.replayAt(rec, h.at, shown)
		c.aliasAt(r.at, rec.places[h.at].alias)
		b.hand(h.t, &r)
		c.handAt(at, h.t, r.at)
	}
	if s.multi {
		c.replayKids(rec, old.kids, shown, at, &b)
	} else if len(old.kids) == 1 {
		b.child = c.replayAt(rec, old.kids[0], shown)
		b.f = b.child.f
		c.kidAt(at, b.child.at)
	}
	c.depth--
	r := fold(c.samples.at(i), &b)
	return c.close(at, c.samples.at(i), &r, b.handNet)
}

func (c *capture) replayKids(rec *record, kids []int, shown []bool, at int, b *below) {
	for _, k := range kids {
		switch {
		case c.left == 0 && (k == noPlace || !rec.places[k].uncharged()):
			r := c.cut(false)
			b.f.found |= foundCut
			c.kidAt(at, r.at)
			return
		case k == noPlace:
			c.left--
			c.kidAt(at, noPlace)
			continue
		}
		r := c.replayAt(rec, k, shown)
		b.f = b.f.join(r.f)
		c.kidAt(at, r.at)
	}
}

// uncharged reports a value that stands for a place no read charges.
func uncharged(err error) bool {
	src := sourceOf(err)
	return src != nil && src.rec.places[src.at].uncharged()
}

// replayAt reads place p of an earlier record at a new place, charging what
// that read charged for it: a door's mark and a cut where its budget ran out
// nothing, any other place one slot; a cut stays a cut.
func (c *capture) replayAt(rec *record, p int, shown []bool) result {
	old := &rec.places[p]
	switch {
	case old.uncharged() && old.s == noPlace:
		return c.cut(false)
	case old.uncharged():
		return c.replay(rec, p, shown)
	case c.left == 0:
		return c.cut(false)
	}
	c.left--
	if old.s == noPlace {
		return c.cut(true)
	}
	return c.replay(rec, p, shown)
}

// over adds a mark a door applies as an uncharged place over root, the place it
// marks.
func (c *capture) over(root *result, mark error) result {
	s := sample{v: mark, kind: kinds[reflect.TypeOf(mark)]}
	ownFacts(&s)
	i := c.samples.add(s)
	at := noPlace
	if c.keep {
		at = len(c.places)
		c.places = append(c.places, place{s: i, kids: []int{root.at}, via: structural, free: true})
	}
	r := fold(c.samples.at(i), &below{child: *root, f: root.f})
	return c.close(at, c.samples.at(i), &r, answer[bool]{})
}

// record keeps a kept capture's read. It holds no caller's Unwrap slice.
func (c *capture) record() *record {
	r := &record{samples: make([]sample, c.samples.n), places: c.places}
	for i := range c.samples.n {
		s := *c.samples.at(i)
		s.kid, s.kids = nil, nil
		r.samples[i] = s
	}
	return r
}

// fold is one place's facts from its sample and what lies below it.
func fold(s *sample, b *below) result {
	f := s.local
	var r result
	switch s.kind {
	case kForeign:
		// Only the value's own IsTransient stands over its tree: a verdict As
		// hands out can come from a descendant, and over its children it would
		// erase a sibling's refusal.
		own := facts{verdict: f.verdict}
		f.verdict = answer[bool]{}
		r.f, r.tmo = own.then(f.then(b.f).join(b.handed)), s.tmo
	case kURL:
		// A *url.Error over a tunnel stands for it: an As answer reads its reason.
		r.f, r.tmo = f.then(b.f), answer[bool]{v: b.child.tmo.v, ok: true}
		r.base, r.reason, r.alias = b.child.base, b.child.reason, s.local.found&foundReset
	case kSyscall, kPath:
		r.f, r.tmo = f.then(b.f), answer[bool]{v: b.child.tmo.v, ok: true}
		if s.kind == kPath {
			r.f.errno = answer[syscall.Errno]{} // it is about a file, and says nothing of the call
		}
	case kOp:
		base := f.then(opFacts(s.label, s.network, b.f)).then(b.f)
		r.f, r.base, r.reason = base, base, s.reason
		if s.reason.ok {
			r.f = base.then(reasonFacts(s.reason.v, base))
		}
		r.tmo = answer[bool]{v: b.child.tmo.v, ok: true}
	case kDNS:
		f.found |= deadlineOf(b.f)
		r.f, r.tmo = f.then(b.f), s.tmo
	case kPCE:
		// The stored reason owns a tunnel: of its operation, only what lies
		// below the reason counts.
		cause := b.child.f
		if b.child.reason.ok {
			cause = b.child.base
		}
		r.f = f.then(reasonFacts(s.reason.v, cause)).then(cause)
		r.reason = s.reason
		r.base, r.tmo = cause, answer[bool]{v: b.child.f.timedOut(), ok: true}
	case kAttempt:
		r.f, r.tmo = f.then(b.f), answer[bool]{v: true, ok: true}
	case kPermanent, kMark, kSend, kStage, kElapsed:
		r.f, r.tmo = f.then(b.f), answer[bool]{v: b.f.timedOut(), ok: true}
	case kErrno:
		r.f, r.tmo = f, s.tmo
	default:
		r.f = f.then(b.f)
	}
	if s.kind == kOp && s.label == opRemoteError {
		r.alias = foundTLS
	}
	return r
}

// contribution is what an As answer for t adds to its owner's facts, judged
// for t's question alone; r is its place, which may have been cut.
func contribution(t target, r *result) facts {
	if r.cut {
		return facts{found: foundCut}
	}
	c := facts{found: r.f.found&foundCut | targetFinding[t] | aliasFinding(t, r)}
	switch t {
	case tOp:
		// An operation an As hands out gives its TLS alert and its tunnel's
		// reason, never the caller's deadline: that needs the operation on a
		// real edge above its cause.
		if r.reason.ok {
			c = c.then(reasonFacts(r.reason.v, r.base))
		}
	case tStatus:
		g := r.f
		g.verdict = answer[bool]{}
		c = c.then(g)
	case tPCE:
		if r.reason.ok {
			c = c.then(reasonFacts(r.reason.v, r.base))
		}
	case tTransient:
		c.verdict = r.f.verdict
	case tHint:
		c.hint = r.f.hint
	}
	return c
}

// aliasFinding is what an As answer for t states by its recorded answers: a
// DNS failure's deadline provenance, an operation's TLS alert, a *url.Error's
// hang-up, a net.Error's timeout.
func aliasFinding(t target, r *result) finding {
	switch t {
	case tDNS:
		return deadlineOf(r.f)
	case tOp:
		return r.alias & foundTLS
	case tURL:
		return r.alias & foundReset
	case tNetError:
		if r.tmo.v {
			return foundTimeout
		}
	}
	return 0
}

// valueAt is the value place at read, nil for a cut or a nil slot.
func (r *record) valueAt(at int) error {
	if s := r.placed(at); s != nil {
		return s.v
	}
	return nil
}

// placed is the sample place at read, nil for a cut or a nil slot.
func (r *record) placed(at int) *sample {
	if at == noPlace || r.places[at].s == noPlace {
		return nil
	}
	return &r.samples[r.places[at].s]
}

// viewer renders a record's places as a reduced error, at most projectBudget
// of them: a nil slot, a stripped *url.Error and each occurrence of a shared
// value spend one each.
type viewer struct {
	rec   *record
	shown []bool
	left  int
	whole bool // the view's root was read whole
}

func newViewer(rec *record, root int) viewer {
	return viewer{rec: rec, shown: make([]bool, len(rec.places)), left: projectBudget, whole: rec.places[root].f.whole()}
}

// view is place at of r as a reduced error.
func (r *record) view(at int) error {
	v := newViewer(r, at)
	return v.of(at, at, false)
}

// source is the place root of this view, which a value it emits stands for.
func (v *viewer) source(root int) source {
	return source{rec: v.rec, shown: v.shown, at: root, parent: noPlace}
}

// of renders place at as the value that stands for place root: at itself, or
// the outermost stripped *url.Error above it. inPCE renders a tunnel operation
// as itself, for the *ProxyConnectError whose cause it is.
func (v *viewer) of(at, root int, inPCE bool) error {
	if v.left == 0 {
		return v.opaque(root)
	}
	v.left--
	pl := &v.rec.places[at]
	if pl.s == noPlace || pl.hidden {
		return v.opaque(root)
	}
	v.shown[at] = true
	s := &v.rec.samples[pl.s]
	switch s.kind {
	case kForeign:
		if kept(s.v) {
			return v.carried(at, root, pl, s.v)
		}
		return v.foreign(root, pl, s)
	case kErrno, kTooLarge, kCAFile:
		return v.carried(at, root, pl, s.v)
	case kNil:
		return v.nilValue(root, s)
	case kURL:
		return v.url(root, pl, inPCE)
	case kOp, kDNS, kSyscall:
		return v.network(at, root, pl, s, inPCE)
	case kStatus, kRedirect, kProxy:
		d := v.diag(root)
		d.own, d.snap, d.class = boxValue(s.v), s.snap, s.snap.Error()
		return d
	case kPCE:
		src := v.source(root)
		out := &ProxyConnectError{reason: s.reason.v, src: &src}
		if k := onlyKid(pl); k != noPlace {
			out.cause = boxValue(v.of(k, k, true))
		}
		return out
	case kPermanent, kMark, kAttempt, kSend, kStage, kElapsed, kExhausted:
		return v.mark(root, pl, s)
	}
	return v.foreign(root, pl, s)
}

// carried is a value that stands for itself where it is its own place, and is
// held by a carrier where it stands for another. What it unwraps to spends the
// slots of its own; with none left, it matches only itself.
func (v *viewer) carried(at, root int, pl *place, value error) error {
	if len(pl.kids) > v.left || slices.ContainsFunc(pl.kids, v.hides) {
		d := v.diag(root)
		d.own, d.class = boxValue(value), value.Error()
		return d
	}
	for _, k := range pl.kids {
		v.left--
		if k != noPlace {
			v.shown[k] = true
		}
	}
	if at == root {
		return value
	}
	return v.carrier(root, value)
}

// hides reports a child place the view cannot show: cut, or hidden by an
// earlier view.
func (v *viewer) hides(k int) bool {
	return k != noPlace && (v.rec.places[k].s == noPlace || v.rec.places[k].hidden)
}

// carrier stands for place root and renders value, which errors.Is and
// errors.As reach through Unwrap.
func (v *viewer) carrier(root int, value error) *diagError {
	d := v.diag(root)
	d.children, d.class = []error{value}, value.Error()
	return d
}

// nilValue renders a nil pointer of a type the read knows: request failed
// for a *url.Error or one of this package's, an opaque stand-in for the rest.
func (v *viewer) nilValue(root int, s *sample) error {
	switch s.v.(type) {
	case *net.OpError, *net.DNSError, *os.SyscallError, *fs.PathError, *tls.CertificateVerificationError, *http.MaxBytesError:
		return v.opaque(root)
	}
	return v.carrier(root, errRequestFailed)
}

// url renders a *url.Error as its cause, net/http's bare hang-up named, each
// standing for root; the hang-up's io.EOF spends a slot of its own.
func (v *viewer) url(root int, pl *place, inPCE bool) error {
	k := onlyKid(pl)
	if k == noPlace {
		return v.carrier(root, errRequestFailed)
	}
	if s := v.rec.placed(k); s != nil && s.v == io.EOF && v.left > 0 && !v.rec.places[k].hidden { //nolint:errorlint // only the unwrapped value is net/http's hang-up
		v.left--
		v.shown[k] = true
		d := v.carrier(root, io.EOF)
		d.own, d.class = boxValue(errServerClosed), errServerClosed.Error()
		return d
	}
	return v.of(k, root, inPCE)
}

// network renders a standard network error as a copy that holds no address,
// host name or message text, a tunnel operation as its *ProxyConnectError.
func (v *viewer) network(at, root int, pl *place, s *sample, inPCE bool) error {
	switch s.kind {
	case kOp:
		if s.reason.ok && !inPCE {
			src := v.source(root)
			return &ProxyConnectError{cause: boxValue[error](v.op(at, at, pl, s)), reason: s.reason.v, src: &src}
		}
		return v.op(at, root, pl, s)
	case kDNS:
		cp := &net.DNSError{IsTimeout: s.dns[0], IsTemporary: s.dns[1], IsNotFound: s.dns[2]}
		if k := onlyKid(pl); k != noPlace {
			cp.UnwrapErr = v.copyCause(at, k)
		}
		return v.copied(root, cp, cp.UnwrapErr)
	}
	cp := &os.SyscallError{Syscall: s.label, Err: v.copyCause(at, onlyKid(pl))}
	return v.copied(root, cp, cp.Err)
}

// op renders the *net.OpError at place at as a copy that keeps its Op and Net
// and drops its addresses, standing for place root.
func (v *viewer) op(at, root int, pl *place, s *sample) *diagError {
	cp := &net.OpError{Op: s.label, Net: s.network, Err: v.copyCause(at, onlyKid(pl))}
	return v.copied(root, cp, cp.Err)
}

// copyCause renders the cause k of the network copy at place at as the copy's
// wrapper reads it: an operation as itself, with its place's own Timeout, and
// naming the copy's place, whose recorded tunnel reason an unedited copy
// keeps; errNoCause stands in for none, and a read takes it for no cause.
func (v *viewer) copyCause(at, k int) error {
	if k == noPlace {
		return errNoCause
	}
	cause := v.of(k, k, true)
	if d, ok := cause.(*diagError); ok {
		d.timedOut = v.rec.places[d.src.at].tmo.v
	}
	if src := sourceOf(cause); src != nil {
		src.parent = at
	}
	return cause
}

// copied stands for a standard error this package rebuilt from safe fields.
func (v *viewer) copied(root int, cp, cause error) *diagError {
	d := v.diag(root)
	d.copy = cp
	if cause != nil {
		d.children = []error{cause}
	}
	d.class = d.render("")
	return d
}

// mark rebuilds one of this package's marks and wrappers over its reduced
// cause, standing for place root, so it keeps its type, its words and its
// Unwrap.
func (v *viewer) mark(root int, pl *place, s *sample) error {
	src := v.source(root)
	switch s.kind {
	case kElapsed:
		return &elapsedError{src: &src, kids: v.kids(pl)}
	case kExhausted:
		e := exhaustedError{err: boxValue(v.under(onlyKid(pl))), elapsed: s.elapsed, src: &src}
		if _, hinted := s.v.(*hintedExhaustedError); hinted {
			return &hintedExhaustedError{exhaustedError: e, hint: boxValue(s.local.hint.v)}
		}
		return &e
	}
	cause := v.under(onlyKid(pl))
	switch s.kind {
	case kPermanent:
		return &permanentError{Err: cause, src: &src}
	case kMark:
		return &transientError{Err: cause, src: &src}
	case kAttempt:
		return &attemptTimeoutError{Err: cause, src: &src}
	case kSend:
		return &sendError{Err: cause, src: &src, left: s.local.found&foundLeft != 0}
	}
	return &stageError{err: boxValue(cause), stage: s.label, src: &src}
}

// foreign stands for an error from outside this package: its value behind a
// box, the answers the read recorded of it, and its reduced children.
func (v *viewer) foreign(root int, pl *place, s *sample) *diagError {
	d := v.diag(root)
	if _, path := s.v.(*fs.PathError); !path {
		d.own = boxValue(s.v)
	}
	d.is = s.local.is
	d.children = v.kids(pl)
	label := labelOf(s.v)
	if _, join := s.v.(interface{ Unwrap() []error }); join && label == "" && len(d.children) == 0 {
		label = errRequestFailed.Error()
	}
	d.class = d.render(label)
	return d
}

// kids renders a place's children; once the budget runs out, one opaque
// stand-in takes the rest.
func (v *viewer) kids(pl *place) []error {
	var out []error
	for _, k := range pl.kids {
		if v.left == 0 {
			if k != noPlace {
				out = append(out, v.opaque(k))
			}
			break
		}
		if k == noPlace {
			v.left--
			continue
		}
		out = append(out, v.of(k, k, false))
	}
	return out
}

// under renders a mark's cause, which is never nil.
func (v *viewer) under(k int) error {
	if k == noPlace {
		return errRequestFailed
	}
	return v.of(k, k, false)
}

// diag is the value standing for place root, with the answers recorded there.
func (v *viewer) diag(root int) *diagError {
	pl := &v.rec.places[root]
	d := &diagError{src: new(v.source(root)), tmo: pl.ntmo, timedOut: pl.f.timedOut()}
	if v.whole && pl.f.whole() {
		d.verdict, d.hint = pl.f.verdict, pl.f.hint
	}
	return d
}

// opaque stands for a place the view does not show: its words are
// classTransport, and it exposes no value.
func (v *viewer) opaque(at int) *diagError {
	return &diagError{src: new(v.source(at)), class: classTransport, timedOut: v.rec.places[at].f.timedOut()}
}

func onlyKid(pl *place) int {
	if len(pl.kids) == 1 {
		return pl.kids[0]
	}
	return noPlace
}

// fresh is a copy of one of the errors a view hands out a copy of, so an edit
// of what errors.As gave a caller cannot reach the reduction.
func fresh(v error) error {
	switch c := v.(type) {
	case *net.OpError:
		d := *c
		return &d
	case *net.DNSError:
		d := *c
		return &d
	case *os.SyscallError:
		d := *c
		return &d
	case *StatusError:
		d := *c
		return &d
	case *RedirectRefusedError:
		d := *c
		return &d
	case *ProxyError:
		d := *c
		return &d
	}
	return v
}

// diagError stands for an error the reduction does not keep: it renders a
// fixed class over its reduced children. errors.Is reaches the value it
// stands for by identity and the probe sentinels by that value's own Is
// answers; errors.As reaches the value by its concrete type, a copy this
// package built or one of its own errors as a fresh copy, and an interface
// target the answer recorded; the classifiers read its record. No query calls
// a method of the value again, and the value is boxed, so no %#v renders it.
type diagError struct {
	own      *valueBox[error]
	copy     error // a network error rebuilt from safe fields
	snap     error // a copy of one of this package's errors with settable fields
	class    string
	children []error
	src      *source // a pointer, since its record holds the value too
	hint     answer[time.Duration]
	is       uint64 // the value's own Is answers, by probeSentinels index
	tmo      answer[bool]
	verdict  answer[bool]
	timedOut bool
}

func (e *diagError) Error() string { return e.class }

func (e *diagError) placeOf() *source { return e.src }

// Unwrap returns a copy, so a caller cannot change the children the next
// errors.Is reads.
func (e *diagError) Unwrap() []error { return slices.Clone(e.children) }

func (e *diagError) Timeout() bool { return e.timedOut }

func (e *diagError) Is(target error) bool {
	if i := slices.Index(probeSentinels, target); i >= 0 && e.is&(1<<i) != 0 {
		return true
	}
	if se, ok := e.snap.(*StatusError); ok && se.Is(target) {
		return true
	}
	return sameValue(unbox(e.own), target)
}

// As gives a net.Error, [Transient] or [RetryAfterHint] target the answer
// recorded, the last two only where the tree was read whole; a copy this
// package built to any target it fits, fresh each call; and the value itself
// to a concrete target it fits.
func (e *diagError) As(target any) bool {
	dst := reflect.ValueOf(target).Elem()
	var v any
	switch t := dst.Type(); {
	case t == netErrorType && e.tmo.ok:
		v = timeoutAnswerError{class: e.class, timeout: e.tmo.v}
	case t == transientType && e.verdict.ok:
		v = transientAnswerError{class: e.class, transient: e.verdict.v}
	case t == hintType && e.hint.ok:
		v = hintAnswerError{class: e.class, wait: e.hint.v}
	default:
		v = e.concrete(t)
	}
	if v == nil {
		return false
	}
	dst.Set(reflect.ValueOf(v))
	return true
}

// concrete is what a target of type t gets other than a recorded answer: a
// fresh copy, or the value itself for a concrete type; nil for none.
func (e *diagError) concrete(t reflect.Type) any {
	own := unbox(e.own)
	switch {
	case e.copy != nil && reflect.TypeOf(e.copy).AssignableTo(t):
		return fresh(e.copy)
	case t.Kind() == reflect.Interface:
		return nil
	case e.snap != nil:
		if reflect.TypeOf(e.snap).AssignableTo(t) {
			return fresh(e.snap)
		}
	case own != nil && reflect.TypeOf(own).AssignableTo(t):
		return own
	}
	return nil
}

func (e *diagError) render(label string) string {
	switch {
	case label != "":
		return label
	case len(e.children) == 0:
		return classTransport
	case len(e.children) == 1:
		return e.children[0].Error()
	}
	return errors.Join(e.children...).Error()
}

var (
	netErrorType  = reflect.TypeFor[net.Error]()
	transientType = reflect.TypeFor[Transient]()
	hintType      = reflect.TypeFor[RetryAfterHint]()
)

// timeoutAnswerError, transientAnswerError and hintAnswerError give
// errors.As an interface target the answer a view recorded, so the value's
// own method does not run again. Temporary is always false.
type timeoutAnswerError struct {
	class   string
	timeout bool
}

func (a timeoutAnswerError) Error() string { return a.class }
func (a timeoutAnswerError) Timeout() bool { return a.timeout }
func (timeoutAnswerError) Temporary() bool { return false }

type transientAnswerError struct {
	class     string
	transient bool
}

func (a transientAnswerError) Error() string     { return a.class }
func (a transientAnswerError) IsTransient() bool { return a.transient }

type hintAnswerError struct {
	class string
	wait  time.Duration
}

func (a hintAnswerError) Error() string                 { return a.class }
func (a hintAnswerError) RetryAfterHint() time.Duration { return a.wait }

// LogSafeError returns err rebuilt so that its text comes from types alone:
// this package's errors and marks keep their words over reduced causes, a
// *url.Error renders its cause, a failed tunnel becomes its
// *[ProxyConnectError], a standard sentinel or an errno stays itself in the
// tree, and any other error renders a class its type names, its reduced
// causes, "transport failure" or "request failed" (docs/security-model.md).
// errors.Is, errors.As, [IsTransient] and [CauseOf] answer on the result, and
// a reduced error comes back as the same value.
func LogSafeError(err error) error {
	if err == nil || reduced(err) {
		return err
	}
	c := newCapture(true)
	root := c.read(err)
	return c.record().view(root.at)
}

// reduced reports an error LogSafeError returns as it is: one a view emitted,
// a kept value, and one of this package's errors that holds no other.
func reduced(err error) bool {
	if src := sourceOf(err); src != nil {
		return !src.raw
	}
	switch e := err.(type) {
	case *ProxyConnectError, *ResponseTooLargeError, *caFileError:
		return !reflect.ValueOf(e).IsNil()
	}
	return err != nil && kept(err)
}

// ProxyConnectErrorOf reads err once, under the classifiers' 128 slots, and
// returns the first non-nil *ProxyConnectError it reached in errors.As's
// order, else one built from the first tunnel operation it reached (a
// *net.OpError with Op "proxyconnect" or "socks connect") when that
// operation's cause was read whole, else (nil, false). On a reduced error it
// reads the original error's record. A built one reaches a bounded, reduced
// copy of the operation through [errors.As].
func ProxyConnectErrorOf(err error) (*ProxyConnectError, bool) {
	if err == nil {
		return nil, false
	}
	c := newCapture(true)
	c.read(err)
	rec := c.record()
	pce, tunnel := rec.proxyCandidate()
	switch {
	case pce != nil:
		return pce, true
	case tunnel != noPlace && rec.places[tunnel].f.whole():
		return rec.tunnelError(tunnel), true
	}
	return nil, false
}

// proxyCandidate is the first non-nil *ProxyConnectError the read reached in
// errors.As's order, else nil and the first tunnel operation's place.
func (r *record) proxyCandidate() (pce *ProxyConnectError, tunnel int) {
	tunnel = noPlace
	for at := range r.places {
		pl, s := &r.places[at], r.placed(at)
		switch {
		case s == nil || pl.inHand:
		case pl.via == tPCE:
			if p, ok := pl.alias.(*ProxyConnectError); ok && p != nil {
				return p, noPlace
			}
		case s.kind == kPCE && pl.via == structural:
			p, _ := s.v.(*ProxyConnectError)
			return p, noPlace
		case s.kind == kOp && tunnel == noPlace && s.reason.ok && (pl.via == structural || pl.via == tOp):
			tunnel = at
		}
	}
	return nil, tunnel
}

// tunnelError is the *ProxyConnectError of the tunnel operation at place at:
// its recorded reason over a copy of the operation.
func (r *record) tunnelError(at int) *ProxyConnectError {
	v := newViewer(r, at)
	v.left--
	v.shown[at] = true
	pl := &r.places[at]
	s := &r.samples[pl.s]
	src := v.source(at)
	return &ProxyConnectError{cause: boxValue[error](v.op(at, at, pl, s)), reason: s.reason.v, src: &src}
}

// topSample is the sample at the top of the read a door's rule looks at: the
// root, or the child of a *url.Error at the root, and its place.
func (c *capture) topSample() (s *sample, at int, underURL bool) {
	if c.top[0] == noPlace {
		return nil, noPlace, false
	}
	if root := c.samples.at(c.top[0]); root.kind != kURL {
		return root, c.topAt[0], false
	}
	if c.top[1] == noPlace {
		return nil, noPlace, true
	}
	return c.samples.at(c.top[1]), c.topAt[1], true
}

// deadlineAtTop reports context.DeadlineExceeded itself at the top, or a
// value there that answered it by its own Is.
func (c *capture) deadlineAtTop() bool {
	s, _, _ := c.topSample()
	return s != nil && s.kind == kForeign && s.local.is&deadlineBit != 0
}

// tunnelAtTop is the place of a tunnel operation at the top whose reason the
// read recorded, and whether a *url.Error holds it.
func (c *capture) tunnelAtTop() (at int, underURL bool) {
	s, at, underURL := c.topSample()
	if s == nil || s.kind != kOp || !s.reason.ok {
		return noPlace, false
	}
	return at, underURL
}

// roundTripTimeoutAtTop reports net/http's timeoutError, or HTTP/2's
// httpError whose Timeout answered true, at the top.
func (c *capture) roundTripTimeoutAtTop() bool {
	s, _, _ := c.topSample()
	if s == nil || s.kind != kForeign {
		return false
	}
	t := reflect.TypeOf(s.v)
	if t.Kind() != reflect.Pointer || reflect.ValueOf(s.v).IsNil() {
		return false
	}
	switch t = t.Elem(); {
	case t.PkgPath() == "net/http" && t.Name() == "timeoutError":
		return true
	case t.PkgPath() == http2Pkg && t.Name() == "httpError":
		return s.tmo.v
	}
	return false
}
