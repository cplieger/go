package httpserver_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

func TestNew_defaults(t *testing.T) {
	h := http.NewServeMux()
	srv := httpserver.New(h)

	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 1<<20)
	}
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0 (streaming-safe)", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 (streaming-safe)", srv.WriteTimeout)
	}
	if srv.Handler != h {
		t.Error("Handler was not set to the provided handler")
	}
}

func TestNew_nilOptionIgnored(t *testing.T) {
	srv := httpserver.New(nil, nil) // must not panic
	if srv == nil {
		t.Fatal("New returned nil")
	}
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want default 10s", srv.ReadHeaderTimeout)
	}
}

// runAndShutdown starts Run on a fresh loopback listener, confirms it serves a
// request, cancels the context, and returns Run's result. It fails the test if
// the WithTeardown hook was not called.
func runAndShutdown(t *testing.T, opts ...httpserver.RunOption) error {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var shutdownCalled atomic.Bool
	srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		all := append([]httpserver.RunOption{httpserver.WithTeardown(func(context.Context) { shutdownCalled.Store(true) })}, opts...)
		done <- httpserver.Run(ctx, srv, ln, all...)
	}()

	addr := ln.Addr().String()
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/")
	if err != nil {
		cancel()
		t.Fatalf("get while serving: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("serving status = %d, want 200", resp.StatusCode)
	}

	cancel()
	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
	if !shutdownCalled.Load() {
		t.Error("the WithTeardown hook was not called during graceful shutdown")
	}
	return runErr
}

func TestRun_gracefulShutdown(t *testing.T) {
	if err := runAndShutdown(t); err != nil {
		t.Errorf("Run = %v, want nil on graceful shutdown", err)
	}
}

func TestRun_withShutdownGraceOption(t *testing.T) {
	if err := runAndShutdown(t, httpserver.WithShutdownGrace(2*time.Second)); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

func TestRun_nilOptionIgnored(t *testing.T) {
	if err := runAndShutdown(t, nil); err != nil {
		t.Errorf("Run with nil option = %v, want nil", err)
	}
}

func TestRun_serveErrorReturned(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	// Close the listener so Serve fails immediately with a non-ErrServerClosed
	// error; Run must surface it rather than block on the (never-cancelled)
	// context.
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	srv := httpserver.New(nil)

	runErr := httpserver.Run(context.Background(), srv, ln)
	if runErr == nil {
		t.Error("Run = nil, want a serve error from the closed listener")
	}
}

// closedListener returns a listener Serve fails on immediately, the cheapest
// stand-in for a fatal serve error (a dead accept loop).
func closedListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return ln
}

// Without WithServeExit, a serve error returns from Run with NEITHER graceful
// hook invoked. This is the behavior WithServeExit is opt-in against, so it is
// pinned rather than assumed.
func TestRun_fatalServeErrorSkipsGracefulHooksByDefault(t *testing.T) {
	var preDrainCalled, teardownCalled atomic.Bool
	runErr := httpserver.Run(t.Context(), httpserver.New(nil), closedListener(t), httpserver.WithTeardown(func(context.Context) { teardownCalled.Store(true) }), httpserver.WithPreDrain(func(context.Context) { preDrainCalled.Store(true) }))

	if runErr == nil {
		t.Fatal("Run = nil, want a serve error from the closed listener")
	}
	if preDrainCalled.Load() {
		t.Error("pre-drain hook ran on a fatal serve error; it is documented for the graceful path only")
	}
	if teardownCalled.Load() {
		t.Error("the WithTeardown hook ran on a fatal serve error; it is documented for the graceful path only")
	}
}

// WithServeExit is the opt-in teardown for that path: it runs, it runs before
// Run returns, and it gets a context bounded by the configured grace.
func TestRun_serveExitRunsOnFatalServeError(t *testing.T) {
	const grace = 2 * time.Second
	var (
		called            atomic.Bool
		preDrainCalled    atomic.Bool
		teardownCalled    atomic.Bool
		deadline          time.Time
		hasDeadline       bool
		ctxLiveInsideHook bool
	)
	appCtx := t.Context()
	start := time.Now()
	// Run calls the hook inline on its own goroutine — the test's, here — so
	// these are plain same-goroutine writes.
	serveExit := func(ctx context.Context) {
		called.Store(true)
		deadline, hasDeadline = ctx.Deadline()
		ctxLiveInsideHook = appCtx.Err() == nil
	}

	runErr := httpserver.Run(appCtx, httpserver.New(nil), closedListener(t), httpserver.WithTeardown(func(context.Context) { teardownCalled.Store(true) }), httpserver.WithShutdownGrace(grace), httpserver.WithPreDrain(func(context.Context) { preDrainCalled.Store(true) }), httpserver.WithServeExit(serveExit))

	if runErr == nil {
		t.Fatal("Run = nil, want the serve error; the hook must not swallow it")
	}
	if !called.Load() {
		t.Fatal("serve-exit hook did not run on a fatal serve error")
	}
	if !hasDeadline {
		t.Fatal("serve-exit context has no deadline; it must be bounded by the shutdown grace")
	}
	if span := deadline.Sub(start); span <= 0 || span > grace+250*time.Millisecond {
		t.Errorf("serve-exit deadline is %v out, want ~%v (the configured grace)", span, grace)
	}
	// The hook, not the graceful sequence: pre-drain and the teardown stay
	// unrun, and the caller's own context is still live (nothing cancelled it),
	// which is why a teardown that waits on it must cancel it itself.
	if preDrainCalled.Load() || teardownCalled.Load() {
		t.Error("graceful hooks ran alongside the serve-exit hook; exactly one path must run")
	}
	if !ctxLiveInsideHook {
		t.Error("the caller's context was cancelled on the fatal path; WithServeExit documents it as still live")
	}
}

// Serve also returns on its own when the caller shuts the server down outside
// Run. That is the other half of the exactly-one-path contract: the graceful
// sequence never ran, so the serve-exit hook is what tears down.
func TestRun_serveExitRunsWhenCallerClosesServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httpserver.New(okHandler())
	var called, teardownCalled atomic.Bool

	done := make(chan error, 1)
	go func() {
		// context.Background(): nothing ever cancels the run, so only the
		// caller's own Shutdown can end it.
		done <- httpserver.Run(context.Background(), srv, ln, httpserver.WithTeardown(func(context.Context) { teardownCalled.Store(true) }), httpserver.WithServeExit(func(context.Context) { called.Store(true) }))
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatalf("get while serving: %v", err)
	}
	_ = resp.Body.Close()

	if err := srv.Shutdown(t.Context()); err != nil {
		t.Fatalf("caller-driven Shutdown: %v", err)
	}

	select {
	case runErr := <-done:
		if runErr != nil {
			t.Errorf("Run = %v, want nil (ErrServerClosed is a clean stop)", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the caller shut the server down")
	}
	if !called.Load() {
		t.Error("serve-exit hook did not run when Serve returned on its own")
	}
	if teardownCalled.Load() {
		t.Error("the WithTeardown hook ran without a graceful stop; only the serve-exit hook covers this path")
	}
}

// On the graceful path the serve-exit hook must stay unrun: the drain sequence
// already carries the teardown, and running both would tear down twice.
func TestRun_serveExitNotRunOnGracefulPath(t *testing.T) {
	var serveExitCalled atomic.Bool
	var preDrainCalled atomic.Bool
	err := runAndShutdown(t,
		httpserver.WithPreDrain(func(context.Context) { preDrainCalled.Store(true) }),
		httpserver.WithServeExit(func(context.Context) { serveExitCalled.Store(true) }))
	if err != nil {
		t.Errorf("Run = %v, want nil on graceful shutdown", err)
	}
	if !preDrainCalled.Load() {
		t.Error("pre-drain hook did not run on the graceful path")
	}
	if serveExitCalled.Load() {
		t.Error("serve-exit hook ran on the graceful path; the teardown already covers it")
	}
}

func TestRun_nilServeExitIgnored(t *testing.T) {
	// The fatal path with WithServeExit(nil) after a real hook: the nil is
	// skipped, so the earlier hook still runs and the serve error comes back.
	var ran atomic.Bool
	runErr := httpserver.Run(t.Context(), httpserver.New(nil), closedListener(t),
		httpserver.WithServeExit(func(context.Context) { ran.Store(true) }), httpserver.WithServeExit(nil))
	if runErr == nil {
		t.Error("Run = nil, want the serve error")
	}
	if !ran.Load() {
		t.Error("a trailing WithServeExit(nil) cleared the earlier hook")
	}
}

// blockedHandlerServer serves one request whose handler stays in flight until
// release is called, then breaks the accept loop under it, so Run takes the
// serve-error path with a live handler. handlerDone is set as the handler
// returns.
func blockedHandlerServer(t *testing.T, grace time.Duration, handlerDone *atomic.Bool, opts ...httpserver.RunOption) (done <-chan error, release func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	entered := make(chan struct{})
	unblock := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(unblock) }) }
	t.Cleanup(release)
	srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-unblock
		w.WriteHeader(http.StatusOK)
		handlerDone.Store(true)
	}))
	t.Cleanup(func() { _ = srv.Close() })

	runDone := make(chan error, 1)
	go func() {
		runDone <- httpserver.Run(context.Background(), srv, ln, append([]httpserver.RunOption{httpserver.WithShutdownGrace(grace)}, opts...)...)
	}()
	go func() {
		client := &http.Client{Timeout: 10 * time.Second}
		if resp, err := client.Get("http://" + ln.Addr().String() + "/"); err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler never became in-flight")
	}
	_ = ln.Close()
	return runDone, release
}

// The serve-exit hook must not start while a handler the dead accept loop had
// already accepted is still running: Run drains before it.
func TestRun_serveExitWaitsForInFlightHandler(t *testing.T) {
	started := make(chan struct{})
	var handlerDone atomic.Bool
	var handlerDoneAtStart bool
	done, release := blockedHandlerServer(t, 5*time.Second, &handlerDone, httpserver.WithServeExit(func(context.Context) {
		handlerDoneAtStart = handlerDone.Load()
		close(started)
	}))

	select {
	case <-started:
		t.Fatal("serve-exit hook started while the handler was still in flight")
	case <-time.After(200 * time.Millisecond):
	}
	release()

	select {
	case runErr := <-done:
		if runErr == nil {
			t.Error("Run = nil, want the serve error from the broken accept loop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the handler finished")
	}
	if !handlerDoneAtStart {
		t.Error("serve-exit hook ran before the in-flight handler returned")
	}
}

// Without a serve-exit hook, Run still drains before it returns.
func TestRun_serveErrorDrainsWithoutServeExit(t *testing.T) {
	var handlerDone atomic.Bool
	done, release := blockedHandlerServer(t, 5*time.Second, &handlerDone)

	select {
	case <-done:
		t.Fatal("Run returned while the handler was still in flight")
	case <-time.After(200 * time.Millisecond):
	}
	release()

	select {
	case runErr := <-done:
		if runErr == nil {
			t.Error("Run = nil, want the serve error from the broken accept loop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the handler finished")
	}
	if !handlerDone.Load() {
		t.Error("Run returned before the in-flight handler finished")
	}
}

// A drain that outlives the grace still runs the serve-exit hook, and Run
// reports both the serve error and the expired drain.
func TestRun_serveExitRunsWhenDrainTimesOut(t *testing.T) {
	const grace = 100 * time.Millisecond
	var ran, handlerDone atomic.Bool
	done, release := blockedHandlerServer(t, grace, &handlerDone, httpserver.WithServeExit(func(context.Context) { ran.Store(true) }))

	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the drain's grace expired")
	}
	if !ran.Load() {
		t.Error("serve-exit hook did not run after the drain timed out")
	}
	if handlerDone.Load() {
		t.Error("the handler returned before the grace expired; the drain did not time out")
	}
	if _, ok := errors.AsType[*net.OpError](runErr); !ok {
		t.Errorf("Run = %v, want the accept loop's serve error", runErr)
	}
	if !errors.Is(runErr, context.DeadlineExceeded) {
		t.Errorf("Run = %v, want the expired drain joined after the serve error", runErr)
	}
	if errors.Is(runErr, httpserver.ErrShutdownGraceExpired) {
		t.Error("a serve failure was marked as a grace expiry")
	}
	release()
}

// TestRun_nilServerOrListenerPanicsInTheCaller pins that a nil srv or ln is
// refused with a panic the caller can recover, before Serve's goroutine
// starts.
func TestRun_nilServerOrListenerPanicsInTheCaller(t *testing.T) {
	for name, call := range map[string]func(t *testing.T){
		"nil srv": func(t *testing.T) { _ = httpserver.Run(t.Context(), nil, closedListener(t)) },
		"nil ln":  func(t *testing.T) { _ = httpserver.Run(t.Context(), httpserver.New(nil), nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("Run with a %s returned, want a panic", name)
				}
			}()
			call(t)
		})
	}
}

func TestRun_noTeardownIsSafe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		srv := httpserver.New(okHandler())
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- httpserver.Run(ctx, srv, ln) }() // no teardown

		// synctest.Wait replaces a 50ms "give Serve a moment" sleep: it returns
		// once Run's Serve goroutine is durably blocked in Accept, so the server
		// is provably up rather than probably up.
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	})
}

// TestRun_slowOnShutdownStillRunsWithinGrace pins that a teardown taking real
// time still completes, because the grace budget gives it room after Shutdown
// returns. In synthetic time the teardown's own duration is exact, so the test
// asserts WHEN Run returned rather than only that the teardown flag was set —
// a teardown cut short at 0ms would satisfy the old boolean.
func TestRun_slowTeardownStillRunsWithinGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		srv := httpserver.New(okHandler())

		const teardown = 150 * time.Millisecond
		var teardownDone atomic.Bool
		teardownHook := func(ctx context.Context) {
			select {
			case <-time.After(teardown):
				teardownDone.Store(true)
			case <-ctx.Done():
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- httpserver.Run(ctx, srv, ln, httpserver.WithTeardown(teardownHook), httpserver.WithShutdownGrace(2*time.Second))
		}()

		synctest.Wait()
		t0 := time.Now()
		cancel()

		if err := <-done; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if !teardownDone.Load() {
			t.Error("slow teardown did not complete within the shared grace budget")
		}
		// The drain of an idle server is instantaneous, so Run's return is the
		// teardown's own duration and nothing else.
		if got := time.Since(t0); got != teardown {
			t.Errorf("Run returned %v after cancellation, want exactly the %v teardown", got, teardown)
		}
	})
}

// TestRun_holdsRequestOpenAcrossShutdown pins the one shared grace budget: an
// in-flight request is drained, and the teardown deadline still sits exactly
// grace after shutdown began. A synctest bubble over an in-memory listener
// makes that an equality, where a real clock would need a tolerance a
// per-phase timeout could hide in.
func TestRun_holdsRequestOpenAcrossShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		const (
			grace    = 2 * time.Second
			blockFor = 400 * time.Millisecond
		)
		started := make(chan struct{})
		srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(started)
			time.Sleep(blockFor) // remain in-flight so Shutdown must wait for us
			w.WriteHeader(http.StatusOK)
		}))

		var (
			teardownDL    time.Time
			teardownHasDL bool
			teardownRan   atomic.Bool
		)
		teardownHook := func(ctx context.Context) {
			teardownDL, teardownHasDL = ctx.Deadline()
			teardownRan.Store(true)
		}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- httpserver.Run(ctx, srv, ln, httpserver.WithTeardown(teardownHook), httpserver.WithShutdownGrace(grace))
		}()

		statusCh := make(chan int, 1)
		go func() {
			resp, err := ln.client().Get("http://pipe/")
			if err != nil {
				statusCh <- 0
				return
			}
			defer func() { _ = resp.Body.Close() }()
			statusCh <- resp.StatusCode
		}()

		<-started // the bubble deadlocks rather than hanging if this never fires

		t0 := time.Now()
		cancel() // request is in-flight; graceful shutdown must let it finish

		if runErr := <-done; runErr != nil {
			t.Errorf("Run = %v, want nil", runErr)
		}
		if code := <-statusCh; code != http.StatusOK {
			t.Errorf("in-flight request status = %d, want 200 (held open across shutdown)", code)
		}
		if !teardownRan.Load() || !teardownHasDL {
			t.Fatal("the teardown did not run with a deadline")
		}
		// One shared budget: the teardown deadline sits exactly grace from when
		// shutdown began (t0), even though Shutdown first spent blockFor draining
		// the in-flight request. A per-phase timeout would put it at
		// grace+blockFor.
		if span := teardownDL.Sub(t0); span != grace {
			t.Errorf("teardown deadline is %v after shutdown start, want exactly %v (shared budget, not %v)",
				span, grace, grace+blockFor)
		}
	})
}

func TestRun_returnsShutdownDeadlineExceeded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var released atomic.Bool
	releaseHandler := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}

	srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		releaseHandler()
		_ = srv.Close()
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, srv, ln, httpserver.WithShutdownGrace(25*time.Millisecond))
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	requestDone := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + ln.Addr().String() + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
		requestDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("handler never became in-flight")
	}

	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run = nil, want shutdown deadline exceeded when in-flight requests outlive the grace period")
		}
		// Both facts hold: the wrapped context.DeadlineExceeded (the pre-existing
		// contract) and the origin marker that says WHICH deadline it was.
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Run error = %v, want it to wrap context.DeadlineExceeded", err)
		}
		if !errors.Is(err, httpserver.ErrShutdownGraceExpired) {
			t.Errorf("Run error = %v, want it to wrap ErrShutdownGraceExpired", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after shutdown grace expired")
	}

	releaseHandler()
	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight request did not finish after release")
	}
}

func TestRun_preDrainRunsBeforeShutdownDrain(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	// The handler blocks until the pre-drain hook releases it, so the test
	// discriminates on ordering: pre-drain before Shutdown lets the drain
	// finish and Run return nil; pre-drain after Shutdown would leave the
	// request in-flight for the whole grace window and Run would return
	// context.DeadlineExceeded.
	var (
		mu    sync.Mutex
		order []string
	)
	record := func(phase string) {
		mu.Lock()
		order = append(order, phase)
		mu.Unlock()
	}

	// The handler records "drained" as it returns, which Shutdown waits for,
	// so the teardown recording after it proves the teardown follows the drain.
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
		record("drained")
	}))

	preDrain := func(ctx context.Context) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("pre-drain context has no deadline")
		}
		record("pre-drain")
		close(release)
	}
	teardownHook := func(context.Context) { record("teardown") }

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, srv, ln, httpserver.WithTeardown(teardownHook), httpserver.WithPreDrain(preDrain), httpserver.WithShutdownGrace(2*time.Second))
	}()

	statusCh := make(chan int, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			statusCh <- 0
			return
		}
		defer func() { _ = resp.Body.Close() }()
		statusCh <- resp.StatusCode
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("handler never became in-flight")
	}

	cancel() // request is in-flight; only the pre-drain hook can unblock it

	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if runErr != nil {
		t.Errorf("Run = %v, want nil (pre-drain must run before the drain)", runErr)
	}

	select {
	case code := <-statusCh:
		if code != http.StatusOK {
			t.Errorf("in-flight request status = %d, want 200", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight request never completed")
	}

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"pre-drain", "drained", "teardown"}; !slices.Equal(order, want) {
		t.Errorf("phase order = %v, want %v", order, want)
	}
}

// A trailing WithTeardown(nil) is skipped, so the teardown runAndShutdown
// registers first still runs: a nil hook never clears an earlier one.
func TestRun_nilTeardownKeepsAnEarlierOne(t *testing.T) {
	if err := runAndShutdown(t, httpserver.WithTeardown(nil)); err != nil {
		t.Errorf("Run with WithTeardown(nil) = %v, want nil", err)
	}
}

func TestRun_nilPreDrainIgnored(t *testing.T) {
	var ran atomic.Bool
	if err := runAndShutdown(t, httpserver.WithPreDrain(func(context.Context) { ran.Store(true) }), httpserver.WithPreDrain(nil)); err != nil {
		t.Errorf("Run with WithPreDrain(nil) = %v, want nil", err)
	}
	if !ran.Load() {
		t.Error("a trailing WithPreDrain(nil) cleared the earlier hook")
	}
}

// signalOn returns a ConnState hook that sends on the returned channel each
// time a connection enters state.
func signalOn(state http.ConnState) (hook func(net.Conn, http.ConnState), entered <-chan struct{}) {
	ch := make(chan struct{}, 8)
	return func(_ net.Conn, s http.ConnState) {
		if s == state {
			ch <- struct{}{}
		}
	}, ch
}

func awaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// net/http's Shutdown counts a connection that has sent no request as active
// for 5 s (https://go.dev/issue/22682); Run must not wait that out.
func TestRun_closesSilentConnectionAtShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httpserver.New(http.NotFoundHandler())
	hook, accepted := signalOn(http.StateNew)
	srv.ConnState = hook

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, srv, ln, httpserver.WithShutdownGrace(10*time.Second))
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	awaitSignal(t, accepted, "the silent connection to be accepted")

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Run took %v to shut down with one silent connection, want under 1s", elapsed)
		}
	case <-time.After(9 * time.Second):
		t.Fatal("Run did not return within the grace period")
	}

	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("read on the silent connection = %v, want io.EOF (closed by the server)", err)
	}
}

// lateListener hands Serve one more connection after Close, once release
// fires, as an accept that raced the listener's close does.
type lateListener struct {
	net.Listener
	late    net.Conn
	release <-chan struct{}
	closed  chan struct{}
	once    sync.Once
	handed  atomic.Bool
}

func (l *lateListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		return conn, nil
	}
	select {
	case <-l.closed:
	default:
		return nil, err
	}
	if !l.handed.CompareAndSwap(false, true) {
		return nil, err
	}
	<-l.release
	return l.late, nil
}

func (l *lateListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

func TestRun_closesConnectionAcceptedDuringShutdown(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	newHook, accepted := signalOn(http.StateNew)
	closedHook, closed := signalOn(http.StateClosed)
	srv := httpserver.New(http.NotFoundHandler())
	srv.ConnState = func(c net.Conn, s http.ConnState) {
		newHook(c, s)
		closedHook(c, s)
	}
	serverSide, clientSide := net.Pipe()
	defer func() { _ = clientSide.Close() }()
	// The late connection arrives only after the silent one has been closed,
	// so after shutdown's sweep has run.
	ln := &lateListener{Listener: inner, late: serverSide, release: closed, closed: make(chan struct{})}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, srv, ln, httpserver.WithShutdownGrace(10*time.Second))
	}()

	silent, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = silent.Close() }()
	awaitSignal(t, accepted, "the silent connection to be accepted")
	if err := clientSide.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Run took %v to shut down with a connection accepted during shutdown, want under 1s", elapsed)
		}
	case <-time.After(9 * time.Second):
		t.Fatal("Run did not return within the grace period")
	}

	if _, err := clientSide.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("read on the late connection = %v, want io.EOF (closed by the server)", err)
	}
}

func TestRun_chainsCallerConnState(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	var (
		mu   sync.Mutex
		seen = map[string][]http.ConnState{}
	)
	idleHook, idle := signalOn(http.StateIdle)
	newHook, accepted := signalOn(http.StateNew)
	closedHook, closed := signalOn(http.StateClosed)
	srv.ConnState = func(c net.Conn, s http.ConnState) {
		mu.Lock()
		seen[c.RemoteAddr().String()] = append(seen[c.RemoteAddr().String()], s)
		mu.Unlock()
		idleHook(c, s)
		newHook(c, s)
		closedHook(c, s)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, srv, ln, httpserver.WithShutdownGrace(2*time.Second))
	}()

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport, Timeout: 2 * time.Second}).Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_ = resp.Body.Close()
	awaitSignal(t, accepted, "the request connection to be accepted")
	awaitSignal(t, idle, "the request connection to go idle")

	silent, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = silent.Close() }()
	awaitSignal(t, accepted, "the silent connection to be accepted")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	awaitSignal(t, closed, "the first connection to close")
	awaitSignal(t, closed, "the second connection to close")

	mu.Lock()
	defer mu.Unlock()
	if got, want := seen[silent.LocalAddr().String()], []http.ConnState{http.StateNew, http.StateClosed}; !slices.Equal(got, want) {
		t.Errorf("silent connection states = %v, want %v", got, want)
	}
	delete(seen, silent.LocalAddr().String())
	if len(seen) != 1 {
		t.Fatalf("connections seen besides the silent one = %d, want 1: %v", len(seen), seen)
	}
	want := []http.ConnState{http.StateNew, http.StateActive, http.StateIdle, http.StateClosed}
	for _, got := range seen {
		if !slices.Equal(got, want) {
			t.Errorf("request connection states = %v, want %v", got, want)
		}
	}
}

func TestWithSlogErrorLog_bridgesNetHTTPLinesIntoSlog(t *testing.T) {
	// slog.Default is process-global, so this test must not run in parallel.
	capture := &captureHandler{}
	swapDefaultLogger(t, slog.New(capture))

	srv := httpserver.New(nil, httpserver.WithSlogErrorLog(slog.LevelWarn))
	if srv.ErrorLog == nil {
		t.Fatal("WithSlogErrorLog did not set http.Server.ErrorLog")
	}
	// Stand in for net/http's own connection-level line.
	srv.ErrorLog.Print("http: Accept error: too many open files; retrying")

	records := capture.snapshot()
	if len(records) != 1 {
		t.Fatalf("captured %d records, want 1", len(records))
	}
	if records[0].Level != slog.LevelWarn {
		t.Errorf("level = %v, want %v (the caller's chosen level)", records[0].Level, slog.LevelWarn)
	}
	if !strings.Contains(records[0].Message, "Accept error") {
		t.Errorf("message = %q, want it to carry net/http's line", records[0].Message)
	}
}

// A server built before the app installs its logger still bridges into it.
func TestWithSlogErrorLog_followsALaterDefault(t *testing.T) {
	srv := httpserver.New(nil, httpserver.WithSlogErrorLog(slog.LevelWarn))
	capture := &captureHandler{}
	swapDefaultLogger(t, slog.New(capture))
	_, file, line, _ := runtime.Caller(0)
	srv.ErrorLog.Print("http: Accept error: too many open files; retrying")
	records := capture.snapshot()
	if len(records) != 1 {
		t.Fatalf("captured %d records, want 1", len(records))
	}
	if records[0].Level != slog.LevelWarn || records[0].Message != "http: Accept error: too many open files; retrying" {
		t.Errorf("record = %v %q, want Warn with net/http's line", records[0].Level, records[0].Message)
	}
	if src := records[0].Source(); src == nil || src.File != file || src.Line != line+1 {
		t.Errorf("source = %+v, want %s:%d (the log.Logger caller)", src, file, line+1)
	}
}

func TestWithSlogErrorLog_dropsALevelTheDefaultDisables(t *testing.T) {
	var out bytes.Buffer
	swapDefaultLogger(t, slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelError})))
	srv := httpserver.New(nil, httpserver.WithSlogErrorLog(slog.LevelWarn))
	srv.ErrorLog.Print("http: Accept error: too many open files; retrying")
	if out.Len() != 0 {
		t.Errorf("an Error-level default wrote a Warn line: %q", out.String())
	}
}

// serveTLSErrorLog runs a real TLS server behind WithSlogErrorLog, lets client
// talk to it over a raw connection, and returns the client's address and the
// lines the server logged. net/http closes a plaintext client's connection
// before it logs, so the lines are read only after ts.Close, which waits for
// every connection's serve goroutine to end.
func serveTLSErrorLog(t *testing.T, client func(raw net.Conn)) (string, []string) {
	capture := &captureHandler{}
	swapDefaultLogger(t, slog.New(capture))
	ts := httptest.NewUnstartedServer(http.NotFoundHandler())
	ts.Config = httpserver.New(http.NotFoundHandler(), httpserver.WithSlogErrorLog(slog.LevelWarn))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)

	raw, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := raw.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client(raw)
	if _, err := io.Copy(io.Discard, raw); err != nil {
		t.Fatalf("waiting for the server to close: %v", err)
	}
	ts.Close()
	var lines []string
	for _, r := range capture.snapshot() {
		lines = append(lines, r.Message)
	}
	return raw.LocalAddr().String(), lines
}

func TestWithSlogErrorLog_redactsTheHTTP2GreetingAPeerSent(t *testing.T) {
	const greeting = "PEER-SECRET-0123456789ab"
	addr, lines := serveTLSErrorLog(t, func(raw net.Conn) {
		conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
		if err := conn.Handshake(); err != nil {
			t.Fatal(err)
		}
		if p := conn.ConnectionState().NegotiatedProtocol; p != "h2" {
			t.Fatalf("negotiated %q, want h2", p)
		}
		if _, err := io.WriteString(conn, greeting); err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, conn)
	})
	want := fmt.Sprintf("http2: server: error reading preface from client %s: bogus greeting of %d bytes (redacted)", addr, len(strconv.Quote(greeting)))
	if !slices.Equal(lines, []string{want}) {
		t.Errorf("logged %q, want [%q]", lines, want)
	}
}

// A preface read that fails on the socket quotes net's *net.OpError, which
// names the server's own bound address beside the peer's.
func TestWithSlogErrorLog_redactsAPrefaceReadFailure(t *testing.T) {
	capture := &captureHandler{}
	swapDefaultLogger(t, slog.New(capture))
	ts := httptest.NewUnstartedServer(http.NotFoundHandler())
	ts.Config = httpserver.New(http.NotFoundHandler(), httpserver.WithSlogErrorLog(slog.LevelWarn))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)
	_, port, err := net.SplitHostPort(ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The server sends its SETTINGS frame just before it reads the preface.
	if _, err := io.ReadFull(conn, make([]byte, 9)); err != nil {
		t.Fatalf("reading the server's first frame: %v", err)
	}
	// A zero linger resets the connection, so the server's preface read fails
	// with ECONNRESET rather than a clean EOF, which net/http logs only verbosely.
	if err := raw.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatal(err)
	}
	addr := raw.LocalAddr().String()
	_ = raw.Close()
	var lines []string
	for deadline := time.Now().Add(10 * time.Second); len(lines) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, r := range capture.snapshot() {
			lines = append(lines, r.Message)
		}
	}
	prefix := "http2: server: error reading preface from client " + addr + ": reason of "
	if len(lines) != 1 || !strings.HasPrefix(lines[0], prefix) || strings.Contains(lines[0], ":"+port) {
		t.Errorf("logged %q, want one line starting %q and not naming the server's port %s", lines, prefix, port)
	}
}

func TestWithSlogErrorLog_redactsATLSHandshakeReason(t *testing.T) {
	const proto = "PEER-SECRET-alpn"
	addr, lines := serveTLSErrorLog(t, func(raw net.Conn) {
		conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{proto}})
		if err := conn.Handshake(); err == nil {
			t.Fatal("the handshake offering only an unknown protocol succeeded")
		}
	})
	// crypto/tls's negotiateALPN quotes the protocols the client offered.
	reason := fmt.Sprintf("tls: client requested unsupported application protocols (%q)", []string{proto})
	want := fmt.Sprintf("http: TLS handshake error from %s: reason of %d bytes (redacted)", addr, len(reason))
	if !slices.Equal(lines, []string{want}) {
		t.Errorf("logged %q, want [%q]", lines, want)
	}
}

// net/http's own reason for a plaintext request carries no peer bytes.
func TestWithSlogErrorLog_keepsTheFixedPlaintextReason(t *testing.T) {
	addr, lines := serveTLSErrorLog(t, func(raw net.Conn) {
		if _, err := io.WriteString(raw, "GET /PEER-SECRET HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
	})
	want := "http: TLS handshake error from " + addr + ": client sent an HTTP request to an HTTPS server"
	if !slices.Equal(lines, []string{want}) {
		t.Errorf("logged %q, want [%q]", lines, want)
	}
}

func TestNew_errorLogDefaultUnchanged(t *testing.T) {
	// Neither option passed: the default stays net/http's standard logger (nil),
	// so the additions change no existing default.
	if srv := httpserver.New(nil); srv.ErrorLog != nil {
		t.Errorf("ErrorLog = %v, want nil (net/http's standard logger)", srv.ErrorLog)
	}
}

func TestAwaitDone_reportsCompletion(t *testing.T) {
	done := make(chan struct{})
	close(done)

	if !httpserver.AwaitDone(t.Context(), done) {
		t.Error("AwaitDone = false, want true when done is already closed")
	}
}

func TestAwaitDone_reportsExpiry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	if httpserver.AwaitDone(ctx, make(chan struct{})) {
		t.Error("AwaitDone = true, want false when the budget runs out first")
	}
}

func TestAwaitDone_completionWinsWhenBothReadyAtOnce(t *testing.T) {
	// The case the post-expiry recheck exists for: a drain that consumed the
	// whole grace hands the teardown an ALREADY-EXPIRED context, so both select
	// cases are ready and the choice is pseudo-random. Without the recheck this
	// reports a teardown that DID finish as still running, roughly half the time.
	done := make(chan struct{})
	close(done)
	// Deliberately pre-cancelled (not t.Context()): the already-expired context
	// IS the fixture.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for i := range 500 {
		if !httpserver.AwaitDone(ctx, done) {
			t.Fatalf("AwaitDone = false on iteration %d; a completion that landed with the expiry must win", i)
		}
	}
}

func TestAwaitDone_nilChannelIsBoundedByContext(t *testing.T) {
	// Deliberately pre-cancelled (not t.Context()) to bound the nil-channel wait.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if httpserver.AwaitDone(ctx, nil) {
		t.Error("AwaitDone = true, want false: a nil channel never becomes ready")
	}
}

func TestAwaitDone_waitsForALateCompletion(t *testing.T) {
	done := make(chan struct{})
	go func() {
		time.Sleep(30 * time.Millisecond)
		close(done)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	if !httpserver.AwaitDone(ctx, done) {
		t.Error("AwaitDone = false, want true: it must block for a completion still inside the budget")
	}
}

func TestCausedByCancellation(t *testing.T) {
	liveCtx := t.Context()

	// The three below stay on context.Background(): each is deliberately
	// cancelled/expired up front, which is exactly what they are fixtures for.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	expiredCtx, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	// A cause that does NOT wrap context.Canceled: the shape net/http surfaces
	// verbatim, which a ctx.Err()-only check would miss.
	customCause := errors.New("listener torn down by the supervisor")
	causeCtx, cancelCause := context.WithCancelCause(context.Background())
	cancelCause(customCause)
	defer cancelCause(nil)

	var nilCtx context.Context

	tests := map[string]struct {
		ctx  context.Context
		err  error
		want bool
	}{
		"live context, real fault":         {liveCtx, errors.New("bind: address already in use"), false},
		"live context, canceled-ish error": {liveCtx, context.Canceled, false},
		"cancelled context, nil error":     {cancelledCtx, nil, false},
		"cancelled context, its own error": {cancelledCtx, context.Canceled, true},
		"cancelled context, wrapped":       {cancelledCtx, fmt.Errorf("binding :9190: %w", context.Canceled), true},
		"cancelled context, real fault":    {cancelledCtx, errors.New("bind: address already in use"), false},
		"expired context, its own error":   {expiredCtx, fmt.Errorf("drain: %w", context.DeadlineExceeded), true},
		"expired context, real fault":      {expiredCtx, errors.New("bind: address already in use"), false},
		"cause-only error":                 {causeCtx, fmt.Errorf("serve: %w", customCause), true},
		"cause context, unrelated fault":   {causeCtx, errors.New("bind: address already in use"), false},
		"nil context":                      {nilCtx, context.Canceled, false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := httpserver.CausedByCancellation(tc.ctx, tc.err); got != tc.want {
				t.Errorf("CausedByCancellation() = %v, want %v", got, tc.want)
			}
		})
	}
}

// fatalAcceptListener substitutes its own fatal error for whatever the wrapped
// listener's Accept reports, and signals when Serve returns (Serve closes the
// listener through a deferred Close on its way out, after it has already decided
// which error to return). That signal is what makes the precedence test
// deterministic: the pre-drain hook can wait for Serve to have committed to the
// fatal error BEFORE Run reaches srv.Shutdown, which is the only window in which
// net/http reports a serve error rather than ErrServerClosed.
type fatalAcceptListener struct {
	net.Listener
	fatal      error
	serveDone  chan struct{}
	closedOnce sync.Once
}

func (l *fatalAcceptListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, l.fatal
	}
	return c, nil
}

func (l *fatalAcceptListener) Close() error {
	l.closedOnce.Do(func() { close(l.serveDone) })
	return l.Listener.Close()
}

// A real Serve error still takes precedence over the shutdown error, and stays
// matchable: the grace-expiry marker must not displace it, and must not be
// attached to it.
func TestRun_serveErrorTakesPrecedenceOverGraceExpiry(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fatal := errors.New("accept loop is gone")
	ln := &fatalAcceptListener{Listener: inner, fatal: fatal, serveDone: make(chan struct{})}

	entered := make(chan struct{})
	release := make(chan struct{})
	var released atomic.Bool
	releaseHandler := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	t.Cleanup(releaseHandler)

	// The handler stays in-flight so srv.Shutdown cannot finish inside the grace,
	// which is what makes the shutdown error a grace expiry.
	srv := httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() { _ = srv.Close() })

	preDrain := func(context.Context) {
		// Break the accept loop while the server is not yet shutting down, so
		// Serve returns the fatal error instead of ErrServerClosed, and wait until
		// it has done so.
		_ = inner.Close()
		select {
		case <-ln.serveDone:
		case <-time.After(2 * time.Second):
			t.Error("Serve did not return after the accept loop broke")
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, srv, ln, httpserver.WithShutdownGrace(100*time.Millisecond), httpserver.WithPreDrain(preDrain))
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		resp, err := client.Get("http://" + inner.Addr().String() + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("handler never became in-flight")
	}

	cancel()

	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}

	if !errors.Is(runErr, fatal) {
		t.Fatalf("Run = %v, want the serve error %v (it takes precedence and stays matchable)", runErr, fatal)
	}
	if errors.Is(runErr, httpserver.ErrShutdownGraceExpired) {
		t.Error("the serve error was marked as a grace expiry; the marker belongs to the shutdown error only")
	}
	if !errors.Is(runErr, context.DeadlineExceeded) {
		t.Errorf("Run = %v, want the shutdown error joined after the serve error", runErr)
	}

	releaseHandler()
	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight request did not finish after release")
	}
}

func TestRun_cleanShutdownIsNotMarkedAsGraceExpiry(t *testing.T) {
	err := runAndShutdown(t, httpserver.WithShutdownGrace(2*time.Second))
	if err != nil {
		t.Fatalf("Run = %v, want nil on a clean graceful stop", err)
	}
	if errors.Is(err, httpserver.ErrShutdownGraceExpired) {
		t.Error("a clean stop was marked as a grace expiry")
	}
}

// TestMaxHeaderValueCountRefusalIsInvisibleToTheChain pins docs/server.md's
// claim about Go 1.27's Server.MaxHeaderValueCount: its 431 is produced below
// the handler, so neither Logging's access line nor SecurityHeaders' headers
// appear on it. If net/http moves that refusal above the handler, this fails.
func TestMaxHeaderValueCountRefusalIsInvisibleToTheChain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &captureHandler{}
		h := httpserver.Chain(okHandler(),
			httpserver.Logging(httpserver.WithLogger(slog.New(logs))),
			httpserver.SecurityHeaders(),
		)
		srv := httptest.NewTestServer(t, h)
		srv.Config.MaxHeaderValueCount = 8 // set before Client() starts the server
		client := srv.Client()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		for range 40 { // well past the cap, counting Host and Connection too
			req.Header.Add("X-Probe", "v")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Fatalf("status = %d, want 431", resp.StatusCode)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "" {
			t.Errorf("X-Content-Type-Options = %q on the 431; SecurityHeaders now reaches it, so docs/server.md's note is stale", got)
		}
		if n := len(logs.snapshot()); n != 0 {
			t.Errorf("Logging emitted %d access lines for a 431; the refusal now reaches the chain, so docs/server.md's note is stale", n)
		}
		if http.DefaultMaxHeaderValueCount != 500 {
			t.Errorf("http.DefaultMaxHeaderValueCount = %d, want 500 (docs/server.md names it)", http.DefaultMaxHeaderValueCount)
		}
	})
}

// An accept failure Run returns names the listener and a fixed reason, never
// the address Listen or ListenTLS bound, and still reaches its cause.
func TestRun_acceptErrorNamesNoAddress(t *testing.T) {
	setting := httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: "127.0.0.1:0"}
	for _, tc := range []struct {
		listen func(t *testing.T) (net.Listener, error)
		name   string
	}{
		{name: "Listen", listen: func(t *testing.T) (net.Listener, error) { return httpserver.Listen(t.Context(), setting) }},
		{name: "ListenTLS", listen: func(t *testing.T) (net.Listener, error) {
			return httpserver.ListenTLS(t.Context(), setting, newTestCerts(t).Certs)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := tc.listen(t)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			_, port, err := net.SplitHostPort(ln.Addr().String())
			if err != nil {
				t.Fatalf("SplitHostPort: %v", err)
			}
			if err := ln.Close(); err != nil {
				t.Fatalf("close listener: %v", err)
			}
			runErr := httpserver.Run(context.Background(), httpserver.New(nil), ln)
			if runErr == nil {
				t.Fatal("Run = nil, want the closed listener's accept error")
			}
			if want := "httpserver: the listener could not accept a connection: its listener was closed"; runErr.Error() != want {
				t.Errorf("Run = %q, want %q", runErr.Error(), want)
			}
			for _, verb := range []string{"%v", "%+v", "%#v", "%q"} {
				if got := fmt.Sprintf(verb, runErr); strings.Contains(got, port) || strings.Contains(got, "127.0.0.1") {
					t.Errorf("Run's error under %s = %s, which names the bound address", verb, got)
				}
			}
			var opErr *net.OpError
			if !errors.Is(runErr, net.ErrClosed) || !errors.As(runErr, &opErr) {
				t.Errorf("Run's error does not reach its cause: errors.Is(net.ErrClosed) = %t, errors.As(*net.OpError) = %t",
					errors.Is(runErr, net.ErrClosed), errors.As(runErr, &opErr))
			}
		})
	}
}
