package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrShutdownGraceExpired marks a Run return whose origin was the shutdown
// grace period running out, so a caller can tell WHICH DeadlineExceeded it is
// holding.
//
// Run's error is one value with two possible origins: a serve error carrying a
// deadline of the caller's own making, or the graceful sequence outliving the
// single shutdown grace. Both can satisfy
// errors.Is(err, context.DeadlineExceeded), and a caller that assumes the
// second is asserting something the value alone cannot prove. A grace-expiry
// return is wrapped so both hold:
//
//	errors.Is(err, httpserver.ErrShutdownGraceExpired) // the origin: the grace ran out
//	errors.Is(err, context.DeadlineExceeded)        // still true, unchanged
//
// The diagnosis itself stays the caller's: naming the grace constant to raise,
// deciding the log level, and choosing the exit code are app policy.
var ErrShutdownGraceExpired = errors.New("httpserver: shutdown grace period expired")

// Default server and shutdown tunables.
const (
	defaultReadHeaderTimeout = 10 * time.Second
	defaultIdleTimeout       = 120 * time.Second
	// defaultMaxHeaderBytes deliberately restates net/http's own 1 MiB default
	// rather than tightening it like the two timeouts above. Shortening a timeout
	// can only end a connection that was already slow or idle, and the symptom is
	// a closed connection; a smaller size cap REJECTS a well-formed request with a
	// 431 the handler never sees, which is both surprising and hard to trace back
	// to a library default. This library's consumers are heterogeneous — some are
	// browser-facing with cookies and large auth headers, some are machine-only
	// APIs — so the right ceiling is per app: assign srv.MaxHeaderBytes.
	defaultMaxHeaderBytes = 1 << 20
	defaultShutdownGrace  = 5 * time.Second
)

// ServerOption configures the *http.Server built by New. Only options that
// add a capability exist; every other field is a plain assignment on the
// returned server (see New).
type ServerOption func(*http.Server)

// WithSlogErrorLog sets http.Server.ErrorLog to forward net/http's own
// connection-level lines, above all "http: Accept error: ...; retrying" (an
// exhausted fd budget), into slog.Default() at level, resolved as each line is
// logged. The level is the caller's: an accept failure is fatal to a probe-only
// service and a degradation to one that retries. Without it, ErrorLog stays
// net/http's standard logger.
func WithSlogErrorLog(level slog.Level) ServerOption {
	return func(s *http.Server) {
		s.ErrorLog = log.New(defaultLogWriter(level), "", 0)
	}
}

// defaultLogWriter writes each log.Logger line to slog.Default() at its level,
// recording the log.Logger caller as the source the way slog.NewLogLogger does.
type defaultLogWriter slog.Level

func (l defaultLogWriter) Write(p []byte) (int, error) {
	ctx, lvl := context.Background(), slog.Level(l)
	h := slog.Default().Handler()
	if !h.Enabled(ctx, lvl) {
		return len(p), nil
	}
	// Skip runtime.Callers, Write, log.(*Logger).output and the Print, Printf
	// or Println that called it.
	var pcs [1]uintptr
	runtime.Callers(4, pcs[:])
	return len(p), h.Handle(ctx, slog.NewRecord(time.Now(), lvl, strings.TrimSuffix(string(p), "\n"), pcs[0]))
}

// New builds an *http.Server for handler with streaming-safe defaults:
// ReadHeaderTimeout 10s (a slowloris guard), IdleTimeout 120s, MaxHeaderBytes
// 1 MiB, and ReadTimeout/WriteTimeout left unset (0) so SSE, WebSocket, and
// other long-lived responses work out of the box. Assign a field of the
// returned server to change a default.
//
// Because ReadTimeout and WriteTimeout are unset by default, only header
// reading is time-bounded (by ReadHeaderTimeout); a slow request BODY is not.
// A non-streaming handler should set srv.ReadTimeout to bound slowloris-style
// slow bodies; WriteTimeout must stay unset for a streaming one, because it
// would cut off an in-progress stream. A streaming handler, which cannot use
// a whole-request timeout, should instead apply per-request deadlines via
// http.ResponseController.SetReadDeadline/SetWriteDeadline. Note that
// MaxBytesReader (see LimitBody) bounds body SIZE, not the time taken to send
// it.
//
// # Fields left to the caller, and one that logs nothing
//
// New returns the *http.Server, so every field is reachable with a plain
// assignment and gets no option here — an option that only assigns a field of
// the value the constructor hands back adds surface and no capability, which
// is why WithSlogErrorLog, which builds a bridge, is the one ServerOption.
// Three fields worth knowing about on Go 1.27:
//
//   - Server.MaxHeaderValueCount caps how many header VALUES a request may
//     carry, defaulting to http.DefaultMaxHeaderValueCount (500). Set it
//     directly: srv.MaxHeaderValueCount = 64. Measured on go1.27.0, and the
//     reason it is called out rather than merely left alone: the 431 is
//     answered BELOW the handler, so a request refused by this cap produces NO
//     access-log line from Logging and NO headers from SecurityHeaders — a
//     refusal class an operator watching httpserver's access log cannot see. Cap
//     header count at a proxy, or alert on the server's own error log, if that
//     matters. (MaxHeaderBytes, which New does set, refuses the same way.)
//   - Server.DisableClientPriority = true restores round-robin HTTP/2 stream
//     scheduling in place of Go 1.27's RFC 9218 client-priority handling. This
//     library expresses no opinion: priority is a property of the workload, not
//     of the plumbing, and New leaves Protocols nil so HTTP/2 arrives
//     only over TLS anyway.
//   - Server.Protocols is nil, which is net/http's default set and does NOT
//     include unencrypted HTTP/2. That is what keeps the ReadHeaderTimeout
//     guard above in force: Go 1.27 clears the header deadline after accepting
//     an unencrypted h2 connection, and that path is unreachable unless a
//     caller opts in by setting Protocols with UnencryptedHTTP2.
func New(handler http.Handler, opts ...ServerOption) *http.Server {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		IdleTimeout:       defaultIdleTimeout,
		MaxHeaderBytes:    defaultMaxHeaderBytes,
	}
	for _, o := range opts {
		if o != nil {
			o(srv)
		}
	}
	return srv
}

// runConfig holds resolved Run configuration.
type runConfig struct {
	preDrain      func(ctx context.Context)
	teardown      func(ctx context.Context)
	serveExit     func(ctx context.Context)
	shutdownGrace time.Duration
}

// RunOption configures Run.
type RunOption func(*runConfig)

// WithShutdownGrace sets how long Run allows for graceful shutdown: the window
// for the pre-drain hook to run, for in-flight requests to finish, and for the
// WithTeardown hook to run. Defaults to 5s.
func WithShutdownGrace(d time.Duration) RunOption {
	return func(c *runConfig) { c.shutdownGrace = d }
}

// WithPreDrain registers a hook Run invokes after ctx is cancelled and
// strictly before srv.Shutdown starts draining in-flight requests. It is the
// place for the release-the-streams phase a graceful stop needs ahead of the
// drain: flip a readiness gate so a load balancer stops routing here, cancel
// the server's BaseContext or shut down an SSE hub so long-lived connections
// end (otherwise Shutdown waits its full grace period for them). fn receives
// a context bounded by the SAME shutdown deadline that Shutdown and
// WithTeardown share; whatever budget it spends is no longer available to
// them. A nil fn is ignored.
func WithPreDrain(fn func(ctx context.Context)) RunOption {
	return func(c *runConfig) {
		if fn != nil {
			c.preDrain = fn
		}
	}
}

// WithTeardown registers the hook Run invokes after srv.Shutdown has drained
// in-flight requests, on the graceful path only: the place to close what the
// handlers used (a store, a hub, a background loop). fn receives a context
// bounded by the same shutdown deadline as WithPreDrain and Shutdown. A nil fn
// is ignored.
func WithTeardown(fn func(ctx context.Context)) RunOption {
	return func(c *runConfig) {
		if fn != nil {
			c.teardown = fn
		}
	}
}

// WithServeExit registers an opt-in teardown hook Run invokes when srv.Serve
// returns on its own — before ctx is ever cancelled — in place of the graceful
// sequence. That covers a fatal serve error (the listener or the accept loop is
// gone) and a Shutdown or Close the caller drove itself outside Run. Exactly
// one of the two paths runs per Run call: with the hook registered, either
// pre-drain -> Shutdown -> teardown ran, or fn did. Without it, Run keeps
// today's behavior of returning the serve error with NEITHER hook invoked, so
// an existing caller sees no change. A nil fn is ignored.
//
// fn receives a context bounded by the shutdown grace period, and gets the
// whole budget: there was no drain to share it with. Run does NOT call
// srv.Shutdown on this path — Serve has already returned and closed the
// listener, so a drain would only spend fn's budget waiting on connections
// whose accept loop is already dead.
//
// WithPreDrain and WithTeardown are NOT reused here, because both are documented
// against a graceful stop that this path is not: ctx is still LIVE (nothing
// cancelled it), and there is no drain for a pre-drain phase to precede. That
// matters for what fn must do — a teardown that waits on a goroutine keyed to
// ctx (a background loop stopped by the same signal context) has to cancel it
// inside fn, by calling the signal context's stop function, or it waits out the
// whole grace for a goroutine nothing has asked to stop. A caller whose
// teardown is cancellation-independent can pass the same function to both:
// Run(ctx, srv, ln, WithTeardown(teardown), WithServeExit(teardown)).
func WithServeExit(fn func(ctx context.Context)) RunOption {
	return func(c *runConfig) {
		if fn != nil {
			c.serveExit = fn
		}
	}
}

// Run serves srv on ln until ctx is cancelled, then shuts down within one
// grace period (WithShutdownGrace): the WithPreDrain hook, srv.Shutdown, then
// the WithTeardown hook, all bounded by the same deadline. When Serve returns
// before ctx is cancelled, only the WithServeExit hook runs. Run returns a
// serve error first, else the shutdown error (see ErrShutdownGraceExpired), and
// treats http.ErrServerClosed as a clean stop. It sets srv.ConnState, calling
// any hook already set first, and closes connections that have sent no request
// once srv.Shutdown starts. Bind ln first so a port-in-use error precedes Run.
// srv and ln must be non-nil; Run panics on either before serving. net/http
// calls ln's own Accept while it serves and its Close during the shutdown, from
// goroutines this call starts, so a panic in either ends the process and is the
// caller's to contain. A RunOption and the WithPreDrain, WithTeardown and
// WithServeExit hooks run in this call's own goroutine, so a panic in one is
// recoverable at the Run call; RunWithOps calls Run in a goroutine of its own,
// where the same panic ends the process. docs/server.md states both boundaries.
func Run(ctx context.Context, srv *http.Server, ln net.Listener, opts ...RunOption) error {
	if srv == nil || ln == nil {
		// Checked here so the panic is the caller's to recover: a nil ln would
		// otherwise panic inside Serve's goroutine and kill the process.
		panic("httpserver: Run needs a non-nil srv and ln")
	}
	c := &runConfig{shutdownGrace: defaultShutdownGrace}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}

	silent := &silentConns{conns: make(map[net.Conn]struct{})}
	callerHook := srv.ConnState
	srv.ConnState = func(conn net.Conn, state http.ConnState) {
		if callerHook != nil {
			callerHook(conn, state)
		}
		silent.track(conn, state)
	}
	srv.RegisterOnShutdown(silent.closeAll)

	serveErr := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		// Compared by identity, because this value reaches the invariant's
		// scope: Serve returns this sentinel bare (net/http/server.go:3562,3581)
		// and every other return is ln's own Accept error
		// (net/http/server.go:3594), whose Is and Unwrap are the caller's code.
		if err == http.ErrServerClosed {
			err = nil
		}
		serveErr <- err
	}()

	select {
	case err := <-serveErr:
		// Serve returned before shutdown was requested (a fatal serve error;
		// ErrServerClosed was already normalized to nil). The graceful sequence
		// does not run here: ctx is still live and the listener is already
		// gone, so neither the pre-drain phase nor a drain has any meaning.
		// Only the opt-in serve-exit hook gets a turn, on its own full grace
		// budget (see WithServeExit).
		if c.serveExit != nil {
			exitCtx, exitCancel := context.WithTimeout(context.Background(), c.shutdownGrace)
			c.serveExit(exitCtx)
			exitCancel()
		}
		return err
	case <-ctx.Done():
	}

	deadline := time.Now().Add(c.shutdownGrace)
	if c.preDrain != nil {
		preCtx, preCancel := context.WithDeadline(context.Background(), deadline)
		c.preDrain(preCtx)
		preCancel()
	}
	shutdownCtx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)

	if c.teardown != nil {
		teardownCtx, teardownCancel := context.WithDeadline(context.Background(), deadline)
		defer teardownCancel()
		c.teardown(teardownCtx)
	}

	// Serve returns ErrServerClosed (normalized to nil) once Shutdown runs. A
	// real serve error takes precedence over the shutdown error.
	if err := <-serveErr; err != nil {
		return err
	}
	return graceExpiryError(shutdownErr)
}

// silentConns holds the connections still in http.StateNew, which
// http.Server.Shutdown counts as active for 5 s
// (https://go.dev/issue/22682), so that shutdown can close them at once.
type silentConns struct {
	conns    map[net.Conn]struct{}
	mu       sync.Mutex
	shutdown bool
}

func (s *silentConns) track(conn net.Conn, state http.ConnState) {
	s.mu.Lock()
	// After closeAll has swept the set, Serve can still report a connection it
	// accepted just before its listener closed.
	lateNew := state == http.StateNew && s.shutdown
	switch {
	case lateNew:
	case state == http.StateNew:
		s.conns[conn] = struct{}{}
	default:
		delete(s.conns, conn)
	}
	s.mu.Unlock()
	if lateNew {
		_ = conn.Close()
	}
}

func (s *silentConns) closeAll() {
	s.mu.Lock()
	s.shutdown = true
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()
	for conn := range conns {
		_ = conn.Close()
	}
}

// graceExpiryError marks a shutdown error that IS the grace period running out,
// so Run's caller can identify that origin with errors.Is instead of inferring
// it from a bare context.DeadlineExceeded (see ErrShutdownGraceExpired).
//
// It is a pure addition to the return contract: the original error stays in the
// chain as the second %w, so every errors.Is / errors.As check a caller already
// performs against it (context.DeadlineExceeded above all) keeps holding, and a
// shutdown error of any other kind, or none, passes through untouched. The
// expiry is read by identity: Shutdown answers this package's own deadline
// context with a bare ctx.Err() (net/http/server.go:3310), while every other
// value it returns is a tracked listener's own Close error
// (net/http/server.go:3283), whose Is and Unwrap are the caller's code.
func graceExpiryError(shutdownErr error) error {
	if shutdownErr != context.DeadlineExceeded {
		return shutdownErr
	}
	return fmt.Errorf("%w: %w", ErrShutdownGraceExpired, shutdownErr)
}

// AwaitDone blocks until done is closed or ctx expires, and reports whether
// done closed in time. It is the bounded WAIT a teardown needs, not the
// teardown itself: shutdown teardown bodies stay app-owned, and so does every
// policy around the result — what to log, at which level, whether to name the
// grace constant, whether to count it.
//
// It deliberately creates NO timeout of its own and logs nothing. Run hands
// the WithTeardown hook a context carrying whatever remains of the ONE
// shutdown grace after the pre-drain phase and the HTTP drain have spent
// their share, so a fresh deadline invented here would hand the teardown a
// budget the shutdown sequence does not actually have.
//
// The post-expiry recheck is the reason this is worth sharing. A drain that
// consumed the whole grace hands the teardown an ALREADY-EXPIRED context, and a
// select whose cases are both ready picks pseudo-randomly — so the naive
// two-case select reports a goroutine that DID finish as still running a
// fraction of the time, turning a clean drain into a spurious warning. After
// ctx fires, AwaitDone re-checks done and only then reports false.
//
// A nil done channel never becomes ready, so the wait is then bounded by ctx
// alone.
func AwaitDone(ctx context.Context, done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-ctx.Done():
	}
	// ctx has expired, but both cases above may have become ready together, in
	// which case the select's choice was arbitrary. Completion wins: a teardown
	// that finished exactly as the budget ran out finished.
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// CausedByCancellation reports whether err is the observable form of THIS
// context's cancellation. A true answer needs ctx ended at query time and err
// carrying ctx's stable Err() or its cancellation cause; an interrupted Listen
// answers for its own subtree from what that bind recorded at the handoff. A
// nil ctx, a nil err or a live ctx report false. The answer is ORDERING, never
// causation; docs/server.md has the rationale.
func CausedByCancellation(ctx context.Context, err error) bool {
	if ctx == nil || err == nil {
		return false
	}
	stop := ctx.Err()
	if stop == nil {
		return false
	}
	// Both observations are taken once, here, in the caller's own goroutine:
	// context.Cause reads the caller's Value and Err (context/context.go:289-306),
	// so a second read could answer differently and a panic there belongs to the
	// caller's own call.
	return carriesStop(err, stop, context.Cause(ctx))
}

// carriesStop reads err instead of calling errors.Is, because a bind error
// answers for its own subtree only: Listen records whether a cancellation
// stopped the bind, and a bind that failed on its own carries a cause that can
// hold the very sentinel the cancellation cause holds. Every branch of a join is
// read, so one branch never settles another's. A node whose dynamic value is a
// nil pointer carries no stop, so the descent answers false there rather than
// reading a receiver that cannot be read.
func carriesStop(err, stop, cause error) bool {
	if err == nil || liveCause(err) == nil {
		return false
	}
	if bind, ok := err.(interface{ bindNode() *bindError }); ok {
		return bindCarriesStop(err, bind.bindNode(), stop, cause)
	}
	if sameError(err, stop) || sameError(err, cause) {
		return true
	}
	return slices.ContainsFunc(stdChildren(err), func(e error) bool { return carriesStop(e, stop, cause) })
}

// bindCarriesStop answers a bind error node for its whole subtree: node being
// one of the context's two observations, else the cancellation the bind
// recorded. node is the error the descent reached, not the embedded record, so
// a type embedding bindError is compared as the value a caller cancelled with.
// bindError.Is is not consulted, since its WSAEADDRINUSE alias would read a
// native Windows 10048 bind failure as a context cancelled with the portable
// syscall.EADDRINUSE; and the recorded stop is compared, never invoked on,
// because it is whatever value a caller context answered Err() with.
func bindCarriesStop(node error, bind *bindError, stop, cause error) bool {
	if sameError(node, stop) || sameError(node, cause) {
		return true
	}
	if !bind.interrupted {
		return false
	}
	recorded := bind.stopErr()
	return sameError(recorded, stop) || sameError(recorded, cause)
}

// stdWrappers are the dynamic types of the error wrappers this package itself
// builds: fmt's single- and multi-%w wrappers and errors.Join's. They are
// captured from the standard library's own constructors, so stdChildren's
// Unwrap is always a standard-library method.
var stdWrappers = []reflect.Type{
	reflect.TypeOf(fmt.Errorf("%w", errNoAddr)),
	reflect.TypeOf(fmt.Errorf("%w %w", errNoAddr, errNoAddr)),
	reflect.TypeOf(errors.Join(errNoAddr, errNoAddr)),
}

// stdChildren answers the children of one of those wrappers, and no children
// for anything else, so the descent never invokes a caller's Unwrap. A
// standard-library wrapper cannot cycle, since each one is a fresh allocation
// holding what it was given, so the descent needs neither cycle detection nor a
// depth budget.
func stdChildren(err error) []error {
	if !slices.Contains(stdWrappers, reflect.TypeOf(err)) {
		return nil
	}
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		return u.Unwrap()
	case interface{ Unwrap() error }:
		if inner := u.Unwrap(); inner != nil {
			return []error{inner}
		}
	}
	return nil
}

// sameError compares err with target as errors.Is does, guarded by the
// comparability of target's dynamic VALUE: reflect.Type.Comparable answers for
// the static type, so a comparable struct type holding an uncomparable field
// passes that guard and then panics on == (reflect/value.go:3302-3334).
func sameError(err, target error) bool {
	return reflect.ValueOf(target).Comparable() && err == target
}

// liveCause drops a cancellation cause whose dynamic value is a nil pointer, so
// the errors this package builds around one stay walkable: errors.Is calls
// Unwrap on every node (errors/wrap.go:62-64) and a typed nil's Unwrap
// dereferences its receiver (net/net.go:499). A nil cause reaches
// reflect.ValueOf as an invalid Value and falls through unchanged.
func liveCause(err error) error {
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return err
}
