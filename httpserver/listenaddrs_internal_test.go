package httpserver

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"text/template"
	"time"
)

// credAddr is a listen setting a miswired compose variable filled with a
// password, the shape no error may print.
const credAddr = "hunter2-cred-7f3a91"

// credPort is the port that value carries. An unrecognised syscall.Errno
// renders as "errno " and its number (syscall/syscall_unix.go:112-120), so a
// listener whose Close answers syscall.Errno(credPort) puts this number in its
// own text, and a field dumper reads it out of any numeric field.
const credPort = 54321

var credSetting = ListenSetting{Name: "LISTEN_ADDR", Addr: credAddr}

// wantPrefix is the only text a listen error may carry before its reason.
const wantPrefix = "httpserver: cannot listen on LISTEN_ADDR: "

// stubAddr prints a credential-shaped address where *net.OpError reads its
// Addr field.
type stubAddr string

func (stubAddr) Network() string  { return "tcp" }
func (a stubAddr) String() string { return string(a) }

// bindErr is the shape net.ListenConfig.Listen returns for a refused bind: an
// *net.OpError quoting the address, around the syscall that refused it.
func bindErr(err error) error {
	return &net.OpError{
		Op: "listen", Net: "tcp", Addr: stubAddr(credAddr),
		Err: &os.SyscallError{Syscall: "bind", Err: err},
	}
}

// opErr is the shape net.ListenConfig.Listen returns for a cancelled bind: its
// canceledError answers errors.Is(err, context.Canceled) (net/net.go:450-454).
func opErr(err error) error {
	return &net.OpError{Op: "listen", Net: "tcp", Addr: stubAddr(credAddr), Err: err}
}

// resolverTimeoutErr is the shape a Go-resolver DNS timeout takes: the
// *net.DNSError wraps context.DeadlineExceeded, which a caller's own live
// context did not produce (net/lookup.go:697-713).
func resolverTimeoutErr() error {
	return opErr(&net.DNSError{
		Err: "i/o timeout", Name: credAddr, IsTimeout: true, UnwrapErr: context.DeadlineExceeded,
	})
}

// sliceErr is an error that matches nothing through errors.Is, not even
// itself: errors.Is compares only comparable targets (errors/wrap.go:54-65).
type sliceErr []string

func (e sliceErr) Error() string { return strings.Join(e, " ") }

// liveCtx, cancelledCtx and expiredCtx are the three caller contexts a
// bind-return classification can observe.
func liveCtx(t *testing.T) context.Context { return t.Context() }

func cancelledCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func expiredCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return ctx
}

// setWinsock drives the Winsock platform gate, so both arms of the
// WSAEADDRINUSE mapping run on one platform. These tests are not parallel.
func setWinsock(t *testing.T, on bool) {
	t.Helper()
	was := winsockHost
	winsockHost = on
	t.Cleanup(func() { winsockHost = was })
}

func TestListenErrorNamesTheSettingAndAFixedReason(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx    func(*testing.T) context.Context
		cause  error
		reason string
	}{
		"a blank value":                       {ctx: liveCtx, cause: errNoAddr, reason: "no address"},
		"a cancellation from net":             {ctx: cancelledCtx, cause: opErr(context.Canceled), reason: interruptedReason},
		"a deadline from net":                 {ctx: expiredCtx, cause: opErr(context.DeadlineExceeded), reason: interruptedReason},
		"a resolver timeout on a live ctx":    {ctx: liveCtx, cause: resolverTimeoutErr(), reason: "the host or port does not resolve"},
		"the port is held":                    {ctx: liveCtx, cause: bindErr(syscall.EADDRINUSE), reason: "port already in use"},
		"a held port beside a cancelled ctx":  {ctx: cancelledCtx, cause: bindErr(syscall.EADDRINUSE), reason: "port already in use"},
		"another errno":                       {ctx: liveCtx, cause: bindErr(syscall.EACCES), reason: "permission denied"},
		"an errno carrying the port":          {ctx: liveCtx, cause: bindErr(syscall.Errno(credPort)), reason: "the address cannot be bound"},
		"the host does not resolve":           {ctx: liveCtx, cause: &net.DNSError{Err: "no such host", Name: credAddr}, reason: "the host or port does not resolve"},
		"no port in the value":                {ctx: liveCtx, cause: &net.AddrError{Err: "missing port in address", Addr: credAddr}, reason: "missing port in address"},
		"a port out of range":                 {ctx: liveCtx, cause: &net.AddrError{Err: "invalid port", Addr: credAddr}, reason: "invalid port"},
		"a phrase net never builds":           {ctx: liveCtx, cause: &net.AddrError{Err: credAddr, Addr: credAddr}, reason: "the address cannot be bound"},
		"an unknown shape":                    {ctx: liveCtx, cause: errors.New(credAddr), reason: "the address cannot be bound"},
		"an error that matches no other":      {ctx: liveCtx, cause: sliceErr{credAddr}, reason: "the address cannot be bound"},
		"an unknown shape on a cancelled ctx": {ctx: cancelledCtx, cause: sliceErr{credAddr}, reason: "the address cannot be bound"},
	} {
		t.Run(name, func(t *testing.T) {
			got := listenError(tc.ctx(t), credSetting, tc.cause).Error()
			if want := wantPrefix + tc.reason; got != want {
				t.Errorf("listenError() = %q, want %q", got, want)
			}
			if strings.Contains(got, credAddr) {
				t.Errorf("listenError() = %q carries the address", got)
			}
			if strings.Contains(got, strconv.Itoa(credPort)) {
				t.Errorf("listenError() = %q carries the port", got)
			}
		})
	}
}

func TestListenErrorKeepsItsCauseReachable(t *testing.T) {
	t.Run("the errno a caller branches on", func(t *testing.T) {
		err := listenError(t.Context(), credSetting, bindErr(syscall.EADDRINUSE))
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("errors.Is(%q, EADDRINUSE) = false", err)
		}
	})
	t.Run("the DNS error with its name", func(t *testing.T) {
		err := listenError(t.Context(), credSetting, &net.DNSError{Err: "no such host", Name: credAddr})
		dns, ok := errors.AsType[*net.DNSError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.DNSError](%q) = false", err)
		}
		if dns.Name != credAddr {
			t.Errorf("DNSError.Name = %q, want the address the cause carried", dns.Name)
		}
	})
	t.Run("the address error with its addr", func(t *testing.T) {
		err := listenError(t.Context(), credSetting, &net.AddrError{Err: "missing port in address", Addr: credAddr})
		addrErr, ok := errors.AsType[*net.AddrError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.AddrError](%q) = false", err)
		}
		if addrErr.Addr != credAddr {
			t.Errorf("AddrError.Addr = %q, want the address the cause carried", addrErr.Addr)
		}
	})
}

// TestListenErrorMapsWinsockOnlyOnWindows pins the platform gate on
// WSAEADDRINUSE: off Windows 10048 is not a held port, so a cause that happens
// to carry that number must not alias onto this platform's EADDRINUSE.
func TestListenErrorMapsWinsockOnlyOnWindows(t *testing.T) {
	t.Run("a held port on Windows", func(t *testing.T) {
		setWinsock(t, true)
		err := listenError(t.Context(), credSetting, bindErr(errWSAAddrInUse))
		if want := wantPrefix + "port already in use"; err.Error() != want {
			t.Errorf("listenError() = %q, want %q", err, want)
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("errors.Is(%q, EADDRINUSE) = false, want the Winsock code mapped", err)
		}
		errno, ok := errors.AsType[syscall.Errno](err)
		if !ok {
			t.Fatalf("errors.AsType[syscall.Errno](%q) = false", err)
		}
		if errno != errWSAAddrInUse {
			t.Errorf("Errno = %d, want the native %d", errno, errWSAAddrInUse)
		}
	})
	t.Run("a Winsock code off Windows", func(t *testing.T) {
		setWinsock(t, false)
		err := listenError(t.Context(), credSetting, bindErr(errWSAAddrInUse))
		if want := wantPrefix + "the address cannot be bound"; err.Error() != want {
			t.Errorf("listenError() = %q, want %q", err, want)
		}
		if strings.Contains(err.Error(), "10048") {
			t.Errorf("listenError() = %q carries the code, which for an unrecognised errno is the caller's own number", err)
		}
		errno, ok := errors.AsType[syscall.Errno](err)
		if !ok {
			t.Fatalf("errors.AsType[syscall.Errno](%q) = false", err)
		}
		if errno != errWSAAddrInUse {
			t.Errorf("Errno = %d, want the native %d", errno, errWSAAddrInUse)
		}
		if errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("errors.Is(%q, EADDRINUSE) = true, want no alias off Windows", err)
		}
	})
	t.Run("the platform decides the default", func(t *testing.T) {
		err := listenError(t.Context(), credSetting, bindErr(errWSAAddrInUse))
		wantHeldPort := runtime.GOOS == "windows"
		if got := errors.Is(err, syscall.EADDRINUSE); got != wantHeldPort {
			t.Errorf("errors.Is(%q, EADDRINUSE) = %t on %s, want %t: only Windows answers 10048 for a held port",
				err, got, runtime.GOOS, wantHeldPort)
		}
	})
	t.Run("an interruption carrying the Winsock code", func(t *testing.T) {
		setWinsock(t, true)
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(errWSAAddrInUse)
		err := listenInterrupted(ctx, credSetting)
		if errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("errors.Is(%q, EADDRINUSE) = true, want no held port read from a cancellation cause", err)
		}
	})
}

// visitKey identifies a container the walk has already entered. A pointer and a
// map are identified by type and address; a slice also by its length, since a
// slice holding itself shares the backing array of its own element.
type visitKey struct {
	typ reflect.Type
	ptr uintptr
	n   int
}

// fieldStrings collects every string and every number a field-only reflective
// dump would print, the walk go-spew performs with DisableMethods: it reads
// unexported fields and calls no method. There is no depth limit, because
// go-spew's own MaxDepth default is unlimited; seen stops a cycle instead, for
// a pointer, a map and a slice alike, so a value nested behind an errors.Join is
// still reached. Numbers and map entries are collected because a port is a
// uint16 and a label set is a map, and a dump reads both.
func fieldStrings(v reflect.Value, seen map[visitKey]bool, out *[]string) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		*out = append(*out, v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		*out = append(*out, strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		*out = append(*out, strconv.FormatUint(v.Uint(), 10))
	case reflect.Pointer:
		if v.IsNil() || !firstVisit(v, 0, seen) {
			return
		}
		fieldStrings(v.Elem(), seen, out)
	case reflect.Interface:
		if !v.IsNil() {
			fieldStrings(v.Elem(), seen, out)
		}
	case reflect.Struct:
		for _, f := range v.Fields() {
			fieldStrings(f, seen, out)
		}
	case reflect.Slice:
		if v.IsNil() || !firstVisit(v, v.Len(), seen) {
			return
		}
		for i := range v.Len() {
			fieldStrings(v.Index(i), seen, out)
		}
	case reflect.Array:
		for i := range v.Len() {
			fieldStrings(v.Index(i), seen, out)
		}
	case reflect.Map:
		if v.IsNil() || !firstVisit(v, 0, seen) {
			return
		}
		for key, value := range v.Seq2() {
			fieldStrings(key, seen, out)
			fieldStrings(value, seen, out)
		}
	case reflect.Func:
		*out = append(*out, v.Type().String())
	}
}

// firstVisit records v and reports whether the walk had not entered it before.
func firstVisit(v reflect.Value, n int, seen map[visitKey]bool) bool {
	k := visitKey{typ: v.Type(), ptr: v.Pointer(), n: n}
	if seen[k] {
		return false
	}
	seen[k] = true
	return true
}

// walkFields is fieldStrings over one error, from a fresh cycle guard.
func walkFields(err error) []string {
	var got []string
	fieldStrings(reflect.ValueOf(err), map[visitKey]bool{}, &got)
	return got
}

// customErrCtx is a caller's own context whose Err() is neither sentinel.
// Nothing enforces the two the Context interface names
// (context/context.go:110-116), so that value is arbitrary caller data, and it
// is what context.Cause answers too for a context holding no cancelCtx
// (context/context.go:289-306).
type customErrCtx struct {
	done     chan struct{}
	err      error
	deadline time.Time
	timed    bool
	reads    atomic.Int32
}

func endedCtx(err error) *customErrCtx {
	done := make(chan struct{})
	close(done)
	return &customErrCtx{done: done, err: err}
}

// Every method counts its call, so a bind adapter that forwarded one is
// visible even when the forwarded value is harmless.
func (c *customErrCtx) Deadline() (time.Time, bool) { c.reads.Add(1); return c.deadline, c.timed }
func (c *customErrCtx) Done() <-chan struct{}       { c.reads.Add(1); return c.done }
func (c *customErrCtx) Err() error                  { c.reads.Add(1); return c.err }

// Value answers a credential-shaped marker, so an adapter that forwarded it
// would hand net's resolution a caller value rather than nil.
func (c *customErrCtx) Value(any) any { c.reads.Add(1); return credAddr }

// opsClosedBeforeServing builds the error RunWithOps returns from its
// pre-serve arm, joined as that arm joins it (ops.go:250-252), over a listen
// context whose Err() carries the planted value.
func opsClosedBeforeServing(stop error) error {
	o := &Ops{
		setting:   credSetting.Name,
		cause:     func() error { return liveCause(stop) },
		listenErr: func() error { return stop },
	}
	return errors.Join(nil, nil, o.closedBeforeServing(context.Background()))
}

// walkProbe is a value shaped like the payloads a field dumper reads: an
// address in a map entry, a port in a number, a map that holds itself and a
// slice that holds itself, so the walk has to stop on a repeat rather than
// recurse.
type walkProbe struct {
	labels map[string]string
	cycle  map[string]any
	loop   []any
	port   uint16
}

func (*walkProbe) Error() string { return "walk probe" }

// TestListenErrorHidesItsCauseFromAFieldWalk covers the leak a struct field
// holding the cause has: a dumper that walks fields instead of calling Error
// reads *net.OpError.Addr, *net.DNSError.Name, *net.AddrError.Addr, a
// value-typed cancellation cause and a numeric port straight out of it.
func TestListenErrorHidesItsCauseFromAFieldWalk(t *testing.T) {
	custom, cancel := context.WithCancelCause(t.Context())
	cancel(net.InvalidAddrError(credAddr))
	for name, err := range map[string]error{
		"a held port":                  listenError(t.Context(), credSetting, bindErr(syscall.EADDRINUSE)),
		"a DNS failure":                listenError(t.Context(), credSetting, &net.DNSError{Err: "no such host", Name: credAddr}),
		"an address error":             listenError(t.Context(), credSetting, &net.AddrError{Err: "missing port in address", Addr: credAddr}),
		"an errno carrying the port":   listenError(t.Context(), credSetting, bindErr(syscall.Errno(credPort))),
		"a value-typed cancellation":   listenInterrupted(custom, credSetting),
		"a custom context's own Err":   listenInterrupted(endedCtx(net.InvalidAddrError(credAddr)), credSetting),
		"the ops listener closed":      opsClosedBeforeServing(net.InvalidAddrError(credAddr)),
		"the ops listener's own stop":  opsClosedBeforeServing(errors.New("listen ctx stopped: " + credAddr)),
		"a close that would not close": closeFailure(credSetting.Name, bindErr(syscall.Errno(credPort))),
	} {
		t.Run(name, func(t *testing.T) {
			got := walkFields(err)
			for _, s := range got {
				if strings.Contains(s, credAddr) {
					t.Errorf("a field walk collected %q, which carries the address", s)
				}
				if s == strconv.Itoa(credPort) {
					t.Errorf("a field walk collected %q, the port the cause carried", s)
				}
			}
			if !slices.Contains(got, err.Error()) {
				t.Errorf("a field walk collected %q, want the safe message among it", got)
			}
		})
	}
	t.Run("the walk reads a number, a map entry and stops on a cycle", func(t *testing.T) {
		cycle := map[string]any{}
		cycle["self"] = cycle
		loop := make([]any, 1)
		loop[0] = loop
		got := walkFields(&walkProbe{labels: map[string]string{"addr": credAddr}, cycle: cycle, loop: loop, port: credPort})
		if !slices.Contains(got, credAddr) {
			t.Errorf("walkFields() = %q, want the map entry a field dumper reads", got)
		}
		if !slices.Contains(got, strconv.Itoa(credPort)) {
			t.Errorf("walkFields() = %q, want the numeric port a field dumper reads", got)
		}
	})
	t.Run("the cause stays reachable through Unwrap", func(t *testing.T) {
		err := listenError(t.Context(), credSetting, bindErr(syscall.EADDRINUSE))
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("errors.Is(%q, EADDRINUSE) = false, want the errno reachable", err)
		}
		netErr, ok := errors.AsType[*net.OpError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.OpError](%q) = false", err)
		}
		if netErr.Addr.String() != credAddr {
			t.Errorf("OpError.Addr = %q, want the address the cause carried", netErr.Addr)
		}
	})
}

// TestListenErrorPrintsItsMessageUnderEveryVerb covers the leak a wrapper
// without a Formatter has: %#v reflects into the unexported cause field and
// prints a value-typed error's own text, while a pointer-typed cause prints as
// an address and hides the hole.
func TestListenErrorPrintsItsMessageUnderEveryVerb(t *testing.T) {
	cancelled, cancel := context.WithCancelCause(context.Background())
	cancel(net.InvalidAddrError(credAddr))
	for name, err := range map[string]error{
		"a value-typed cause":        listenError(t.Context(), credSetting, net.InvalidAddrError(credAddr)),
		"an unknown network":         listenError(t.Context(), credSetting, net.UnknownNetworkError(credAddr)),
		"a pointer-typed cause":      listenError(t.Context(), credSetting, bindErr(syscall.EADDRINUSE)),
		"a value-typed cancellation": listenInterrupted(cancelled, credSetting),
		"a wrapped listen error":     fmt.Errorf("start: %w", listenError(t.Context(), credSetting, net.InvalidAddrError(credAddr))),
	} {
		t.Run(name, func(t *testing.T) {
			for _, verb := range []string{"%v", "%s", "%q", "%#v", "%+v", "%x", "%X", "%.4s", "%d"} {
				got := fmt.Sprintf(verb, err)
				if strings.Contains(got, credAddr) {
					t.Errorf("fmt.Sprintf(%q, err) = %s, carries the address", verb, got)
				}
			}
		})
	}
	t.Run("every verb and flag renders the message alone", func(t *testing.T) {
		err := listenError(t.Context(), credSetting, bindErr(syscall.EADDRINUSE))
		msg := err.Error()
		for verb, want := range map[string]string{
			"%v":    msg,
			"%+v":   msg,
			"%s":    msg,
			"%q":    strconv.Quote(msg),
			"%#v":   strconv.Quote(msg),
			"%.4s":  msg[:4],
			"%x":    hex.EncodeToString([]byte(msg)),
			"%X":    strings.ToUpper(hex.EncodeToString([]byte(msg))),
			"%d":    "%!d(string=" + msg + ")",
			"%80s":  strings.Repeat(" ", 80-len(msg)) + msg,
			"%-80s": msg + strings.Repeat(" ", 80-len(msg)),
		} {
			if got := fmt.Sprintf(verb, err); got != want {
				t.Errorf("fmt.Sprintf(%q, err) = %q, want %q", verb, got, want)
			}
		}
	})
	t.Run("the two standard slog handlers", func(t *testing.T) {
		joined := errors.Join(
			listenError(t.Context(), credSetting, bindErr(syscall.EADDRINUSE)),
			listenError(t.Context(), credSetting, &net.DNSError{Err: "no such host", Name: credAddr}),
		)
		for name, newHandler := range map[string]func(io.Writer) slog.Handler{
			"text": func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) },
			"json": func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) },
		} {
			t.Run(name, func(t *testing.T) {
				var buf bytes.Buffer
				slog.New(newHandler(&buf)).Error("listen", "err", joined)
				got := buf.String()
				if !strings.Contains(got, "LISTEN_ADDR") {
					t.Errorf("handler wrote %q, which does not name the setting", got)
				}
				if strings.Contains(got, credAddr) {
					t.Errorf("handler wrote %q, which carries the address", got)
				}
			})
		}
	})
}

// TestListenInterruptedReadsNoCause pins the retry arm's own reason: that arm
// knows the context ended, so an arbitrary cancellation cause neither names
// the reason nor reaches the message.
func TestListenInterruptedReadsNoCause(t *testing.T) {
	for name, cause := range map[string]error{
		"an error that matches no other":  sliceErr{credAddr},
		"an address error with no phrase": &net.AddrError{Err: credAddr, Addr: credAddr},
		"a template error over a list":    template.ExecError{Name: credAddr, Err: scanner.ErrorList{&scanner.Error{Msg: credAddr}}},
		"an earlier blank-value error":    errNoAddr,
		"a held port":                     bindErr(syscall.EADDRINUSE),
		"the plain cancellation":          context.Canceled,
		"a typed-nil cause":               (*net.OpError)(nil),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			cancel(cause)
			err := listenInterrupted(ctx, credSetting)
			if want := wantPrefix + interruptedReason; err.Error() != want {
				t.Errorf("listenInterrupted() = %q, want %q", err, want)
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("listenInterrupted() = %q carries the address", err)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("errors.Is(%q, context.Canceled) = false, want ctx.Err() reachable", err)
			}
			if !CausedByCancellation(ctx, err) {
				t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
			}
		})
	}
	t.Run("the custom cause stays reachable", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(&net.AddrError{Err: "missing port in address", Addr: credAddr})
		err := listenInterrupted(ctx, credSetting)
		addrErr, ok := errors.AsType[*net.AddrError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.AddrError](%q) = false", err)
		}
		if addrErr.Addr != credAddr {
			t.Errorf("AddrError.Addr = %q, want the cause the cancellation carried", addrErr.Addr)
		}
	})
}

// answeredWithoutPanicking reports what the predicate answers, and reports a
// panic as this test's own failure. Comparing two values whose shared dynamic
// type holds an uncomparable field panics the comparison, so the assertion has
// to be the record of that rather than the crash of the run.
func answeredWithoutPanicking(t *testing.T, ctx context.Context, err error) (answer bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("CausedByCancellation(ctx, %q) panicked with %v, want it to answer without running a comparison that cannot run", err, r)
		}
	}()
	return CausedByCancellation(ctx, err)
}

// walkedWithoutPanicking reports what a walk of the public chain answers, and
// reports a panic as this test's own failure. A typed nil that entered the
// chain panics that walk, because errors.Is calls Unwrap on every node and
// *net.OpError's reads its receiver (net/net.go:495-499).
func walkedWithoutPanicking(t *testing.T, err error) (closed, opError bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("walking the public chain of %q panicked with %v, want the observed stop kept out of it", err, r)
		}
	}()
	closed = errors.Is(err, net.ErrClosed)
	_, opError = errors.AsType[*net.OpError](err)
	return closed, opError
}

// TestCausedByCancellationReadsTheRecordedOutcome covers the collision between
// a cancellation cause and a bind that independently failed with the same
// errno, where matching the cause alone hides the bind failure, and the
// subtree rule that keeps one branch of a join from settling another's.
func TestCausedByCancellationReadsTheRecordedOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		errno   syscall.Errno
		winsock bool
	}{
		"a held port":         {errno: syscall.EADDRINUSE},
		"a refused bind":      {errno: syscall.EACCES},
		"a held port Winsock": {errno: errWSAAddrInUse, winsock: true},
	} {
		t.Run(name+" beside a cancellation carrying it", func(t *testing.T) {
			setWinsock(t, tc.winsock)
			ctx, cancel := context.WithCancelCause(context.Background())
			cancel(tc.errno)
			err := listenError(t.Context(), credSetting, bindErr(tc.errno))
			if CausedByCancellation(ctx, err) {
				t.Errorf("CausedByCancellation(ctx, %q) = true, want the bind failure kept", err)
			}
			if strings.Contains(err.Error(), interruptedReason) {
				t.Errorf("error %q reads as a cancellation", err)
			}
		})
	}
	t.Run("the retry arm's own cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(syscall.EADDRINUSE)
		err := listenInterrupted(ctx, credSetting)
		if !CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
		}
	})
	t.Run("a join reads both orders alike", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		failed := listenError(t.Context(), credSetting, bindErr(syscall.EACCES))
		stopped := listenInterrupted(ctx, credSetting)
		for name, err := range map[string]error{
			"the failed bind first":      errors.Join(failed, stopped),
			"the interrupted bind first": errors.Join(stopped, failed),
		} {
			t.Run(name, func(t *testing.T) {
				if !CausedByCancellation(ctx, err) {
					t.Errorf("CausedByCancellation(ctx, %q) = false, want the interrupted branch read", err)
				}
			})
		}
	})
	t.Run("an interruption from another context", func(t *testing.T) {
		expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		t.Cleanup(cancelExpired)
		other, cancel := context.WithCancel(context.Background())
		cancel()
		err := listenInterrupted(expired, credSetting)
		if CausedByCancellation(other, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = true, want another context's interruption refused", err)
		}
		t.Run("whose cause carries the other context's sentinel", func(t *testing.T) {
			cancelled, cancelCause := context.WithCancelCause(context.Background())
			cancelCause(context.DeadlineExceeded)
			sentinelCause := listenInterrupted(cancelled, credSetting)
			if CausedByCancellation(expired, sentinelCause) {
				t.Errorf("CausedByCancellation(ctx, %q) = true, want the recorded stop read rather than the cause", sentinelCause)
			}
		})
		t.Run("whose cause is a typed nil", func(t *testing.T) {
			cancelled, cancelCause := context.WithCancelCause(context.Background())
			cancelCause((*net.OpError)(nil))
			typedNil := listenInterrupted(cancelled, credSetting)
			if CausedByCancellation(expired, typedNil) {
				t.Errorf("CausedByCancellation(ctx, %q) = true, want another context's interruption refused", typedNil)
			}
			if errors.Is(typedNil, syscall.EADDRINUSE) {
				t.Errorf("errors.Is(%q, EADDRINUSE) = true, want the documented traversal answering false over a dropped cause", typedNil)
			}
			if !errors.Is(typedNil, context.Canceled) {
				t.Errorf("errors.Is(%q, context.Canceled) = false, want the stop sentinel still reachable", typedNil)
			}
		})
	})
	t.Run("a caller's join holding a typed nil", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for name, tc := range map[string]struct {
			sibling error
			want    bool
		}{
			"beside an unrelated error":     {sibling: errors.New(credAddr)},
			"beside the context's own stop": {sibling: ctx.Err(), want: true},
		} {
			t.Run(name, func(t *testing.T) {
				err := errors.Join(tc.sibling, (*net.OpError)(nil))
				if got := CausedByCancellation(ctx, err); got != tc.want {
					t.Errorf("CausedByCancellation(ctx, %q) = %t, want %t", err, got, tc.want)
				}
			})
		}
	})
	t.Run("an uncomparable cause beside a matching sibling", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := template.ExecError{Name: credAddr, Err: scanner.ErrorList{&scanner.Error{Msg: credAddr}}}
		cancel(cause)
		for name, err := range map[string]error{
			"the cause first":        errors.Join(cause, context.Canceled),
			"the cancellation first": errors.Join(context.Canceled, cause),
		} {
			t.Run(name, func(t *testing.T) {
				if !answeredWithoutPanicking(t, ctx, err) {
					t.Errorf("CausedByCancellation(ctx, %q) = false, want the matching sibling read", err)
				}
			})
		}
	})
	t.Run("a native Winsock bind failure beside a portable cancellation cause", func(t *testing.T) {
		setWinsock(t, true)
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(syscall.EADDRINUSE)
		err := listenError(t.Context(), credSetting, bindErr(errWSAAddrInUse))
		if CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = true, want the bind failure kept", err)
		}
		if want := wantPrefix + "port already in use"; err.Error() != want {
			t.Errorf("listenError() = %q, want %q", err, want)
		}
	})
	t.Run("a typed-nil node beside a context whose own stop is a typed nil", func(t *testing.T) {
		ctx := endedCtx((*net.OpError)(nil))
		err := errors.Join(errors.New(credAddr), (*net.OpError)(nil))
		if CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = true, want a node carrying no stop read as carrying none", err)
		}
	})
	t.Run("a hostile wrapper the descent never enters", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for name, err := range map[string]error{
			"the wrapper itself":     hostileErr{},
			"inside a standard wrap": fmt.Errorf("closing: %w", hostileErr{}),
		} {
			t.Run(name, func(t *testing.T) {
				if CausedByCancellation(ctx, err) {
					t.Error("CausedByCancellation(ctx, a self-wrapping error) = true, want false")
				}
			})
		}
	})
	t.Run("a cancellation whose cause is the bind error itself", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		failed := listenError(t.Context(), credSetting, bindErr(syscall.EACCES))
		cancel(failed)
		if !CausedByCancellation(ctx, failed) {
			t.Errorf("CausedByCancellation(ctx, %q) = false, want the exact cancellation cause read", failed)
		}
	})
}

// TestListenReadsACustomContextsOwnStopPrivately pins the filter on a stop a
// caller's own context answered: it never enters the public chain, because
// errors.Is walks every node and a typed nil's Unwrap dereferences its receiver
// (net/net.go:495-499), while the record it leaves still answers the predicate.
func TestListenReadsACustomContextsOwnStopPrivately(t *testing.T) {
	for name, stop := range map[string]error{
		"a typed nil":               (*net.OpError)(nil),
		"a value carrying the addr": net.InvalidAddrError(credAddr),
		"an error of its own":       errors.New("stopped at " + credAddr),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := endedCtx(stop)
			ln, err := Listen(ctx, credSetting)
			if ln != nil {
				_ = ln.Close()
				t.Fatal("Listen bound a listener for a context that had ended")
			}
			if want := wantPrefix + interruptedReason; err.Error() != want {
				t.Errorf("Listen = %q, want %q", err, want)
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("Listen = %q carries the address", err)
			}
			// A walk of the public chain answers rather than panicking, which is
			// what putting the observed stop in it would cost.
			closed, opError := walkedWithoutPanicking(t, err)
			if closed {
				t.Errorf("errors.Is(%q, net.ErrClosed) = true, want false", err)
			}
			if opError {
				t.Errorf("errors.AsType[*net.OpError](%q) = true, want the observed stop kept out of the chain", err)
			}
			if !CausedByCancellation(ctx, err) {
				t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded stop read", err)
			}
		})
	}
}

// nilIsErr is an error type whose Is reads its receiver, so invoking that
// method on a typed nil panics. A caller context is free to answer Err() with
// such a value (context/context.go:110-116), and that value is what an
// interrupted bind records.
type nilIsErr struct{ addr string }

func (e *nilIsErr) Error() string { return "stopped at " + e.addr }

func (e *nilIsErr) Is(error) bool {
	nilIsCalls.Add(1)
	if e == nil {
		return false
	}
	return e.addr == credAddr
}

// nilIsCalls counts the invocations of that method, which is what the test
// asserts on: the receiver is a typed nil, so recording the call and answering
// false reports the forbidden read instead of crashing the run.
var nilIsCalls atomic.Int32

// shiftingErrCtx answers Err() with a typed nil of its own type until it is
// moved on, then with the cancellation sentinel, so the stop a bind recorded no
// longer equals the one a later query reads.
type shiftingErrCtx struct {
	done  chan struct{}
	moved atomic.Bool
}

func (*shiftingErrCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *shiftingErrCtx) Done() <-chan struct{}     { return c.done }
func (*shiftingErrCtx) Value(any) any               { return nil }

func (c *shiftingErrCtx) Err() error {
	if c.moved.Load() {
		return context.Canceled
	}
	return (*nilIsErr)(nil)
}

// TestCausedByCancellationNeverInvokesAMethodOnARecordedTypedNil pins the guard
// on the recorded stop. That value is a caller context's own, and a type whose
// Is reads its receiver panics on a typed nil, so the predicate compares the
// record and invokes nothing on it.
func TestCausedByCancellationNeverInvokesAMethodOnARecordedTypedNil(t *testing.T) {
	nilIsCalls.Store(0)
	done := make(chan struct{})
	close(done)
	ctx := &shiftingErrCtx{done: done}
	ln, err := Listen(ctx, credSetting)
	if ln != nil {
		_ = ln.Close()
		t.Fatal("Listen bound a listener for a context that had ended")
	}
	if want := wantPrefix + interruptedReason; err.Error() != want {
		t.Errorf("Listen = %q, want %q", err, want)
	}
	// The context moves to another stop, so the record no longer matches by
	// equality and only a method call could answer.
	ctx.moved.Store(true)
	if CausedByCancellation(ctx, err) {
		t.Errorf("CausedByCancellation(ctx, %q) = true, want false once the context answers another stop", err)
	}
	if got := nilIsCalls.Load(); got != 0 {
		t.Errorf("the recorded stop's Is ran %d times, want none: its receiver cannot be read", got)
	}
}

// TestCausedByCancellationReadsAnEmbeddedBindErrorByIdentity pins which node
// the predicate compares: an *acceptError embeds bindError, and comparing that
// embedded record instead of the value the caller cancelled with answers false
// for that very value.
func TestCausedByCancellationReadsAnEmbeddedBindErrorByIdentity(t *testing.T) {
	fatal := &net.OpError{Op: "accept", Net: "tcp", Addr: stubAddr(credAddr), Err: syscall.EMFILE}
	conn, acceptErr := safeAccept(&acceptStub{first: fatal}, "OPS_LISTEN_ADDR").Accept()
	if acceptErr == nil {
		_ = conn.Close()
		t.Fatal("Accept answered a connection, want the planted failure")
	}
	t.Run("the context cancelled with that very value", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(acceptErr)
		if !CausedByCancellation(ctx, acceptErr) {
			t.Errorf("CausedByCancellation(ctx, %q) = false, want the exact cancellation cause read", acceptErr)
		}
	})
	t.Run("an unrelated context", func(t *testing.T) {
		other, cancel := context.WithCancel(context.Background())
		cancel()
		if CausedByCancellation(other, acceptErr) {
			t.Errorf("CausedByCancellation(another context, %q) = true, want false", acceptErr)
		}
	})
}

// recordingListener counts the Close calls Listen makes on a listener it
// decided not to hand back.
type recordingListener struct{ closes int }

func (*recordingListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (l *recordingListener) Close() error            { l.closes++; return nil }
func (*recordingListener) Addr() net.Addr            { return stubAddr(credAddr) }

// TestListenClosesTheListenerACancellationBeat drives the bind seam to end the
// context as it returns a listener, the race net leaves open by binding
// without reading ctx again (net/sock_posix.go:164-174).
func TestListenClosesTheListenerACancellationBeat(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	raced := &recordingListener{}
	was := listenTCP
	listenTCP = func(context.Context, string) (net.Listener, error) {
		cancel()
		return raced, nil
	}
	t.Cleanup(func() { listenTCP = was })
	ln, err := Listen(ctx, credSetting)
	if ln != nil {
		_ = ln.Close()
		t.Fatal("Listen handed back a listener for a context that had ended")
	}
	if want := wantPrefix + interruptedReason; err.Error() != want {
		t.Errorf("Listen = %q, want %q", err, want)
	}
	if !CausedByCancellation(ctx, err) {
		t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
	}
	if raced.closes != 1 {
		t.Errorf("Close calls = %d, want the raced listener closed once", raced.closes)
	}
}

// TestListenReadsTheContextBeforeTheFirstBind pins the check at the top of the
// retry loop: a context already ended costs no bind attempt. The error alone
// cannot tell that check from the post-bind arm, since both answer the same
// message with no listener.
func TestListenReadsTheContextBeforeTheFirstBind(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var attempts int
	was := listenTCP
	listenTCP = func(context.Context, string) (net.Listener, error) {
		attempts++
		return &recordingListener{}, nil
	}
	t.Cleanup(func() { listenTCP = was })
	ln, err := Listen(ctx, credSetting)
	if ln != nil {
		_ = ln.Close()
		t.Fatal("Listen handed back a listener for a context that had ended")
	}
	if want := wantPrefix + interruptedReason; err.Error() != want {
		t.Errorf("Listen = %q, want %q", err, want)
	}
	if attempts != 0 {
		t.Errorf("bind attempts = %d, want none for a context read before the first one", attempts)
	}
}

// opsOnCredAddr is the ops config these in-package tests bind through the
// listenTCP seam, so the setting's value is the credential-shaped address no
// message may carry.
func opsOnCredAddr() OpsConfig {
	return OpsConfig{
		Setting: "OPS_LISTEN_ADDR",
		Addr:    credAddr,
		Metrics: http.NotFoundHandler(),
		Healthz: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "healthy") }),
		Readyz:  http.NotFoundHandler(),
		Logger:  slog.New(slog.DiscardHandler),
	}
}

// swapListenTCP points the bind seam at bind for the test.
func swapListenTCP(t *testing.T, bind func(context.Context, string) (net.Listener, error)) {
	t.Helper()
	was := listenTCP
	listenTCP = bind
	t.Cleanup(func() { listenTCP = was })
}

// gatedCloseListener holds its first Close until the test releases it and
// answers each close a result of its own, so the claimant's error says which
// close it read: a second close loses internal/poll's increfAndClose and
// answers net.ErrClosed while the first is still unblocking I/O
// (internal/poll/fd_unix.go:91-118).
type gatedCloseListener struct {
	entered chan struct{}
	release chan struct{}
	first   error
	later   error
	closes  atomic.Int32
}

func newGatedCloseListener(first, later error) *gatedCloseListener {
	return &gatedCloseListener{entered: make(chan struct{}, 1), release: make(chan struct{}), first: first, later: later}
}

func (*gatedCloseListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (*gatedCloseListener) Addr() net.Addr            { return stubAddr(credAddr) }

func (l *gatedCloseListener) Close() error {
	if l.closes.Add(1) != 1 {
		return l.later
	}
	l.entered <- struct{}{}
	<-l.release
	return l.first
}

// TestOpsListenerClosesExactlyOnce pins the one close RunWithOps and the
// release callback share: the claimant waits for that close to finish and reads
// its own result, not the net.ErrClosed a second close answers while the first
// is still running.
func TestOpsListenerClosesExactlyOnce(t *testing.T) {
	ln := newGatedCloseListener(&net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: syscall.EIO}, net.ErrClosed)
	swapListenTCP(t, func(context.Context, string) (net.Listener, error) { return ln, nil })
	ctx, cancel := context.WithCancel(context.Background())
	o, err := ListenOps(ctx, opsOnCredAddr())
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	// The release callback closes in its own goroutine and the stop function
	// does not wait for it (context/context.go:320-322), so the claimant below
	// meets a close that is already running.
	<-ln.entered
	done := make(chan error, 1)
	go func() { done <- RunWithOps(context.Background(), o) }()
	select {
	case err := <-done:
		t.Fatalf("RunWithOps = %v while the shared close was still running, want it to wait for that close", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(ln.release)
	err = <-done
	if err == nil {
		t.Fatal("RunWithOps = nil, want the ops listener's own close failure reported")
	}
	if want := "httpserver: OPS_LISTEN_ADDR could not be closed: an input or output error"; !strings.Contains(err.Error(), want) {
		t.Errorf("RunWithOps = %q, want it to carry %q", err, want)
	}
	if errors.Is(err, net.ErrClosed) {
		t.Errorf("RunWithOps = %q reads a second close's net.ErrClosed, want the first close's own result", err)
	}
	if strings.Contains(err.Error(), credAddr) {
		t.Errorf("RunWithOps = %q carries the address", err)
	}
	if got := ln.closes.Load(); got != 1 {
		t.Errorf("Close calls = %d, want the single close both paths share", got)
	}
}

// acceptStub answers one planted accept failure and then delegates, the shape
// a listener that hit a descriptor limit and recovered takes.
type acceptStub struct {
	net.Listener
	first  error
	failed atomic.Bool
}

func (l *acceptStub) Accept() (net.Conn, error) {
	if l.failed.CompareAndSwap(false, true) {
		return nil, l.first
	}
	return l.Listener.Accept()
}

// lockedBuffer collects the server's error log, which Serve writes from its own
// goroutine while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestOpsAcceptErrorHidesTheAddress pins the wrapper net/http's retry arm needs:
// Serve logs a temporary accept error itself (net/http/server.go:3583-3594) and
// net's own accept error quotes the bound address (net/tcpsock.go:383-391).
func TestOpsAcceptErrorHidesTheAddress(t *testing.T) {
	temporary := &net.OpError{Op: "accept", Net: "tcp", Addr: stubAddr(credAddr), Err: syscall.EMFILE}
	t.Run("the wrapper alone", func(t *testing.T) {
		ln := safeAccept(&acceptStub{first: temporary}, "OPS_LISTEN_ADDR")
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
			t.Fatal("Accept answered a connection, want the planted failure")
		}
		if want := "httpserver: OPS_LISTEN_ADDR could not accept a connection: too many open files"; err.Error() != want {
			t.Errorf("Accept = %q, want %q", err, want)
		}
		for _, verb := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
			if got := fmt.Sprintf(verb, err); strings.Contains(got, credAddr) {
				t.Errorf("fmt.Sprintf(%q, err) = %s, carries the address", verb, got)
			}
		}
		// net/http's retry arm tests the node itself (net/http/server.go:3583), so
		// an unwrapping assertion would pass on a wrapper it rejects.
		netErr, ok := err.(net.Error)
		if !ok {
			t.Fatalf("Accept error %T does not implement net.Error, so net/http's retry arm (net/http/server.go:3583) ends the serve loop", err)
		}
		//nolint:staticcheck // net/http's Serve reads Temporary (net/http/server.go:3583), so the wrapper must answer it.
		if !netErr.Temporary() {
			t.Error("Temporary() = false, want the wrapped failure's answer, which keeps the serve loop alive")
		}
		if netErr.Timeout() {
			t.Error("Timeout() = true, want the wrapped failure's answer")
		}
		opErr, ok := errors.AsType[*net.OpError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.OpError](%q) = false, want the cause reachable", err)
		}
		if opErr != temporary {
			t.Errorf("OpError = %v, want the planted accept failure", opErr)
		}
		if errno, ok := errors.AsType[syscall.Errno](err); !ok || errno != syscall.EMFILE {
			t.Errorf("errors.AsType[syscall.Errno](%q) = %v, %t; want EMFILE", err, errno, ok)
		}
	})
	t.Run("a cause that only wraps a temporary failure", func(t *testing.T) {
		ln := safeAccept(&acceptStub{first: fmt.Errorf("accept: %w", temporary)}, "OPS_LISTEN_ADDR")
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
			t.Fatal("Accept answered a connection, want the planted failure")
		}
		if strings.Contains(err.Error(), credAddr) {
			t.Errorf("Accept = %q, carries the address", err)
		}
		netErr, ok := err.(net.Error)
		if !ok {
			t.Fatalf("Accept error %T does not implement net.Error", err)
		}
		// net/http reads Temporary on the node it was handed
		// (net/http/server.go:3583), so an answer taken from a node it would
		// never consult turns a fatal accept failure into an endless retry.
		//nolint:staticcheck // Temporary is what that arm asks.
		if netErr.Temporary() {
			t.Error("Temporary() = true for a cause net/http itself reads as fatal")
		}
	})
	t.Run("the accept error answers as a bind node", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ln := safeAccept(&acceptStub{first: fmt.Errorf("accept: %w", context.Canceled)}, "OPS_LISTEN_ADDR")
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
			t.Fatal("Accept answered a connection, want the planted failure")
		}
		if CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(cancelled ctx, %q) = true, so the cause was walked: a type embedding bindError must answer from the recorded stop alone", err)
		}
	})
	t.Run("the serve loop keeps going", func(t *testing.T) {
		inner, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		flaky := &acceptStub{Listener: inner, first: temporary}
		swapListenTCP(t, func(context.Context, string) (net.Listener, error) { return flaky, nil })
		o, err := ListenOps(context.Background(), opsOnCredAddr())
		if err != nil {
			t.Fatal(err)
		}
		logs := &lockedBuffer{}
		o.srv.ErrorLog = log.New(logs, "", 0)
		opsAddr := o.Addr().String()
		runCtx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- RunWithOps(runCtx, o) }()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+opsAddr+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /healthz after the temporary accept failure: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /healthz = %d, want 200: a temporary accept failure must not end the serve loop", resp.StatusCode)
		}
		if got := logs.String(); !strings.Contains(got, "Accept error") {
			t.Errorf("the server's error log = %q, want net/http's own retry line", got)
		}
		for _, v := range []string{credAddr, opsAddr} {
			if got := logs.String(); strings.Contains(got, v) {
				t.Errorf("the server's error log = %q, which carries %q", got, v)
			}
		}
	})
}

// TestOpsStopErrorReadsEveryCause pins the ops serve stop's whole vocabulary:
// an *net.OpError carries a local and a peer endpoint (net/net.go:501-522), and
// neither may reach a rendering while both stay reachable through Unwrap.
func TestOpsStopErrorReadsEveryCause(t *testing.T) {
	const local, peer = "local-" + credAddr, "peer-" + credAddr
	for name, tc := range map[string]struct {
		cause  error
		reason string
	}{
		"a closed listener":          {cause: net.ErrClosed, reason: "its listener was closed"},
		"an errno":                   {cause: syscall.EMFILE, reason: "too many open files"},
		"an errno carrying the port": {cause: syscall.Errno(credPort), reason: "the serve loop failed"},
		"an unknown cause":           {cause: errors.New(credAddr), reason: "the serve loop failed"},
	} {
		t.Run(name, func(t *testing.T) {
			cause := &net.OpError{Op: "accept", Net: "tcp", Source: stubAddr(local), Addr: stubAddr(peer), Err: tc.cause}
			err := stopError("OPS_LISTEN_ADDR", cause)
			if want := "httpserver: OPS_LISTEN_ADDR stopped: " + clean(tc.reason); err.Error() != want {
				t.Errorf("stopError() = %q, want %q", err, want)
			}
			for _, verb := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
				for _, marker := range []string{local, peer} {
					if got := fmt.Sprintf(verb, err); strings.Contains(got, marker) {
						t.Errorf("fmt.Sprintf(%q, err) = %s, carries %q", verb, got, marker)
					}
				}
			}
			for handler, newHandler := range map[string]func(io.Writer) slog.Handler{
				"text": func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) },
				"json": func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) },
			} {
				var buf bytes.Buffer
				slog.New(newHandler(&buf)).Error("ops stopped", "err", err)
				for _, marker := range []string{local, peer} {
					if strings.Contains(buf.String(), marker) {
						t.Errorf("the %s handler wrote %q, which carries %q", handler, buf.String(), marker)
					}
				}
			}
			opErr, ok := errors.AsType[*net.OpError](err)
			if !ok || opErr != cause {
				t.Fatalf("errors.AsType[*net.OpError](%q) = %v, %t; want the planted cause", err, opErr, ok)
			}
			if !errors.Is(err, tc.cause) {
				t.Errorf("errors.Is(%q, the planted cause) = false, want it reachable through Unwrap", err)
			}
		})
	}
}

// TestOpsFailureSentencesNameTheirOwnEvent pins the generic reason of each
// sentence that shares stopReason's classification: a cause that is neither
// net.ErrClosed nor an errno is the one class whose words the reporting path
// supplies, so a close failure must not read as a serve-loop failure.
func TestOpsFailureSentencesNameTheirOwnEvent(t *testing.T) {
	cause := &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: errors.New(credAddr)}
	for name, tc := range map[string]struct {
		report func(error) error
		want   string
	}{
		"a close failure": {
			report: func(err error) error { return closeFailure("OPS_LISTEN_ADDR", err) },
			want:   "httpserver: OPS_LISTEN_ADDR could not be closed: the close failed",
		},
		"an accept failure": {
			report: func(err error) error {
				conn, acceptErr := safeAccept(&acceptStub{first: err}, "OPS_LISTEN_ADDR").Accept()
				if acceptErr == nil {
					_ = conn.Close()
				}
				return acceptErr
			},
			want: "httpserver: OPS_LISTEN_ADDR could not accept a connection: the accept failed",
		},
		"a serve stop": {
			report: func(err error) error { return stopError("OPS_LISTEN_ADDR", err) },
			want:   "httpserver: OPS_LISTEN_ADDR stopped: the serve loop failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.report(cause)
			if err == nil {
				t.Fatal("the path reported nothing, want the planted failure")
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("error = %q carries the address", err)
			}
			if opErr, ok := errors.AsType[*net.OpError](err); !ok || opErr != cause {
				t.Errorf("errors.AsType[*net.OpError](%q) = %v, %t; want the planted cause", err, opErr, ok)
			}
		})
	}
}

// TestListenReportsADeniedBindThroughThePublicPath drives a refused bind through
// the public entry point, so the classification a host-dependent integration
// case cannot guarantee is pinned deterministically.
func TestListenReportsADeniedBindThroughThePublicPath(t *testing.T) {
	cause := bindErr(syscall.EACCES)
	swapListenTCP(t, func(context.Context, string) (net.Listener, error) { return nil, cause })
	ln, err := Listen(t.Context(), credSetting)
	if err == nil {
		_ = ln.Close()
		t.Fatal("Listen bound an address the host refused")
	}
	if want := wantPrefix + "permission denied"; err.Error() != want {
		t.Errorf("Listen = %q, want %q", err, want)
	}
	if strings.Contains(err.Error(), credAddr) {
		t.Errorf("Listen = %q carries the address", err)
	}
	if errno, ok := errors.AsType[syscall.Errno](err); !ok || errno != syscall.EACCES {
		t.Errorf("errors.AsType[syscall.Errno](%q) = %v, %t; want EACCES", err, errno, ok)
	}
	opErr, ok := errors.AsType[*net.OpError](err)
	if !ok || opErr != cause {
		t.Errorf("errors.AsType[*net.OpError](%q) = %v, %t; want the planted cause", err, opErr, ok)
	}
}

// doneCancelCtx ends itself on the chosen read of Done, so the cancellation is
// synchronized with the evaluation of the read that matters and no sleep and no
// scheduling decides where it landed. Listen reads Done twice per attempt: once
// building the bind context, and once in its retry select.
type doneCancelCtx struct {
	context.Context
	cancel   context.CancelCauseFunc
	cause    error
	cancelOn int32
	reads    atomic.Int32
}

func (c *doneCancelCtx) Done() <-chan struct{} {
	if c.reads.Add(1) == c.cancelOn {
		c.cancel(c.cause)
	}
	return c.Context.Done()
}

// heldPortBinder answers every bind with the held-port errno and counts its
// attempts.
func heldPortBinder(t *testing.T, attempts *atomic.Int32) {
	t.Helper()
	swapListenTCP(t, func(context.Context, string) (net.Listener, error) {
		attempts.Add(1)
		return nil, bindErr(syscall.EADDRINUSE)
	})
}

// longRetry makes the retry interval far longer than the test, so a return can
// only come from the select's cancellation arm.
func longRetry(t *testing.T) {
	t.Helper()
	was := listenRetry
	listenRetry = struct{ interval, window time.Duration }{10 * time.Second, time.Minute}
	t.Cleanup(func() { listenRetry = was })
}

// TestListenCancelledInsideTheRetryWait proves where the cancellation landed:
// one row ends the context inside the select's own read of Done, and the other
// lets a deadline pass on controlled time, so neither depends on the scheduler.
func TestListenCancelledInsideTheRetryWait(t *testing.T) {
	t.Run("a cancellation observed in the retry select", func(t *testing.T) {
		longRetry(t)
		var attempts atomic.Int32
		heldPortBinder(t, &attempts)
		inner, cancel := context.WithCancelCause(context.Background())
		t.Cleanup(func() { cancel(nil) })
		ctx := &doneCancelCtx{Context: inner, cancel: cancel, cause: errors.New(credAddr), cancelOn: 2}
		ln, err := Listen(ctx, credSetting)
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen bound a port another socket holds")
		}
		if want := wantPrefix + interruptedReason; err.Error() != want {
			t.Errorf("Listen = %q, want %q", err, want)
		}
		if strings.Contains(err.Error(), credAddr) {
			t.Errorf("Listen = %q carries the address", err)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("bind attempts = %d, want the one attempt the wait follows", got)
		}
		if got := ctx.reads.Load(); got != 2 {
			t.Errorf("Done reads = %d, want the bind context's read and the retry select's: a return from anywhere else never entered the wait", got)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(%q, context.Canceled) = false, want the context's own sentinel", err)
		}
		if !CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
		}
	})
	t.Run("a deadline that passes inside the retry wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			longRetry(t)
			var attempts atomic.Int32
			heldPortBinder(t, &attempts)
			// The bubble's clock moves only when every goroutine is blocked, so
			// the bind lands before this deadline and the deadline before the
			// retry interval, whatever the host is doing.
			ctx, cancel := context.WithDeadlineCause(context.Background(), time.Now().Add(time.Second), errors.New(credAddr))
			t.Cleanup(cancel)
			start := time.Now()
			ln, err := Listen(ctx, credSetting)
			if err == nil {
				_ = ln.Close()
				t.Fatal("Listen bound a port another socket holds")
			}
			// The deadline is a tenth of the retry interval, so a return at any
			// other instant means the wait was left by something else.
			if got := time.Since(start); got != time.Second {
				t.Errorf("Listen returned after %v, want the deadline's own %v", got, time.Second)
			}
			if want := wantPrefix + interruptedReason; err.Error() != want {
				t.Errorf("Listen = %q, want %q", err, want)
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("Listen = %q carries the address", err)
			}
			if got := attempts.Load(); got != 1 {
				t.Errorf("bind attempts = %d, want the one attempt the wait follows", got)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("errors.Is(%q, context.DeadlineExceeded) = false, want the context's own sentinel", err)
			}
			if !CausedByCancellation(ctx, err) {
				t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
			}
		})
	})
}

// panicErrCtx is a caller's own context whose Err() panics with the planted
// value once armed: nothing enforces what Err() answers
// (context/context.go:110-116), and net's resolver renders ctx.Err() through
// newDNSError (net/lookup.go:358, net/net.go:707).
type panicErrCtx struct {
	done  chan struct{}
	armed atomic.Bool
}

func (*panicErrCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *panicErrCtx) Done() <-chan struct{}     { return c.done }
func (*panicErrCtx) Value(any) any               { return nil }

func (c *panicErrCtx) Err() error {
	if c.armed.Load() {
		panic(net.InvalidAddrError(credAddr))
	}
	return nil
}

// TestListenHandsTheBindOnlyAStopSentinel pins what the network operation can
// read: the adapter forwards no method, because net reads a context from
// goroutines of its own (net/lookup.go:295-301,330) where a panic reaches the
// runtime, and its resolver builds a *net.DNSError from ctx.Err() and renders
// that value's Error() (net/lookup.go:358, net/net.go:707).
func TestListenHandsTheBindOnlyAStopSentinel(t *testing.T) {
	for name, tc := range map[string]struct {
		stop  error
		want  error
		timed bool
	}{
		"a caller error of its own": {stop: net.InvalidAddrError(credAddr), want: context.Canceled},
		"a typed nil":               {stop: (*net.OpError)(nil), want: context.Canceled},
		"the cancellation sentinel": {stop: context.Canceled, want: context.Canceled},
		"a deadline already passed": {stop: context.DeadlineExceeded, want: context.DeadlineExceeded, timed: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := &customErrCtx{done: make(chan struct{})}
			if tc.timed {
				ctx.deadline, ctx.timed = time.Now().Add(-time.Second), true
			}
			var (
				seen      error
				seenValue any
				seenDone  <-chan struct{}
				before    int32
				after     int32
			)
			swapListenTCP(t, func(bindCtx context.Context, _ string) (net.Listener, error) {
				// The caller's context ends while net is inside the bind, the one
				// ordering where net reads it after this package last did.
				ctx.err = tc.stop
				close(ctx.done)
				before = ctx.reads.Load()
				seen = bindCtx.Err()
				seenValue = bindCtx.Value("any key")
				seenDone = bindCtx.Done()
				_, _ = bindCtx.Deadline()
				after = ctx.reads.Load()
				return nil, bindErr(syscall.EADDRINUSE)
			})
			ln, err := Listen(ctx, credSetting)
			if ln != nil {
				_ = ln.Close()
			}
			if seen != tc.want {
				t.Errorf("the bind context's Err() = %v, want %v", seen, tc.want)
			}
			if seenValue != nil {
				t.Errorf("the bind context's Value() = %v, want nil: no caller Value reaches net's resolution", seenValue)
			}
			if seenDone != (<-chan struct{})(ctx.done) {
				t.Error("the bind context's Done() is not the caller's channel, so a cancellation would not abort a lookup")
			}
			if after != before {
				t.Errorf("the caller's context was read %d times while net held the bind context, want 0: the adapter forwards no method", after-before)
			}
			if err == nil {
				t.Fatal("Listen = nil, want the refused bind reported")
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("Listen = %q carries the address", err)
			}
		})
	}
	t.Run("an Err that panics reaches the caller of Listen", func(t *testing.T) {
		ctx := &panicErrCtx{done: make(chan struct{})}
		swapListenTCP(t, func(bindCtx context.Context, _ string) (net.Listener, error) {
			ctx.armed.Store(true)
			_ = bindCtx.Err()
			return nil, bindErr(syscall.EADDRINUSE)
		})
		var (
			recovered any
			ln        net.Listener
			err       error
		)
		func() {
			defer func() { recovered = recover() }()
			ln, err = Listen(ctx, credSetting)
		}()
		if ln != nil {
			_ = ln.Close()
			t.Error("Listen handed back a listener")
		}
		if err != nil {
			t.Errorf("Listen = %q, want no package output for a context that cannot be read", err)
		}
		if want := net.InvalidAddrError(credAddr); recovered != any(want) {
			t.Errorf("recover() = %#v, want the caller's own panic value %#v in the caller's own goroutine", recovered, want)
		}
	})
}

// panicIsErr, panicUnwrapErr and panicErrorErr are close errors whose Is,
// Unwrap and Error panic with the planted value. A classification invokes the
// first two on every node of the tree (errors/wrap.go:54-65), and a listener's
// Close answers whatever the caller wrote.
type panicIsErr struct{}

func (panicIsErr) Error() string { return "close failed" }
func (panicIsErr) Is(error) bool { panic(net.InvalidAddrError(credAddr)) }

type panicUnwrapErr struct{}

func (panicUnwrapErr) Error() string { return "close failed" }
func (panicUnwrapErr) Unwrap() error { panic(net.InvalidAddrError(credAddr)) }

type panicErrorErr struct{}

func (panicErrorErr) Error() string { panic(net.InvalidAddrError(credAddr)) }

// hostileErr has every method hostile at once: Error and Is panic with the
// planted value and Unwrap answers the receiver itself, the shape that defeats
// a depth-limited traversal on its second pass. Classification reads types and
// fields only, so none of the three can run.
type hostileErr struct{}

func (hostileErr) Error() string   { panic(net.InvalidAddrError(credAddr)) }
func (hostileErr) Is(error) bool   { panic(net.InvalidAddrError(credAddr)) }
func (e hostileErr) Unwrap() error { return e }

// closedWrapperErr reports an already-closed child through Unwrap while
// answering syscall.EIO through its own Is. Suppressing it on the child alone
// would hide the failure it reports, so an opaque type is reported whatever it
// wraps.
type closedWrapperErr struct{}

func (closedWrapperErr) Error() string        { return "close failed" }
func (closedWrapperErr) Unwrap() error        { return net.ErrClosed }
func (closedWrapperErr) Is(target error) bool { return target == syscall.EIO }

// closeStub answers Close from close and counts its calls, so a cleanup that
// carried on past a Close that never returned is visible.
type closeStub struct {
	close  func() error
	closes atomic.Int32
}

func (*closeStub) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (*closeStub) Addr() net.Addr            { return stubAddr(credAddr) }

func (l *closeStub) Close() error {
	l.closes.Add(1)
	return l.close()
}

// TestCloseKeepsAHostileErrorUntouched pins the invariant against the one
// foreign call the package cannot avoid, Close itself: a close error whose
// Error, Is and Unwrap are all hostile is classified by type and field alone,
// and a Close that ends without returning or blocks past the bound leaves the
// worker's own failed result, so the reported reason is right and the cleanup
// still reaches the next listener.
func TestCloseKeepsAHostileErrorUntouched(t *testing.T) {
	for name, tc := range map[string]struct {
		close func() error
		want  string
		// wait, when set, shortens closeWait for a row that waits the bound
		// out twice. A row whose Close returns keeps the shipped bound, which
		// a loaded host's scheduling delay cannot reach.
		wait time.Duration
	}{
		"every method hostile at once":       {close: func() error { return hostileErr{} }, want: "the close failed"},
		"a Close that ends in Goexit":        {close: func() error { runtime.Goexit(); return nil }, want: "closing it did not finish"},
		"a Close that blocks past the bound": {close: func() error { <-make(chan struct{}); return nil }, want: "closing it did not finish in time", wait: 20 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.wait != 0 {
				was := closeWait
				closeWait = tc.wait
				t.Cleanup(func() { closeWait = was })
			}
			ln := &closeStub{close: tc.close}
			err := closeFailure("OPS_LISTEN_ADDR", safeClose(ln))
			if err == nil {
				t.Fatal("closeFailure() = nil, want the failure reported")
			}
			if want := "httpserver: OPS_LISTEN_ADDR could not be closed: " + tc.want; err.Error() != want {
				t.Errorf("closeFailure() = %q, want %q", err, want)
			}
			for _, verb := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
				got := fmt.Sprintf(verb, err)
				if strings.Contains(got, credAddr) {
					t.Errorf("fmt.Sprintf(%q, err) = %s, carries the address", verb, got)
				}
				if strings.Contains(got, strconv.Itoa(credPort)) {
					t.Errorf("fmt.Sprintf(%q, err) = %s, carries the port", verb, got)
				}
			}
			if got := ln.closes.Load(); got != 1 {
				t.Errorf("Close calls = %d, want the single close the worker makes", got)
			}
			next := &closeStub{close: func() error { return nil }}
			cleanup := closeServed([]Served{{Listener: &closeStub{close: tc.close}}, {Listener: next}})
			if want := "the listener of Served 0 could not be closed: " + tc.want; cleanup == nil || !strings.Contains(cleanup.Error(), want) {
				t.Errorf("closeServed() = %v, want it to carry %q", cleanup, want)
			}
			if got := next.closes.Load(); got != 1 {
				t.Errorf("the next listener's Close calls = %d, want the cleanup to have reached it", got)
			}
		})
	}
}

// recordingCallCtx is a listen context that records every read of a method
// other than Done, which a caller is free to write. It records instead of
// panicking, because a panic on the watcher's own goroutine ends the process
// (runtime/panic.go:723-724) and would fail the package without the assertion
// below ever running.
type recordingCallCtx struct {
	done  chan struct{}
	calls atomic.Int32
}

func (c *recordingCallCtx) Deadline() (time.Time, bool) { c.calls.Add(1); return time.Time{}, false }
func (c *recordingCallCtx) Done() <-chan struct{}       { return c.done }
func (c *recordingCallCtx) Value(any) any               { c.calls.Add(1); return nil }

// Err answers the sentinel the channel implies, which the Context interface's
// own callers require: context.AfterFunc's registration path reaches
// cancelCtx.cancel, which panics on a nil error from a done parent
// (context/context.go:552).
func (c *recordingCallCtx) Err() error {
	c.calls.Add(1)
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

// TestRunWithOpsOpsWatcherNeverCallsTheCallersContext pins the fix for the one
// escape no caller can recover from: the cancellation watcher runs in its own
// goroutine, where a panic reaches the runtime, which renders the payload and
// ends the process (runtime/panic.go:723-724). It is registered against a
// package-owned context holding the caller's Done channel alone, so ending that
// context releases the socket while the caller's own context is never read
// again.
func TestRunWithOpsOpsWatcherNeverCallsTheCallersContext(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	swapListenTCP(t, func(context.Context, string) (net.Listener, error) { return inner, nil })
	ctx := &recordingCallCtx{done: make(chan struct{})}
	o, err := ListenOps(ctx, opsOnCredAddr())
	if err != nil {
		t.Fatal(err)
	}
	addr := o.Addr().String()
	atRegistration := ctx.calls.Load()
	close(ctx.done)
	// The watcher closes in its own goroutine and the stop function does not
	// wait for it (context/context.go:320-322), so the released socket is what
	// the test waits on.
	released := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		conn, dialErr := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if dialErr != nil {
			released = true
			break
		}
		_ = conn.Close()
		time.Sleep(20 * time.Millisecond)
	}
	if !released {
		t.Error("the ops listener still accepts connections, so the watcher never closed it")
	}
	if got := ctx.calls.Load(); got != atRegistration {
		t.Errorf("the caller's context was read %d times after registration, want %d: the watcher reads only Done", got, atRegistration)
	}
}

// TestClosedBeforeServingReadsTheCauseInsideTheCall pins the pre-serve arm's
// own read: the cause is taken while RunWithOps runs, not when a consumer
// unwraps the returned error later in its own goroutine, where no recover of
// the caller's own can help.
func TestClosedBeforeServingReadsTheCauseInsideTheCall(t *testing.T) {
	ctx := &recordingCallCtx{done: make(chan struct{})}
	close(ctx.done)
	o := &Ops{
		setting:   credSetting.Name,
		cause:     func() error { return ctxCause(ctx) },
		listenErr: func() error { return ctxStop(ctx) },
	}
	err := o.closedBeforeServing(context.Background())
	if err == nil {
		t.Fatal("closedBeforeServing() = nil, want the pre-serve error")
	}
	inTheCall := ctx.calls.Load()
	if inTheCall == 0 {
		t.Error("the listen context was never read, so no cause was taken inside the call")
	}
	// What a consumer does with the error it was handed, at a time of its own.
	_ = errors.Is(err, net.ErrClosed)
	if got := ctx.calls.Load(); got != inTheCall {
		t.Errorf("walking the error read the listen context %d more times, want 0", got-inTheCall)
	}
}

// unwrapRecordingErr records every call to its own Unwrap, the method a
// descent through a caller's error tree would reach. It answers nil rather
// than itself, so a descent that calls it reports the call instead of
// overflowing the stack.
type unwrapRecordingErr struct{ calls *atomic.Int32 }

func (unwrapRecordingErr) Error() string { return "stopped at " + credAddr }

func (e unwrapRecordingErr) Unwrap() error { e.calls.Add(1); return nil }

// TestCausedByCancellationCallsNoForeignUnwrap pins the type gate on the one
// descent left: stdChildren answers children for the standard library's own
// wrappers alone, so a caller's Unwrap is never the method that gets invoked.
func TestCausedByCancellationCallsNoForeignUnwrap(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := unwrapRecordingErr{calls: &calls}
	if CausedByCancellation(ctx, err) {
		t.Errorf("CausedByCancellation(ctx, %q) = true, want false: the error carries no stop", err)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("the caller's Unwrap was called %d times, want 0", got)
	}
}

// sentinelWrapperErr wraps one of the standard library's sentinels in a
// caller's own type and records every call to the methods a match through
// errors.Is would reach.
type sentinelWrapperErr struct {
	inner error
	calls *atomic.Int32
}

func (sentinelWrapperErr) Error() string { return "serve stopped at " + credAddr }

func (e sentinelWrapperErr) Unwrap() error { e.calls.Add(1); return e.inner }

func (e sentinelWrapperErr) Is(target error) bool { e.calls.Add(1); return target == e.inner }

// gatedAcceptListener blocks in Accept until its Close releases the gate, and
// answers the planted errors from both, so Run reads a serve error and a
// shutdown error the caller wrote.
type gatedAcceptListener struct {
	gate      chan struct{}
	entered   chan struct{}
	acceptErr error
	closeErr  error
	once      sync.Once
}

func (l *gatedAcceptListener) Accept() (net.Conn, error) {
	select {
	case l.entered <- struct{}{}:
	default:
	}
	<-l.gate
	return nil, l.acceptErr
}

func (l *gatedAcceptListener) Close() error {
	l.once.Do(func() { close(l.gate) })
	return l.closeErr
}

func (*gatedAcceptListener) Addr() net.Addr { return stubAddr(credAddr) }

// TestRunReadsTheStandardSentinelsByIdentity pins the serve and shutdown
// classifications against the caller's own values, which reach both: Serve
// returns http.ErrServerClosed bare (net/http/server.go:3562,3581) and the
// listener's own Accept error otherwise (net/http/server.go:3594), while
// Shutdown answers a bare ctx.Err() for the grace (net/http/server.go:3310)
// and a tracked listener's own Close error otherwise
// (net/http/server.go:3283).
func TestRunReadsTheStandardSentinelsByIdentity(t *testing.T) {
	t.Run("a serve error wrapping the serve sentinel is returned, not asked", func(t *testing.T) {
		var calls atomic.Int32
		planted := sentinelWrapperErr{inner: http.ErrServerClosed, calls: &calls}
		ln := &gatedAcceptListener{gate: make(chan struct{}), entered: make(chan struct{}, 1), acceptErr: planted}
		_ = ln.Close()
		err := Run(t.Context(), New(http.NotFoundHandler()), ln)
		if got := calls.Load(); got != 0 {
			t.Errorf("the caller's Is and Unwrap were called %d times, want 0", got)
		}
		if err != error(planted) {
			t.Errorf("Run = %#v, want the planted serve error itself: a wrapped sentinel is not a clean stop", err)
		}
	})
	t.Run("a shutdown error wrapping the deadline is returned unmarked", func(t *testing.T) {
		var calls atomic.Int32
		planted := sentinelWrapperErr{inner: context.DeadlineExceeded, calls: &calls}
		ln := &gatedAcceptListener{
			gate:      make(chan struct{}),
			entered:   make(chan struct{}, 1),
			acceptErr: net.ErrClosed,
			closeErr:  planted,
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { done <- Run(ctx, New(http.NotFoundHandler()), ln) }()
		<-ln.entered
		cancel()
		err := <-done
		if got := calls.Load(); got != 0 {
			t.Errorf("the caller's Is and Unwrap were called %d times, want 0", got)
		}
		if err != error(planted) {
			t.Errorf("Run = %#v, want the planted close error itself, unmarked: the grace did not expire", err)
		}
	})
}

// foreignMethods are the methods of a value whose type this package does not
// own: an error's, a context's, a net.Error's and a net.Addr's, with the errors
// helpers that invoke the first set and the three calls a listener answers.
// Addr and String are in the set so that reading a served listener's endpoint,
// the natural way to log a product listener's port, cannot pass green. Known
// limit: foreignCalls reads call expressions, so a method taken as a value
// (isFn := err.Is) and called through the variable is unseen; clause two does
// not share it, since handoffs compares the rendered argument.
var foreignMethods = []string{
	"Is", "As", "AsType", "Unwrap", "Error",
	"Done", "Err", "Value", "Deadline",
	"Timeout", "Temporary",
	"Close", "Accept", "Addr", "String",
}

// derivingCalls are the standard-library functions that read the value they are
// given from code of their own: WithCancel's propagateCancel goroutine calls its
// parent's Done, Err and Value (context/context.go:523-526), AfterFunc
// registers against it, WithoutCancel and WithValue forward Value, Cause walks
// it, net.ListenConfig's binds hand it to the resolver's goroutines
// (net/lookup.go:295-301), Serve and ServeTLS call a listener's Accept from the
// accept loop (net/http/server.go:3578) and Shutdown calls the Close of every
// listener Serve was given (net/http/server.go:3283). Each takes the value
// clause two reads as its first argument: the listener for Serve and ServeTLS,
// the context for Shutdown, whose listener closes are the ones a sanctioned
// Serve handed it. They are enumerated, not matched, so the list is reviewable.
var derivingCalls = []string{
	"WithCancel", "WithCancelCause", "WithDeadline", "WithDeadlineCause",
	"WithTimeout", "WithTimeoutCause", "WithValue", "WithoutCancel",
	"AfterFunc", "Cause",
	"Listen", "ListenPacket",
	"Serve", "ServeTLS", "Shutdown",
}

// ownedParents are the first arguments clause two accepts at a deriving call, by
// the declaration that makes the call: an expression this package built, out of
// values read once in the caller's own goroutine. Every other argument is the
// caller's value, so a parameter, a field read back off a struct the caller
// filled (s.Listener) or off one of this package's (o.ctx), and an element of a
// caller's slice all fail the check by construction. Enumerating what this
// package owns, rather than tracking the identifiers a caller's value arrives
// in, is what makes a handoff written as a selector fail the same way one
// written as a bare name does.
var ownedParents = map[string][]string{
	"ops.go:ListenOps":  {"doneCtx{done: ctx.Done()}"},
	"ops.go:RunWithOps": {"doneCtx{done: ctx.Done()}", "context.Background()"},
	"server.go:Run":     {"context.Background()", "shutdownCtx"},
}

// invariantFiles are the sources the invariant covers, which is its scope: the
// pre-serve paths and the close paths in full, plus server.go's cancellation
// query and its two serve-stop classifications, named declaration by
// declaration because that file also holds code the invariant does not govern.
// The check fails if one of those names goes, so a rename cannot shrink the
// scope silently.
var invariantFiles = []struct {
	name    string
	covered []string
}{
	{name: "listenaddrs.go"},
	{name: "ops.go"},
	{name: "server.go", covered: []string{
		"CausedByCancellation", "carriesStop", "bindCarriesStop", "stdChildren", "sameError", "liveCause",
		"Run", "graceExpiryError",
	}},
}

// sanctionedCalls are the foreign calls clause one allows, by the declaration
// that makes them, each a call this package cannot avoid: the reads taken once
// in the caller's own goroutine, the descent through the standard library's own
// wrappers, and Close and Accept on the listener itself. A call anywhere else
// fails the check.
var sanctionedCalls = map[string][]string{
	// One read of the caller's context each, in the caller's own goroutine: the
	// retry wait needs the channel, and the raced listener is the one this
	// package bound.
	"listenaddrs.go:ctxStop":         {"Err"},
	"listenaddrs.go:Listen":          {"Done", "Close"},
	"listenaddrs.go:newSentinelCtx":  {"Done", "Deadline"},
	"ops.go:ListenOps":               {"Done"},
	"server.go:CausedByCancellation": {"Err"},
	"server.go:Run":                  {"Done"},
	// This package's own derived context, whose methods are the standard
	// library's.
	"ops.go:RunWithOps": {"Done"},
	// The one unavoidable foreign call, in the worker that contains it.
	"ops.go:safeClose": {"Close"},
	// The listener this package bound itself through Listen, so its Addr is
	// net's own; a caller's listener never reaches this method.
	"ops.go:Addr": {"Addr"},
	// net/http's own retry contract: the listener's accept failure and the
	// two answers net/http asks of it (net/http/server.go:3583-3594).
	"ops.go:Accept": {"Accept", "Timeout", "Temporary"},
	// net/http's own server, whose methods belong to the standard library, and
	// this package's own grace constant, whose String is time.Duration's.
	"ops.go:stopped": {"Close", "String"},
	// The descent over the standard library's own wrapper types.
	"server.go:stdChildren": {"Unwrap"},
}

// sanctionedHandoffs are the handoffs clause two allows, by the declaration that
// makes them and the function the value goes to. Each reads the caller's value
// once in the caller's own goroutine, where its panic is the caller's own,
// receives this package's sentinel adapter rather than the caller's context, or
// is the one handoff serving a listener requires. A handoff anywhere else fails
// the check.
var sanctionedHandoffs = map[string][]string{
	"listenaddrs.go:ctxCause":        {"Cause"},
	"listenaddrs.go:listenTCP":       {"Listen"},
	"server.go:CausedByCancellation": {"Cause"},
	// Serving is net/http calling the listener: Serve calls its Accept from the
	// accept loop this package starts, and Shutdown its Close. Neither call can
	// be made from the caller's goroutine, and wrapping the listener would put
	// back the guard around caller code this classification replaced, so the
	// limit is stated in docs/server.md instead: a served listener's own Accept
	// or Close panic ends the process, and the caller contains it.
	"server.go:Run": {"Serve"},
}

// governed is one declaration the check scans, named for its failure messages.
type governed struct {
	name string
	body *ast.BlockStmt
}

// governedDecls are the declarations of one file the check scans: every function
// with a body, and every package-level var holding a function literal, since
// listenTCP is one and a var the scanner skipped would be a hole in the scope.
func governedDecls(file *ast.File) []governed {
	var found []governed
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				found = append(found, governed{name: d.Name.Name, body: d.Body})
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.FuncLit); ok {
						found = append(found, governed{name: name.Name, body: lit.Body})
					}
				}
			}
		}
	}
	return found
}

// TestNoForeignCallsOrHandoffs enforces both clauses of the invariant
// classification rests on: on the paths named above the package calls no method
// of a value whose type it does not own, and hands no such value to
// standard-library code that will call one. A restored errors.Is on a close
// error, a forwarded Done on the bind adapter, or a child context derived from
// the caller's, reintroduces the panic, Goexit and cycle escapes five rounds of
// guards could not close, so the promise is a check rather than a comment.
func TestNoForeignCallsOrHandoffs(t *testing.T) {
	for _, f := range invariantFiles {
		t.Run(f.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, f.name, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parsing %s: %v", f.name, err)
			}
			var declared, scanned []string
			for _, g := range governedDecls(file) {
				declared = append(declared, g.name)
				if len(f.covered) > 0 && !slices.Contains(f.covered, g.name) {
					continue
				}
				scanned = append(scanned, g.name)
				allowed := sanctionedCalls[f.name+":"+g.name]
				for _, call := range foreignCalls(g.body) {
					if slices.Contains(allowed, calledName(call)) {
						continue
					}
					t.Errorf("%s:%d calls %s in %s, which invokes a method on a value the package does not own; the sanctioned sites are %v",
						f.name, fset.Position(call.Pos()).Line, source(fset, call), g.name, slices.Sorted(maps.Keys(sanctionedCalls)))
				}
				handed := sanctionedHandoffs[f.name+":"+g.name]
				for _, call := range handoffs(fset, g.body, ownedParents[f.name+":"+g.name]) {
					if slices.Contains(handed, calledName(call)) {
						continue
					}
					t.Errorf("%s:%d hands %s, which is not one of this package's own values (%v), to %s in %s, which reads it from a goroutine of the standard library's where no recover of this package's reaches; the sanctioned handoffs are %v",
						f.name, fset.Position(call.Pos()).Line, source(fset, call.Args[0]), ownedParents[f.name+":"+g.name],
						calledName(call), g.name, slices.Sorted(maps.Keys(sanctionedHandoffs)))
				}
			}
			for _, name := range f.covered {
				if !slices.Contains(declared, name) {
					t.Errorf("%s declares no %s, so this check no longer covers what it names", f.name, name)
				}
			}
			t.Logf("scanned %s: %d of %d declarations, for %d method names and %d deriving functions",
				f.name, len(scanned), len(declared), len(foreignMethods), len(derivingCalls))
		})
	}
}

// calledName is the method or helper name one call selects.
func calledName(call *ast.CallExpr) string {
	fun := call.Fun
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = idx.X
	case *ast.IndexListExpr:
		fun = idx.X
	}
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return ""
}

// foreignCalls collects every call in body whose selector names one of the
// foreign methods, an instantiated errors.AsType included.
func foreignCalls(body *ast.BlockStmt) []*ast.CallExpr {
	var found []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if slices.Contains(foreignMethods, calledName(call)) {
			found = append(found, call)
		}
		return true
	})
	return found
}

// handoffs collects every deriving call in body whose first argument is not one
// of owned, which is clause two's defect: the value handed over is then the
// caller's, and the standard library calls its methods from a goroutine of its
// own. The first argument is the value every function in derivingCalls derives
// from, registers against or serves.
func handoffs(fset *token.FileSet, body *ast.BlockStmt, owned []string) []*ast.CallExpr {
	var found []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !slices.Contains(derivingCalls, calledName(call)) || len(call.Args) == 0 {
			return true
		}
		if !slices.Contains(owned, source(fset, call.Args[0])) {
			found = append(found, call)
		}
		return true
	})
	return found
}

// source renders one node as it reads in the file, which is how a failure quotes
// what it found and how clause two compares an argument with its enumeration.
// printer.Fprint reports only a writer error, and a bytes.Buffer has none.
func source(fset *token.FileSet, n ast.Node) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, n)
	return buf.String()
}

// TestCloseFailureKeepsTheCloseErrorOpaque pins the close report against the
// listener's own error value: an unrecognised syscall.Errno renders its number,
// which for a listener whose Close answers syscall.Errno(port) is the caller's
// own port, and a foreign Is, Unwrap or Error is never invoked, so a value whose
// type the classification does not name takes the generic reason.
func TestCloseFailureKeepsTheCloseErrorOpaque(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"an unrecognised errno carrying the port": {err: syscall.Errno(credPort), want: "the close failed"},
		"that errno inside an OpError":            {err: &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: syscall.Errno(credPort)}, want: "the close failed"},
		"a recognised errno":                      {err: syscall.EMFILE, want: "too many open files"},
		"a recognised errno inside a bind shape":  {err: bindErr(syscall.EIO), want: "an input or output error"},
		"an Is that panics":                       {err: panicIsErr{}, want: "the close failed"},
		"an Unwrap that panics":                   {err: panicUnwrapErr{}, want: "the close failed"},
		"an Error that panics":                    {err: panicErrorErr{}, want: "the close failed"},
		"every method hostile at once":            {err: hostileErr{}, want: "the close failed"},
		"a Close that panicked":                   {err: errClosePanicked, want: "closing it panicked"},
		"a Close that did not finish":             {err: errCloseAbandoned, want: "closing it did not finish"},
	} {
		t.Run(name, func(t *testing.T) {
			err := closeFailure("OPS_LISTEN_ADDR", tc.err)
			if err == nil {
				t.Fatal("closeFailure() = nil, want the failure reported")
			}
			if want := "httpserver: OPS_LISTEN_ADDR could not be closed: " + tc.want; err.Error() != want {
				t.Errorf("closeFailure() = %q, want %q", err, want)
			}
			if strings.Contains(err.Error(), strconv.Itoa(credPort)) {
				t.Errorf("closeFailure() = %q carries the port", err)
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("closeFailure() = %q carries the address", err)
			}
		})
	}
	t.Run("the close error stays reachable through Unwrap", func(t *testing.T) {
		cause := &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: syscall.Errno(credPort)}
		err := closeFailure("OPS_LISTEN_ADDR", cause)
		opErr, ok := errors.AsType[*net.OpError](err)
		if !ok || opErr != cause {
			t.Fatalf("errors.AsType[*net.OpError](%q) = %v, %t; want the planted cause", err, opErr, ok)
		}
		if errno, ok := errors.AsType[syscall.Errno](err); !ok || errno != syscall.Errno(credPort) {
			t.Errorf("errors.AsType[syscall.Errno](%q) = %v, %t; want the errno the cause carried", err, errno, ok)
		}
	})
}

// TestCloseFailureSuppressesOnlyAnAlreadyClosedResult pins what a close result
// may hide: net.ErrClosed itself, or a nest of the *net.OpError and
// *os.SyscallError shapes net returns for a second close, read as deep as
// docs/server.md promises. A wrapper of any other type, a join included, is
// opaque and reported, because hiding a real cleanup failure is worse than
// reporting a benign one.
func TestCloseFailureSuppressesOnlyAnAlreadyClosedResult(t *testing.T) {
	genuine := &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: syscall.EIO}
	// nest builds the deep end of that promise: eight levels are read, so
	// seven wraps around the sentinel are suppressed and eight are not. The
	// two counts are the documented bound's, not the constant's, so a changed
	// bound shows up as a failure rather than moving with the test.
	nest := func(wraps int) error {
		err := net.ErrClosed
		for range wraps {
			err = &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: err}
		}
		return err
	}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"already closed alone":             {err: net.ErrClosed},
		"already closed inside a wrap":     {err: &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: net.ErrClosed}},
		"already closed inside a syscall":  {err: &os.SyscallError{Syscall: "close", Err: net.ErrClosed}},
		"already closed inside two wraps":  {err: &net.OpError{Op: "close", Net: "tcp", Addr: stubAddr(credAddr), Err: &os.SyscallError{Syscall: "close", Err: net.ErrClosed}}},
		"already closed under seven wraps": {err: nest(7)},
		"already closed under eight wraps": {err: nest(8), want: "the close failed"},
		"two already-closed children":      {err: errors.Join(net.ErrClosed, net.ErrClosed), want: "the close failed"},
		"the closed child first":           {err: errors.Join(net.ErrClosed, genuine), want: "the close failed"},
		"the genuine child first":          {err: errors.Join(genuine, net.ErrClosed), want: "the close failed"},
		"a closed child and an unknown":    {err: errors.Join(net.ErrClosed, errors.New(credAddr)), want: "the close failed"},
		"a wrapper that reports EIO":       {err: closedWrapperErr{}, want: "the close failed"},
	} {
		t.Run(name, func(t *testing.T) {
			err := closeFailure("OPS_LISTEN_ADDR", tc.err)
			if tc.want == "" {
				if err != nil {
					t.Errorf("closeFailure() = %q, want nil for a result that is only an already-closed condition", err)
				}
				return
			}
			if err == nil {
				t.Fatal("closeFailure() = nil, want the opaque result reported")
			}
			if want := "httpserver: OPS_LISTEN_ADDR could not be closed: " + tc.want; err.Error() != want {
				t.Errorf("closeFailure() = %q, want %q", err, want)
			}
			if strings.Contains(err.Error(), credAddr) {
				t.Errorf("closeFailure() = %q carries the address", err)
			}
		})
	}
	t.Run("the genuine cause stays reachable through a mixed result", func(t *testing.T) {
		err := closeFailure("OPS_LISTEN_ADDR", errors.Join(net.ErrClosed, genuine))
		if !errors.Is(err, syscall.EIO) {
			t.Errorf("errors.Is(%q, EIO) = false, want the genuine failure reachable", err)
		}
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("errors.Is(%q, net.ErrClosed) = false, want the whole result reachable", err)
		}
	})
	t.Run("a wrapper's own EIO stays reachable", func(t *testing.T) {
		err := closeFailure("OPS_LISTEN_ADDR", closedWrapperErr{})
		if !errors.Is(err, syscall.EIO) {
			t.Errorf("errors.Is(%q, EIO) = false, want the failure the wrapper reports reachable", err)
		}
	})
}
