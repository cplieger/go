package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/cplieger/go/textsafe"
)

// ListenSetting is one TCP listener's setting and value, such as
// {"LISTEN_ADDR", ":9737"}.
type ListenSetting struct{ Name, Addr string }

// ListenAddr is a listener's address from its setting's raw value, such as
// LISTEN_ADDR's or OPS_LISTEN_ADDR's: edge spaces and invisible runes cut, and
// def, the app's documented address, for a blank value. A def of "" returns ""
// for a blank value.
func ListenAddr(value, def string) string {
	if v := strings.TrimFunc(value, edgeRune); v != "" {
		return v
	}
	return def
}

// edgeRune reports a rune a pasted value can carry at its edges that
// net.Listen cannot resolve; strings.TrimSpace keeps zero-width runes.
func edgeRune(r rune) bool { return unicode.IsSpace(r) || invisibleRune(r) }

// listenRetry is how Listen retries EADDRINUSE: a restarted container's
// previous process can still hold the port for a moment.
var listenRetry = struct{ interval, window time.Duration }{250 * time.Millisecond, 5 * time.Second}

// listenTCP is the bind Listen performs, a seam the cancellation-race test
// drives to return a listener for a context that ended during the bind.
var listenTCP = func(ctx context.Context, addr string) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, "tcp", addr)
}

// Listen binds s.Addr, read through ListenAddr, over TCP. A blank Addr is an
// error. A held port (EADDRINUSE, or WSAEADDRINUSE on Windows) is retried every
// 250 ms for up to 5 s; another error, or ctx ending, fails at once. ctx is read
// before every attempt and again before the listener is handed back, and if
// that final check observes cancellation, Listen closes the listener and
// returns an error. The error names s.Name and a fixed reason, never the
// address, and wraps the cause, so errors.Is and errors.As still read it.
func Listen(ctx context.Context, s ListenSetting) (net.Listener, error) {
	s.Addr = ListenAddr(s.Addr, "")
	if s.Addr == "" {
		return nil, listenError(ctx, s, errNoAddr)
	}
	deadline := time.Now().Add(listenRetry.window)
	for {
		if ctxStop(ctx) != nil {
			return nil, listenInterrupted(ctx, s)
		}
		ln, err := listenTCP(newSentinelCtx(ctx), s.Addr)
		if err == nil {
			// net binds without reading ctx again (net/sock_posix.go:147-171), so
			// a cancellation racing a free port would hand back a live listener.
			if ctxStop(ctx) != nil {
				_ = ln.Close()
				return nil, listenInterrupted(ctx, s)
			}
			return ln, nil
		}
		if !addrInUse(err) || ctxStop(ctx) != nil || !time.Now().Before(deadline) {
			return nil, listenError(ctx, s, err)
		}
		t := time.NewTimer(listenRetry.interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, listenInterrupted(ctx, s)
		case <-t.C:
		}
	}
}

// errNoAddr is the cause of a bind refused before any attempt: a blank value.
var errNoAddr = errors.New("no address")

// interruptedReason is the reason a cancellation gets, which Listen's retry arm
// assigns without reading a cause.
const interruptedReason = "interrupted before the listener was bound"

// errWSAAddrInUse is Winsock's WSAEADDRINUSE. Windows' syscall.EADDRINUSE is an
// invented constant (APPLICATION_ERROR+2, syscall/zerrors_windows.go:13-19) and
// syscall.Errno.Is does not equate the two, so a held port there returns 10048
// alone. No other platform's Errno carries that number, so the constant needs
// no build tag.
const errWSAAddrInUse = syscall.Errno(10048)

// winsockHost gates the WSAEADDRINUSE mapping: off Windows that number is some
// other platform's errno or a value a caller's cancellation cause invented, so
// treating it as a held port would alias an unrelated error onto EADDRINUSE. It
// is a var so both arms run on one platform.
var winsockHost = runtime.GOOS == "windows"

// addrInUse reports a bind the port's current owner refused, on either the
// POSIX or the Winsock code.
func addrInUse(err error) bool { return heldPort(classify(err)) }

// heldPort reads a classified errno as the port's current owner refusing the
// bind.
func heldPort(f stdFailure) bool {
	return f.hasErrno && (f.errno == syscall.EADDRINUSE || (winsockHost && f.errno == errWSAAddrInUse))
}

// stdFailure is what classify read out of a failure: fields of the standard
// library's own error structs, and identities of its own sentinels.
type stdFailure struct {
	// sentinel is the context stop the failure carries: context.Canceled or
	// context.DeadlineExceeded by identity, or errNetStop for a resolver
	// failure net built from one.
	sentinel   error
	addrPhrase string
	errno      syscall.Errno
	hasErrno   bool
	closed     bool
	dns        bool
	noAddr     bool
}

// errNetStop marks a resolver failure net itself built from a context stop. net
// normalizes that stop to one of its own unexported values and records it in
// *net.DNSError.UnwrapErr, the only error it ever puts there
// (net/net.go:685-702), so a non-nil field is read as "net observed a stop"
// without comparing or invoking the value it holds.
var errNetStop = errors.New("the bind observed a context stop")

// classifyDepth bounds classify's own field reads: a caller can nest a
// *net.OpError inside itself, and this package's loop is what has to terminate.
// It is not a work budget over a foreign chain, since no value is read past its
// own dynamic type. The deepest real shape is four reads, this package's own
// accept wrapper around net's *net.OpError, *os.SyscallError and syscall.Errno
// (net/sock_posix.go:147-171, net/error_posix.go:12-20).
const classifyDepth = 8

// classify reads a pre-serve or close failure by type and field alone.
//
// Its invariant, over the pre-serve paths, the close paths and server.go's two
// serve-stop classifications: this package calls no method of a value whose
// type it does not own, and hands no such value to standard-library code that
// will. Its exceptions are the calls sanctionedCalls enumerates, each
// unavoidable and each carrying its reason there, safeClose's Close, which the
// one recover contains, among them. An unnamed type is opaque.
func classify(err error) stdFailure {
	var f stdFailure
	for range classifyDepth {
		if err == nil || stdSentinel(err, &f) {
			return f
		}
		wrapped, next := stdWrapped(err)
		if !wrapped {
			stdLeaf(err, &f)
			return f
		}
		if next == nil {
			return f
		}
		err = next
	}
	return f
}

// stdSentinel records a node that IS one of the sentinels this classification
// names, and reports whether it was one. Comparing against a value whose own
// type is comparable never panics: two interface values of different dynamic
// types are unequal without their values being compared.
func stdSentinel(err error, f *stdFailure) bool {
	switch err {
	case net.ErrClosed:
		f.closed = true
	case context.Canceled, context.DeadlineExceeded:
		f.sentinel = err
	case errNoAddr:
		f.noAddr = true
	default:
		return false
	}
	return true
}

// stdWrapped answers the field to read next for a node of a type that wraps
// another error, and reports whether the node was one of those types. A nil
// pointer answers nil, which classify reads as nothing more to classify: a
// typed-nil assertion succeeds (errors/wrap.go:176-186) and dereferencing the
// receiver would be this package's own fault.
func stdWrapped(err error) (wrapped bool, next error) {
	switch e := err.(type) {
	case *net.OpError:
		if e == nil {
			return true, nil
		}
		return true, e.Err
	case *os.SyscallError:
		if e == nil {
			return true, nil
		}
		return true, e.Err
	case *bindError:
		if e == nil {
			return true, nil
		}
		return true, e.cause()
	case *acceptError:
		if e == nil {
			return true, nil
		}
		return true, e.cause()
	}
	return false, nil
}

// stdLeaf records a node of a type this classification names and does not read
// past. A *net.DNSError's UnwrapErr field is the only error net ever puts there
// and it holds a context stop (net/net.go:685-702), so a non-nil field is read
// as "net observed a stop" without comparing or invoking the value it holds.
func stdLeaf(err error, f *stdFailure) {
	switch e := err.(type) {
	case *net.DNSError:
		if e == nil {
			return
		}
		f.dns = true
		if e.UnwrapErr != nil {
			f.sentinel = errNetStop
		}
	case *net.AddrError:
		if e == nil {
			return
		}
		f.addrPhrase = e.Err
	case syscall.Errno:
		f.errno = e
		f.hasErrno = true
	}
}

// closedListenerReason is the ordinary end of an accept and of a serve loop.
const closedListenerReason = "its listener was closed"

// socketPhrase names what a close, an accept or a serve stop failed with, out
// of errnoReasons and in that set's own words. generic names the operation for
// a failure outside the set, so no part of the caller's error is rendered.
func socketPhrase(err error, generic string) string {
	f := classify(err)
	if phrase, ok := errnoPhrase(f); ok {
		return phrase
	}
	if f.closed {
		return closedListenerReason
	}
	return generic
}

// errnoPhrase names a classified errno, when it is one of the set's.
func errnoPhrase(f stdFailure) (string, bool) {
	if !f.hasErrno {
		return "", false
	}
	for _, r := range errnoReasons {
		if r.errno == f.errno {
			return r.phrase, true
		}
	}
	return "", false
}

// errnoReasons is the closed set of socket failures a reported bind, accept,
// close or serve stop names, each with the fixed phrase it displays. Nothing
// outside the set reaches a message: an unrecognised syscall.Errno renders as
// "errno " and its number (syscall/syscall_unix.go:110-117), and a listener
// whose Close answers syscall.Errno(port) would put the caller's own port
// there. It is a slice compared with ==, not a map literal, because two of
// these constants share a number on some platforms and duplicate keys would not
// compile.
var errnoReasons = []struct {
	phrase string
	errno  syscall.Errno
}{
	{"port already in use", syscall.EADDRINUSE},
	{"the address is not available on this host", syscall.EADDRNOTAVAIL},
	{"the address family is not supported", syscall.EAFNOSUPPORT},
	{"permission denied", syscall.EACCES},
	{"the operation is not permitted", syscall.EPERM},
	{"too many open files", syscall.EMFILE},
	{"the host has too many open files", syscall.ENFILE},
	{"no buffer space available", syscall.ENOBUFS},
	{"the host is out of memory", syscall.ENOMEM},
	{"an input or output error", syscall.EIO},
	{"its descriptor is not valid", syscall.EBADF},
	{"its descriptor is not a socket", syscall.ENOTSOCK},
	{"the connection was aborted", syscall.ECONNABORTED},
	{"the connection was reset", syscall.ECONNRESET},
	{"the operation timed out", syscall.ETIMEDOUT},
	{"an argument was invalid", syscall.EINVAL},
}

// ctxStop is a caller context's own stop, read once. Nothing enforces the two
// sentinels the Context interface names (context/context.go:110-116), so Err()
// answers an arbitrary caller error. The read is unguarded and always runs in
// the caller's own goroutine: an Err() that panics panics the caller's own
// Listen or RunWithOps call, where the caller's own recover sees its own value
// and nothing of it was rendered.
func ctxStop(ctx context.Context) error { return ctx.Err() }

// ctxCause is a caller context's cancellation cause, with a cause whose dynamic
// value is a nil pointer dropped: context.Cause reads the caller's own Value and
// Err (context/context.go:289-306), and a stored typed nil panics the traversal
// the docs promise (net/net.go:495-499).
func ctxCause(ctx context.Context) error { return liveCause(context.Cause(ctx)) }

// sentinelCtx is the context the network operation receives. It forwards no
// method: net reads a context from goroutines of its own, where a panic reaches
// the runtime and no recover at the Listen call site can catch it. Its
// onlyValuesCtx.Value consults the parent's Done() from singleflight's
// goroutine while a host name is resolved (net/lookup.go:295-301,330), and its
// resolver builds a *net.DNSError from ctx.Err() and renders that value's
// Error() (net/lookup.go:358, net/net.go:707).
type sentinelCtx struct {
	deadline time.Time
	done     <-chan struct{}
	timed    bool
}

// newSentinelCtx reads the caller's Done and Deadline once, here, in Listen's
// own goroutine: a method that panics panics the caller's own Listen call,
// where its own recover sees its own value and nothing of it was rendered.
func newSentinelCtx(ctx context.Context) sentinelCtx {
	deadline, timed := ctx.Deadline()
	return sentinelCtx{done: ctx.Done(), deadline: deadline, timed: timed}
}

func (c sentinelCtx) Deadline() (time.Time, bool) { return c.deadline, c.timed }
func (c sentinelCtx) Done() <-chan struct{}       { return c.done }

// Value answers nil, so no caller Value reaches net's resolution, and the cost
// is that an httptrace hook no longer observes Listen's own lookup.
func (sentinelCtx) Value(any) any { return nil }

// Err answers the stop the stored channel implies, so net reads a sentinel of
// the standard library's own and never the caller's error value. A deadline
// already passed reads as context.DeadlineExceeded, which is what keeps net
// marking a resolver timeout as a timeout.
func (c sentinelCtx) Err() error {
	select {
	case <-c.done:
		if c.timed && !time.Now().Before(c.deadline) {
			return context.DeadlineExceeded
		}
		return context.Canceled
	default:
		return nil
	}
}

// listenError reports a failed bind as the setting's name and the fixed reason
// cause classifies to. Neither the address nor the cause's own text can appear:
// a miswired setting can hold a credential, net's errors quote the value they
// were given, and a consumer that logs the error would write that credential to
// its log (CWE-532). ctx.Err() decides whether a cause that carries a
// cancellation sentinel is this caller's stop or a resolver's own timeout.
func listenError(ctx context.Context, s ListenSetting, cause error) error {
	stop := ctxStop(ctx)
	f := classify(cause)
	reason, interrupted := bindReason(stop, f)
	chain := cause
	if interrupted {
		// The stop, the filtered application cause and the network failure stay
		// reachable together, which is what docs/server.md promises an
		// interrupted bind carries.
		chain = errors.Join(liveCause(stop), ctxCause(ctx), cause)
	}
	return &bindError{
		msg:         listenMsg(s, reason),
		cause:       func() error { return chain },
		stop:        func() error { return stop },
		interrupted: interrupted,
		wsaInUse:    winsockHost && f.hasErrno && f.errno == errWSAAddrInUse,
	}
}

// listenInterrupted reports a bind this context's cancellation stopped. Its
// caller is the arm that saw ctx end, so no classification of an arbitrary
// cause can misread it. ctx.Err() leads the join, so
// errors.Is(err, context.Canceled) answers on the sentinel rather than on a
// cause the caller chose. Both observations pass through liveCause before they
// enter that join: a caller context answers Err() with any error it likes, and
// a stored typed nil would panic the traversal the docs promise
// (net/net.go:495-499).
func listenInterrupted(ctx context.Context, s ListenSetting) error {
	stop := ctxStop(ctx)
	cause := errors.Join(liveCause(stop), ctxCause(ctx))
	return &bindError{
		msg:         listenMsg(s, interruptedReason),
		cause:       func() error { return cause },
		stop:        func() error { return stop },
		interrupted: true,
	}
}

func listenMsg(s ListenSetting, reason string) string {
	return fmt.Sprintf("httpserver: cannot listen on %s: %s", clean(s.Name), clean(reason))
}

// bindError is the error Listen returns, and the one an ops serve stop returns.
// Its Format method keeps the cause out of every rendering, and the cause sits
// behind a func a reflective field walker cannot call, so neither a %#v nor a
// go-spew-style dump reaches the address. The cause stays reachable through
// Unwrap, so a caller still branches on syscall.EADDRINUSE or reads a
// *net.DNSError out of it.
type bindError struct {
	cause func() error
	// stop answers the caller context's stable Err() as this classification
	// observed it, read only when interrupted holds: CausedByCancellation
	// matches it instead of walking an arbitrary cause, whose tree can hold a
	// typed-nil error that panics on Unwrap (net/net.go:495-499). It is a func
	// for the same reason cause is: nothing enforces the two sentinels the
	// Context interface names (context/context.go:110-116), so a caller's own
	// implementation answers Err() with any error it likes and a plain field
	// would hand that value to a field-walking dumper.
	stop func() error
	msg  string
	// interrupted is set by the one branch that saw ctx end before the listener
	// would have been handed back, so CausedByCancellation reports that ordering
	// instead of matching a cause a failed bind can carry too.
	interrupted bool
	// wsaInUse records a Windows held port at classification, so Is answers
	// shallowly instead of searching an arbitrary cause tree a second time.
	wsaInUse bool
}

func (e *bindError) Error() string { return e.msg }
func (e *bindError) Unwrap() error { return e.cause() }

// stopErr answers the recorded stop. closeFailure and stopError record none, so
// a nil func is the answer "this error is not a context's stop". The value is
// whatever a caller context answered Err() with, so it is compared and never
// invoked on: sameError owns that guard.
func (e *bindError) stopErr() error {
	if e.stop == nil {
		return nil
	}
	return e.stop()
}

// bindNode reports this node as a bind error to CausedByCancellation, which
// must answer every type embedding bindError by the recorded stop rather than by
// Is and Unwrap: a concrete *bindError assertion would miss an embedder and
// read the Winsock alias as a cancellation.
func (e *bindError) bindNode() *bindError { return e }

// Format re-emits the caller's whole format against the message alone, so hex,
// width, precision and quoting all work while no verb or flag can reach the
// address: a string operand has nothing else to render.
func (e *bindError) Format(f fmt.State, verb rune) {
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), e.msg)
}

// Is maps Winsock's WSAEADDRINUSE onto syscall.EADDRINUSE, which
// syscall.Errno.Is does not, so errors.Is(err, syscall.EADDRINUSE) holds on
// Windows too while errors.As still reaches the native code.
func (e *bindError) Is(target error) bool {
	return target == syscall.EADDRINUSE && e.wsaInUse
}

// bindReason names what refused the bind in words the address cannot reach, and
// reports whether a cancellation refused it. stop is the caller's own observed
// cancellation: a resolver's DNS timeout must keep the DNS reason while the
// caller's context is live, which is why the sentinel arm needs both. A
// *net.AddrError's Err field holds a fixed phrase while its Addr field holds the
// value, so only an allowlisted phrase is quoted: net's fake listener builds
// that field from caller text, an os.Stat error's directory name among it
// (net/net_fake.go:156-165).
func bindReason(stop error, f stdFailure) (string, bool) {
	switch {
	case f.noAddr:
		return "no address", false
	case stop != nil && f.sentinel != nil:
		return interruptedReason, true
	case heldPort(f):
		return "port already in use", false
	case f.dns:
		return "the host or port does not resolve", false
	case slices.Contains(addrPhrases, f.addrPhrase):
		return f.addrPhrase, false
	}
	if phrase, ok := errnoPhrase(f); ok {
		return phrase, false
	}
	if f.closed {
		return closedListenerReason, false
	}
	return "the address cannot be bound", false
}

// addrPhrases is the *net.AddrError Err phrases this listen path takes from a
// constant of net's own; others net builds elsewhere, "invalid IP address"
// (net/ip.go:358) among them, fall through to the generic reason. These are
// SplitHostPort's five (net/ipsock.go:167-215), LookupPort's two
// (net/lookup.go:423,431), errNoSuitableAddress (net/ipsock.go:141), the
// listener's dispatch default (net/dial.go:921), the socket-conversion guards
// (net/ipsock_posix.go:182,207,240), the protocol lookup (net/lookup.go:74) and
// the fake listener's port check (net/net_fake.go:114).
var addrPhrases = []string{
	"invalid address family",
	"invalid port",
	"missing ']' in address",
	"missing port in address",
	"no suitable address found",
	"non-IPv4 address",
	"non-IPv6 address",
	"port out of range",
	"too many colons in address",
	"unexpected '[' in address",
	"unexpected ']' in address",
	"unexpected address type",
	"unknown IP protocol specified",
	"unknown network",
}

// CheckListenAddrs refuses, naming both settings and neither value, every pair
// of settings that would bind one socket: the same port as net.Listen resolves
// it (09737 is 9737, http is 80) with the same host, or with either host
// unspecified (empty, 0.0.0.0 or [::], each overlapping every address on its
// port, since on Linux Go's "tcp" [::] listener takes IPv4 too) or a name,
// which may resolve to the other's address. A blank value, a port of 0 and a
// value with no resolvable port pass, the last left to net.Listen. Each value
// is read through ListenAddr. Pass every listener the app opens, once.
func CheckListenAddrs(settings ...ListenSetting) error {
	var spots []listenSpot
	for _, s := range settings {
		if l, ok := parseListen(s); ok {
			spots = append(spots, l)
		}
	}
	var errs []error
	for i, a := range spots {
		for _, b := range spots[i+1:] {
			if a.port == b.port && a.overlaps(b) {
				errs = append(errs, a.clash(b))
			}
		}
	}
	return errors.Join(errs...)
}

type listenSpot struct {
	ip          netip.Addr
	setting     string
	port        int
	unspecified bool
	name        bool
}

func parseListen(s ListenSetting) (listenSpot, bool) {
	addr := ListenAddr(s.Addr, "")
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return listenSpot{}, false
	}
	n, err := net.DefaultResolver.LookupPort(context.Background(), "tcp", port)
	if err != nil || n == 0 {
		return listenSpot{}, false
	}
	l := listenSpot{setting: s.Name, port: n}
	if host == "" {
		l.unspecified = true
		return l, true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		l.name = true
		return l, true
	}
	l.ip = ip.Unmap()
	l.unspecified = l.ip.IsUnspecified()
	return l, true
}

func (a listenSpot) overlaps(b listenSpot) bool {
	return a.unspecified || b.unspecified || a.name || b.name || a.ip == b.ip
}

// clash names both settings and neither value, the port they share included:
// listenError owns why a listen setting's value stays out of an error, and a
// port is a value, since a miswired setting can hold a credential there.
func (a listenSpot) clash(b listenSpot) error {
	msg := fmt.Sprintf("httpserver: %s and %s would listen on one socket: give one of them another port",
		clean(a.setting), clean(b.setting))
	if a.name || b.name {
		msg += ", or set its host as an IP literal, since a host name may resolve to the other's address"
	}
	return errors.New(msg)
}

func clean(v string) string { return textsafe.SanitizeSingleLineBounded(v, maxErrorValue) }
