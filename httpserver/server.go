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
// logged. A line quoting bytes a peer sent (a bad HTTP/2 preface, a failed TLS
// handshake's reason) keeps the remote address and logs the quoted part's
// length instead. Without it, ErrorLog stays net/http's standard logger.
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
	return len(p), h.Handle(ctx, slog.NewRecord(time.Now(), lvl, redactPeerBytes(strings.TrimSuffix(string(p), "\n")), pcs[0]))
}

// The two ErrorLog lines that quote peer bytes: readPreface's bogus greeting
// (net/http/internal/http2/server.go) and conn.serve's handshake failure
// (net/http/server.go), whose crypto/tls reason can quote the client's offer.
// plaintextReason is net/http's own constant for that line, carrying no peer
// bytes.
const (
	prefaceLine     = "http2: server: error reading preface from client "
	bogusGreeting   = ": bogus greeting "
	handshakeLine   = "http: TLS handshake error from "
	plaintextReason = "client sent an HTTP request to an HTTPS server"
)

// redactPeerBytes replaces the peer-quoted part of a preface or handshake line
// with its byte length, keeping the remote address, and returns any other line
// unchanged.
func redactPeerBytes(line string) string {
	if rest, ok := strings.CutPrefix(line, prefaceLine); ok {
		if addr, quoted, ok := strings.Cut(rest, bogusGreeting); ok {
			return fmt.Sprintf("%s%s: bogus greeting of %d bytes (redacted)", prefaceLine, addr, len(quoted))
		}
	}
	if rest, ok := strings.CutPrefix(line, handshakeLine); ok {
		if addr, reason, ok := strings.Cut(rest, ": "); ok && reason != plaintextReason {
			return fmt.Sprintf("%s%s: reason of %d bytes (redacted)", handshakeLine, addr, len(reason))
		}
	}
	return line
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

// WithShutdownGrace sets how long Run allows for shutdown: the window for the
// pre-drain hook to run, for in-flight requests to finish, and for the
// WithTeardown or WithServeExit hook to run. Defaults to 5s.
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

// WithServeExit registers the teardown Run invokes in place of the graceful
// sequence when srv.Serve returns before ctx is cancelled: a fatal serve error,
// or a Shutdown or Close the caller drove. Run drains with srv.Shutdown first,
// so fn waits, within the grace it shares, for every in-flight handler but those
// on hijacked connections or on ones the caller's own Close already shut. ctx is
// still live, so a teardown waiting on a goroutine ctx stops must cancel it
// itself; one that does not can go to both: Run(ctx, srv, ln,
// WithTeardown(td), WithServeExit(td)). A nil fn is ignored.
func WithServeExit(fn func(ctx context.Context)) RunOption {
	return func(c *runConfig) {
		if fn != nil {
			c.serveExit = fn
		}
	}
}

// Run serves srv on ln until ctx is cancelled, then runs the WithPreDrain hook,
// srv.Shutdown and the WithTeardown hook within one grace (WithShutdownGrace).
// When Serve returns first, srv.Shutdown and the WithServeExit hook run instead.
// Run returns a serve error joined with any shutdown error, else the shutdown
// error (see ErrShutdownGraceExpired); http.ErrServerClosed is a clean stop. It
// wraps srv.ConnState and closes connections that sent no request once Shutdown
// starts. srv and ln must be non-nil, or Run panics. Options and hooks run on the
// caller's goroutine; a panic in ln's methods ends the process (docs/server.md).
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

	var err error
	serveReturned := false
	select {
	case err = <-serveErr:
		serveReturned = true
	case <-ctx.Done():
	}

	deadline := time.Now().Add(c.shutdownGrace)
	bounded := func(fn func(context.Context)) {
		if fn != nil {
			fnCtx, fnCancel := context.WithDeadline(context.Background(), deadline)
			defer fnCancel()
			fn(fnCtx)
		}
	}
	// A returned Serve has dropped only its listener: the connections it
	// accepted keep running their handlers, so the drain precedes either hook.
	after := c.serveExit
	if !serveReturned {
		bounded(c.preDrain)
		after = c.teardown
	}
	shutdownCtx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	bounded(after)

	if !serveReturned {
		// Serve returns ErrServerClosed (normalized to nil) once Shutdown runs.
		err = <-serveErr
	}
	return runError(err, shutdownErr)
}

// runError reports both of Run's errors. The grace-expiry mark goes only on a
// shutdown error that stands alone, so errors.Is(err, ErrShutdownGraceExpired)
// never reads a serve failure as a slow stop.
func runError(serveErr, shutdownErr error) error {
	switch {
	case serveErr == nil:
		return graceExpiryError(shutdownErr)
	case shutdownErr == nil:
		return serveErr
	}
	return errors.Join(serveErr, shutdownErr)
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
