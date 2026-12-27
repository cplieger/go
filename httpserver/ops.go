package httpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The ops listener's fixed tunables. Its three routes each answer one short
// response, so the whole request is bounded, unlike New's streaming-safe
// defaults.
const (
	opsReadTimeout  = 10 * time.Second
	opsWriteTimeout = 30 * time.Second
	// opsShutdownGrace starts only once every product listener has drained,
	// so it adds to their grace and stays short.
	opsShutdownGrace = time.Second
)

// maxErrorValue bounds a configured value quoted in an error.
const maxErrorValue = 64

// OpsConfig configures ListenOps.
type OpsConfig struct {
	// Metrics answers GET /metrics; required.
	Metrics http.Handler
	// Healthz answers GET /healthz; required.
	Healthz http.Handler
	// Readyz answers GET /readyz; required. It answers 200 once the app's own
	// prerequisites are open and, where the app has one, its product listener
	// serves, and 503 again from that listener's pre-drain hook, because the
	// drain stops it serving while this listener still answers. An app with
	// nothing to wait on answers 200. It never fails because an upstream the
	// app calls is unreachable: a probe that tracks an upstream flaps on an
	// outage the app cannot fix and takes the app out of service for someone
	// else's failure.
	Readyz http.Handler
	// Errors writes every refusal. A nil Errors writes WriteError's envelope
	// with the Host's policy's remediation (HostsSetting's, or the one
	// HostPolicy returns); a non-nil one is called as given and takes its
	// host_not_allowed sentence from HostRefusalSpecs.
	Errors ErrorResponder
	// HostPolicy, when set, is called on each request, concurrently, for the
	// policy its Host is checked against in place of Hosts, even one parsed
	// from no non-blank entry: a refusal answers host_not_allowed through
	// Errors and logs through the policy's logger. A nil return lists nothing.
	// Setting it beside a non-blank Hosts fails ListenOps.
	HostPolicy func() *HostPolicy
	// Logger takes the access lines, refusals and recovered panics, except a
	// HostPolicy's host refusals, which log through that policy's logger; nil
	// is slog.Default() as it is when each line is logged.
	Logger *slog.Logger
	// Setting names the setting Addr came from ("OPS_LISTEN_ADDR") in errors.
	Setting string
	// HostsSetting names the setting Hosts came from ("ALLOWED_HOSTS") in
	// ListenOps' Warn line and errors about Hosts and in the refusal's
	// remediation, as ParseHostSetting does; blank is "OpsConfig.Hosts" in
	// the Warn line and CodeSpecs' sentence in the refusal.
	HostsSetting string
	// Addr is read through ListenAddr; blank opens nothing.
	Addr string
	// Hosts are the names with a dot the listener answers to. An IP address
	// and a name without a dot, such as localhost or a container's, need no
	// entry. An entry no Host can match is dropped, and ListenOps logs its
	// position, counting from 1, at Warn and starts with the check active.
	Hosts []string
}

// Ops is a bound ops listener. Serve it with RunWithOps.
type Ops struct {
	srv     *http.Server
	ln      net.Listener
	logger  *slog.Logger
	release func() bool
	cause   func() error
	// listenErr reads the listen context's stable Err(), the only part of that
	// context's outcome a message or a log line may be derived from: its cause
	// is an arbitrary caller error (context/context.go:269-306).
	listenErr func() error
	// closeLn is the one close of ln, shared with the AfterFunc callback: a
	// second Close loses internal/poll's increfAndClose and answers net.ErrClosed
	// while the first is still unblocking I/O (internal/poll/fd_unix.go:91-118).
	closeLn func() error
	setting string
	claimed atomic.Bool
}

// ListenOps binds the ops listener with Listen, Setting naming Addr, before it
// returns: GET and HEAD on /healthz, /readyz and /metrics only, under
// WithProbeLogLevel and Recoverer, with a 10 s read and 30 s write timeout, and
// refusals through Errors. It answers an IP address, a name without a dot, and
// a name with one that HostPolicy or Hosts lists. A nil handler, or HostPolicy
// beside a non-blank Hosts, is an error even with the listener off. The listener
// closes when ctx ends before RunWithOps takes it. docs/server.md has the rest.
func ListenOps(ctx context.Context, c OpsConfig) (*Ops, error) {
	if c.Metrics == nil || c.Healthz == nil || c.Readyz == nil {
		return nil, errors.New("httpserver: ListenOps needs non-nil Metrics, Healthz and Readyz handlers")
	}
	if c.HostPolicy != nil && slices.ContainsFunc(c.Hosts, func(h string) bool { return !blankName(h) }) {
		return nil, fmt.Errorf("httpserver: OpsConfig.HostPolicy and OpsConfig.Hosts%s are both set; set one", hostsFrom(c.HostsSetting))
	}
	addr := ListenAddr(c.Addr, "")
	if addr == "" {
		return &Ops{}, nil
	}
	errs := c.Errors
	if errs == nil {
		errs = WriteError
	}
	var hostCheck Middleware
	if c.HostPolicy != nil {
		hostCheck = liveHostCheck(c.HostPolicy, c.Errors, c.Logger)
	} else {
		hosts := opsHostPolicy(c.HostsSetting, c.Hosts, c.Logger)
		hostCheck = liveHostCheck(func() *HostPolicy { return hosts }, c.Errors, c.Logger)
	}
	ln, err := Listen(ctx, ListenSetting{Name: c.Setting, Addr: addr})
	if err != nil {
		return nil, err
	}
	srv := New(Chain(opsRoutes(c.Metrics, c.Healthz, c.Readyz, errs),
		Logging(WithLogger(c.Logger), WithProbeLogLevel("/healthz", "/readyz", "/metrics")),
		Recoverer(WithRecoverLogger(c.Logger), WithRecoverResponder(errs)),
		hostCheck))
	srv.ReadTimeout = opsReadTimeout
	srv.WriteTimeout = opsWriteTimeout
	var once sync.Once
	var closeErr error
	closeOps := func() error {
		once.Do(func() { closeErr = safeClose(ln) })
		return closeErr
	}
	return &Ops{
		srv:       srv,
		ln:        ln,
		logger:    c.Logger,
		setting:   c.Setting,
		release:   context.AfterFunc(doneCtx{done: ctx.Done()}, func() { _ = closeOps() }),
		cause:     func() error { return ctxCause(ctx) },
		listenErr: func() error { return ctxStop(ctx) },
		closeLn:   closeOps,
	}, nil
}

// doneCtx is the context the listener's cancellation watcher registers against.
// It holds the caller context's Done channel, read once in ListenOps's own
// goroutine, and answers every other method from the package's own values, so
// the watcher goroutine calls nothing the caller wrote: a panic there reaches
// the runtime, which renders the payload and ends the process
// (runtime/panic.go:723-724), where no recover at the caller's call site can
// catch it.
type doneCtx struct{ done <-chan struct{} }

func (doneCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c doneCtx) Done() <-chan struct{}     { return c.done }
func (doneCtx) Value(any) any               { return nil }

// Err answers the package's own sentinel once done is closed, which
// context.AfterFunc's registration needs: an already-done parent reaches
// cancelCtx.cancel, which panics on a nil error (context/context.go:326-330).
func (c doneCtx) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

// Addr returns the bound address, which names the port the kernel chose for a
// ":0" address, or nil when the listener is off.
func (o *Ops) Addr() net.Addr {
	if o == nil || o.ln == nil {
		return nil
	}
	return o.ln.Addr()
}

// opsHostPolicy is the ops listener's host policy parsed from Hosts, which
// setting names, logging the dropped entries' positions counting from 1,
// since ListenOps returns no refusals.
func opsHostPolicy(setting string, hosts []string, logger *slog.Logger) *HostPolicy {
	p, refused := ParseHostSetting(setting, hosts, WithHostAllowlistLogger(logger))
	if len(refused.Setting) > 0 {
		label := setting
		if blankName(setting) {
			label = "OpsConfig.Hosts"
		}
		orDefault(logger).Warn("httpserver: dropped the ops host entries no Host can match; the Host check stays active", "setting", label, "positions", loggedPositions(refused.Setting))
	}
	return p
}

// hostsFrom names the setting Hosts came from, when there is one.
func hostsFrom(setting string) string {
	if blankName(setting) {
		return ""
	}
	return fmt.Sprintf(" (from %s)", setting)
}

// liveHostCheck checks each request's Host against policy's answer as an
// active policy, so an answer parsed from no entry still refuses a rebinding
// Host, and refuses through errs, or the policy's own envelope when errs is
// nil. A Host opsDirectHost holds passes whatever the answer. A nil answer
// stands in as a policy that lists nothing and logs to logger.
func liveHostCheck(policy func() *HostPolicy, errs ErrorResponder, logger *slog.Logger) Middleware {
	closed := &HostPolicy{logger: logger}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := cmp.Or(policy(), closed)
			if opsDirectHost(r.Host) || p.admits(r) {
				next.ServeHTTP(w, r)
				return
			}
			p.LogRefusal(r)
			p.refuse(w, r, errs)
		})
	}
}

// opsDirectHost reports whether hostport needs no list on the ops listener: an
// IP address, or a name with no dot in it, such as localhost or a container's.
// A page that rebinds its name stands under a public domain, which has a dot.
func opsDirectHost(hostport string) bool {
	canon := wireAuthority(hostport)
	return ipLiteralHost(hostport, canon) || canon != "" && !strings.Contains(hostport, ".")
}

func opsRoutes(metrics, healthz, readyz http.Handler, errs ErrorResponder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var h http.Handler
		switch r.URL.Path {
		case "/metrics":
			h = metrics
		case "/healthz":
			h = healthz
		case "/readyz":
			h = readyz
		default:
			errs(w, r, http.StatusNotFound, "not_found", "not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			errs(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Served is a product listener RunWithOps serves with Run and Options.
type Served struct {
	Server   *http.Server
	Listener net.Listener
	Options  []RunOption
}

// checkServed refuses a Served RunWithOps cannot serve. It panics in the
// caller's own goroutine, where the panic is recoverable: a nil Listener would
// otherwise panic inside Serve's goroutine and kill the process.
func checkServed(served []Served) {
	for i, s := range served {
		if s.Server == nil || s.Listener == nil {
			panic(fmt.Sprintf("httpserver: RunWithOps needs a non-nil Server and Listener in served[%d]", i))
		}
	}
}

// RunWithOps serves every Served with Run, and ops beside them, until ctx ends
// or one fails, which stops the rest, and joins every error. The ops listener
// stops only after every product Run has returned, within its own 1 s grace.
// Either side may be empty; with neither it returns nil. It owns every
// listener given, and closes those it will not serve: when ListenOps's context
// ended first (an error only while ctx is live, else nil with a Warn line) and
// on a second call for an Ops already served. It panics on a Served with a nil
// Server or Listener. docs/server.md has the rest.
func RunWithOps(ctx context.Context, ops *Ops, served ...Served) error {
	checkServed(served)
	on := ops != nil && ops.ln != nil
	if on {
		if !ops.claimed.CompareAndSwap(false, true) {
			return errors.Join(closeServed(served), errors.New("httpserver: RunWithOps already served this Ops"))
		}
		// A parent closes Done before it cancels its children (context/context.go:562-573),
		// so a goroutine woken by it can win the AfterFunc's once on an ended context:
		// the listen context is reread where ownership of the listener passes here.
		if !ops.release() || ops.listenErr() != nil {
			return errors.Join(closeFailure(ops.setting, ops.closeLn()), closeServed(served), ops.closedBeforeServing(ctx))
		}
	} else if len(served) == 0 {
		return nil
	}

	// Both parents are this package's own: context.WithCancel's propagateCancel
	// goroutine calls its parent's Done, Err and Value (context/context.go:523-526),
	// where a caller context's panic escapes every recover here. Run reads only
	// Done, so doneCtx carries everything either side needs.
	productCtx, stopProducts := context.WithCancel(doneCtx{done: ctx.Done()})
	defer stopProducts()
	opsCtx, stopOps := context.WithCancel(context.Background())
	defer stopOps()
	opsDone := make(chan error, 1)
	if on {
		go func() {
			// Close the probes before stopping the products: Close ends their
			// connections and starts cancelling their request contexts, but does
			// not wait for their handlers.
			opsDone <- run(opsCtx, ops.srv, ops.ln, ops.setting, WithShutdownGrace(opsShutdownGrace),
				WithServeExit(func(context.Context) { ops.cutProbes(); stopProducts() }))
		}()
	}
	errs := make([]error, len(served), len(served)+1)
	var wg sync.WaitGroup
	for i, s := range served {
		wg.Go(func() {
			errs[i] = run(productCtx, s.Server, s.Listener, servedSubject(i), s.Options...)
			stopProducts()
		})
	}
	if len(served) == 0 {
		<-productCtx.Done()
	}
	wg.Wait()
	if on {
		stopOps()
		errs = append(errs, ops.stopped(<-opsDone))
	}
	return errors.Join(errs...)
}

func closeServed(served []Served) error {
	errs := make([]error, 0, len(served))
	for i, s := range served {
		errs = append(errs, closeFailure(servedSubject(i), safeClose(s.Listener)))
	}
	return errors.Join(errs...)
}

// servedSubject names served[i]'s listener in its errors.
func servedSubject(i int) string { return fmt.Sprintf("the listener of Served %d", i) }

// errClosePanicked stands in for a Close that panicked, errCloseAbandoned for
// one that ended without returning, and errCloseTimedOut for one still running
// at closeWait. Each names an event the package observed in place of an error
// the caller's Close would have given it; the panic value is the caller's own
// data, so it is dropped. Each reason is a constant, so closeReason renders it
// without calling Error on anything.
const (
	closePanickedReason  = "closing it panicked"
	closeAbandonedReason = "closing it did not finish"
	closeTimedOutReason  = "closing it did not finish in time"
)

var (
	errClosePanicked  = errors.New(closePanickedReason)
	errCloseAbandoned = errors.New(closeAbandonedReason)
	errCloseTimedOut  = errors.New(closeTimedOutReason)
)

// closeWait bounds how long safeClose waits for one Close. Closing a listener
// is a syscall, so a second is four orders of magnitude more than the work
// takes, and a Close still running then is code that will not return: waiting
// on it parks RunWithOps and the shared sync.Once of ListenOps for the life of
// the process. It is a var so the test for the bound does not take a second.
var closeWait = time.Second

// safeClose closes one listener in a worker, because Close is code the caller
// wrote. The result starts as a failure and travels by channel, so a Close that
// panics, one that calls runtime.Goexit, which no recover catches
// (runtime/panic.go:672-674), and one that never returns all leave a failed
// result: the shared sync.Once in ListenOps cannot publish a false nil, the
// owner is released at closeWait, and the listeners after this one are still
// closed.
func safeClose(ln net.Listener) error {
	result := make(chan error, 1)
	go func() {
		err := errCloseAbandoned
		defer func() { result <- err }()
		defer func() {
			if recover() != nil {
				err = errClosePanicked
			}
		}()
		err = ln.Close()
	}()
	t := time.NewTimer(closeWait)
	defer t.Stop()
	select {
	case err := <-result:
		return err
	case <-t.C:
		return errCloseTimedOut
	}
}

// closeFailure reports a listener RunWithOps owns that would not close. subject
// says which one, so a join over several listeners is actionable, and it holds
// neither host nor port: net wraps a close failure in a *net.OpError whose text
// quotes the bound address (net/tcpsock.go:396-404). The close error itself is
// opaque, classified against a closed set and never rendered, because a
// listener's Close answers whatever the caller wrote. A result that is solely
// an already-closed condition is not a failure, which is the answer for a
// second RunWithOps call and for a product listener the caller closed itself.
func closeFailure(subject string, err error) error {
	if err == nil || closedOnly(err) {
		return nil
	}
	return closeError(subject, err)
}

// closeError is closeFailure's error, which reports an already-closed listener
// too.
func closeError(subject string, err error) error {
	return &bindError{
		msg:   fmt.Sprintf("httpserver: %s could not be closed: %s", clean(subject), clean(closeReason(err))),
		cause: func() error { return err },
	}
}

// closeReason names a close failure. A Close that panicked, ended without
// returning or was still running at closeWait left no error of its own to
// classify, so the package's own sentinel names the event it observed instead.
func closeReason(err error) string {
	switch err {
	case errClosePanicked:
		return closePanickedReason
	case errCloseAbandoned:
		return closeAbandonedReason
	case errCloseTimedOut:
		return closeTimedOutReason
	}
	return socketPhrase(err, "the close failed")
}

// closedOnly reports err as an already-closed condition and nothing else:
// net.ErrClosed itself, or the *net.OpError or *os.SyscallError shape net
// returns for a second close (net/tcpsock.go:396-404). A close error of any
// other type is opaque and reported with the generic reason, because hiding a
// real cleanup failure is worse than reporting a benign one.
func closedOnly(err error) bool { return classify(err).closed }

// safeAccept hands srv.Serve a listener whose accept and close failures carry
// subject and no address. net/http logs a temporary accept error itself,
// through the standard logger when ErrorLog is nil
// (net/http/server.go:3583-3594), srv.Shutdown returns a close error
// (net/http/server.go:3354-3361), and net wraps either failure in a
// *net.OpError quoting the bound address (net/tcpsock.go:383-404).
func safeAccept(ln net.Listener, subject string) net.Listener {
	return &safeAcceptListener{Listener: ln, subject: subject}
}

type safeAcceptListener struct {
	net.Listener
	subject string
}

func (l *safeAcceptListener) Close() error {
	if err := l.Listener.Close(); err != nil {
		return closeError(l.subject, err)
	}
	return nil
}

func (l *safeAcceptListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		return c, nil
	}
	e := &acceptError{}
	e.msg = fmt.Sprintf("httpserver: %s could not accept a connection: %s", clean(l.subject), clean(socketPhrase(err, "the accept failed")))
	e.cause = func() error { return err }
	if ne, ok := err.(net.Error); ok {
		e.timeout = ne.Timeout()
		//nolint:staticcheck // Temporary is what net/http's retry arm asks (net/http/server.go:3583); dropping it would end the serve loop on a recoverable accept failure.
		e.temporary = ne.Temporary()
	}
	return nil, e
}

// acceptError keeps bindError's rendering, so no verb and no field walker
// reaches the address, while answering net.Error as the wrapped failure did:
// net/http retries a temporary accept error and returns on any other.
type acceptError struct {
	bindError
	timeout   bool
	temporary bool
}

func (e *acceptError) Timeout() bool { return e.timeout }

func (e *acceptError) Temporary() bool { return e.temporary }

// stopped turns the ops Run's result into RunWithOps's: a grace expiry closes
// the connections it left and is warned about, never returned. Neither the
// warning nor the error carries the bound address or its port, which Setting
// is the operator's own name for: Setting's value can hold a credential, the
// port can itself be that credential, and an operator who needs the address
// reads it in their own configuration.
func (o *Ops) stopped(err error) error {
	if err == nil {
		return nil
	}
	_, drainErr := runErrorParts(err)
	if graceExpired(err) || drainErr == context.DeadlineExceeded {
		o.cutProbes()
		orDefault(o.logger).Warn("httpserver: ops requests still in flight at the end of the ops listener's grace were cut off",
			"setting", o.setting, "grace", opsShutdownGrace.String())
		if drainErr == nil {
			return nil
		}
	}
	return stopError(o.setting, err)
}

// cutProbes closes every ops connection, ending each probe still running and
// its request context.
func (o *Ops) cutProbes() { _ = o.srv.Close() }

// joinType is errors.Join's dynamic type, the one runError joins with.
var joinType = reflect.TypeOf(errors.Join(errNoAddr))

// runErrorParts splits the serve and shutdown errors runError joined, and
// answers any other result as the first alone.
func runErrorParts(err error) (serveErr, shutdownErr error) {
	if reflect.TypeOf(err) == joinType {
		if parts := stdChildren(err); len(parts) == 2 {
			return parts[0], parts[1]
		}
	}
	return err, nil
}

// graceExpired reports the ops Run's result as the grace expiry Run reports. It
// is found by identity through the standard library's own wrappers alone, which
// is every wrapper on this path, so no method of a value this package did not
// build is invoked.
func graceExpired(err error) bool {
	if err == ErrShutdownGraceExpired {
		return true
	}
	return slices.ContainsFunc(stdChildren(err), graceExpired)
}

// stopError reports an ops serve loop that ended in a failure as the setting's
// name and the fixed reason its serve error classifies to. The cause stays
// reachable through Unwrap but out of every rendering, as Listen's error is: net
// wraps an accept failure in a *net.OpError whose text quotes the address the
// listener is bound to, and that address is Setting's value, whose port can
// itself be the credential a miswiring put there (CWE-532).
func stopError(setting string, cause error) error {
	serveErr, _ := runErrorParts(cause)
	return &bindError{
		msg:   fmt.Sprintf("httpserver: %s stopped: %s", clean(setting), clean(socketPhrase(serveErr, "the serve loop failed"))),
		cause: func() error { return cause },
	}
}

// closedBeforeServing answers an ops listener whose context ended before
// RunWithOps took it. A stop that ended ctx too is a requested stop, so it
// warns the listen context's own fixed reason and answers nil: every RunWithOps
// caller that passes one signal context to both calls has that window, so no
// caller should have to tell a stop from a failure with an errors.Is arm. A
// live ctx means ListenOps's context alone ended, which is what the error is
// for.
func (o *Ops) closedBeforeServing(ctx context.Context) error {
	stop := o.listenErr()
	reason := closedReason(stop)
	if ctxStop(ctx) != nil {
		orDefault(o.logger).Warn("httpserver: the ops listener closed before it was served; the run context has ended",
			"setting", o.setting, "reason", reason)
		return nil
	}
	// The cause is read inside RunWithOps's own call and stored as a value: a func
	// reading it later would run context.Cause on the caller's context in the
	// goroutine that unwraps this error, the one place docs/server.md promises it cannot.
	cause := o.cause()
	return &bindError{
		msg:         fmt.Sprintf("httpserver: %s closed before serving: %s", clean(o.setting), reason),
		cause:       func() error { return cause },
		stop:        func() error { return stop },
		interrupted: true,
	}
}

// closedReason names what ended the listen context, from its stable Err()
// alone and out of a closed set: context.Cause returns an arbitrary caller
// error (context/context.go:269-306), slog renders an error attribute through
// its Error method or a LogValuer (log/slog/json_handler.go:128-134), and %w
// renders it into the message (fmt/errors.go:35-49), so a cause that carries a
// credential would reach a log either way. The switch compares values rather
// than calling errors.Is, which would unwrap a custom context's error.
func closedReason(err error) string {
	switch err {
	case context.Canceled:
		return "its context was cancelled"
	case context.DeadlineExceeded:
		return "its context's deadline passed"
	}
	return "its context ended"
}
