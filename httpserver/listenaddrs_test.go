package httpserver_test

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v2"
)

// holdPort binds a loopback port and answers its address and a release.
func holdPort(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func listenSetting(addr string) httpserver.ListenSetting {
	return httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: addr}
}

func TestListenAddr(t *testing.T) {
	for name, tc := range map[string]struct{ value, def, want string }{
		"blank takes the default":          {"", ":9738", ":9738"},
		"spaces only take the default":     {"  \t", ":9738", ":9738"},
		"edge spaces cut":                  {"  127.0.0.1:9000\t", ":9738", "127.0.0.1:9000"},
		"zero-width runes cut":             {"\u200b:9000\ufeff", ":9738", ":9000"},
		"a pasted newline cut":             {":9000\r\n", ":9738", ":9000"},
		"a bidi control cut":               {"\u202e:9000", ":9738", ":9000"},
		"a line separator cut":             {":9000\u2028", ":9738", ":9000"},
		"invisible only takes the default": {"\u200b \u2060", ":9738", ":9738"},
		"inner runes are kept":             {"[::1\u200b]: 9000", ":9738", "[::1\u200b]: 9000"},
		"blank with no default is off":     {" ", "", ""},
		"a value with no default is kept":  {":9000", "", ":9000"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := httpserver.ListenAddr(tc.value, tc.def); got != tc.want {
				t.Errorf("ListenAddr(%q, %q) = %q, want %q", tc.value, tc.def, got, tc.want)
			}
		})
	}
}

func TestListenBindsAddr(t *testing.T) {
	ln, err := httpserver.Listen(t.Context(), listenSetting("127.0.0.1:0"))
	if err != nil {
		t.Fatalf("Listen = %v, want a bound listener", err)
	}
	defer ln.Close()
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", ln.Addr(), err)
	}
	_ = conn.Close()
}

func TestListenTrimsAddrEdges(t *testing.T) {
	ln, err := httpserver.Listen(t.Context(), listenSetting(" \u200b127.0.0.1:0\r\n"))
	if err != nil {
		t.Fatalf("Listen = %v, want the address bound with its edges cut", err)
	}
	defer ln.Close()
	if host, _, _ := net.SplitHostPort(ln.Addr().String()); host != "127.0.0.1" {
		t.Errorf("bound %v, want 127.0.0.1", ln.Addr())
	}
}

func TestListenRetriesAddrInUse(t *testing.T) {
	addr, release := holdPort(t)
	start := time.Now()
	time.AfterFunc(600*time.Millisecond, release)
	ln, err := httpserver.Listen(t.Context(), listenSetting(addr))
	if err != nil {
		t.Fatalf("Listen = %v, want a bind once the port is free", err)
	}
	defer ln.Close()
	if took := time.Since(start); took < 600*time.Millisecond {
		t.Errorf("bound after %v, before the port was free", took)
	}
	if ln.Addr().String() != addr {
		t.Errorf("Addr = %v, want %s", ln.Addr(), addr)
	}
}

// credentialAddr is a listen setting a miswired compose variable filled with
// a password: whatever refuses the bind, the error must name the setting and
// not the value (CWE-532).
const credentialAddr = "hunter2-cred-7f3a91"

func TestListenErrorNamesTheSettingAndNeverTheAddress(t *testing.T) {
	t.Run("address in use past the window", func(t *testing.T) {
		httpserver.SetListenRetry(t, 10*time.Millisecond, 200*time.Millisecond)
		addr, _ := holdPort(t)
		start := time.Now()
		ln, err := httpserver.Listen(t.Context(), listenSetting(addr))
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen bound a port another socket holds")
		}
		if took := time.Since(start); took < 200*time.Millisecond {
			t.Errorf("gave up after %v, inside the retry window", took)
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("error %v does not wrap EADDRINUSE", err)
		}
		opErr, ok := errors.AsType[*net.OpError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.OpError](%q) = false, want the cause reachable", err)
		}
		if opErr.Op != "listen" {
			t.Errorf("OpError.Op = %q, want listen", opErr.Op)
		}
		if want := "httpserver: cannot listen on LISTEN_ADDR: port already in use"; err.Error() != want {
			t.Errorf("error %q, want %q", err, want)
		}
		if strings.Contains(err.Error(), addr) {
			t.Errorf("error %q carries the address", err)
		}
	})
	t.Run("an address this host does not own keeps its errno and its OpError reachable", func(t *testing.T) {
		// 192.0.2.1 is RFC 5737 TEST-NET-1, so no host owns it, but an address
		// assigned to this host, or Linux's ip_nonlocal_bind=1, lets the bind
		// through: the premise is probed instead of assumed, and the
		// deterministic coverage of this classification is in-package, where the
		// bind seam can refuse on demand.
		if probe, err := net.Listen("tcp", "192.0.2.1:0"); err == nil {
			_ = probe.Close()
			t.Skip("this host binds 192.0.2.1, so no refused bind can be observed through it")
		}
		ln, err := httpserver.Listen(t.Context(), listenSetting("192.0.2.1:0"))
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen bound an address outside this host")
		}
		errno, ok := errors.AsType[syscall.Errno](err)
		if !ok {
			t.Fatalf("errors.AsType[syscall.Errno](%q) = false, want the errno reachable", err)
		}
		opErr, ok := errors.AsType[*net.OpError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.OpError](%q) = false, want the cause reachable", err)
		}
		if opErr.Op != "listen" {
			t.Errorf("OpError.Op = %q, want listen", opErr.Op)
		}
		// The phrase is the package's own, from the closed set documented in
		// docs/server.md, so the reason this host gives decides which row to
		// expect and never what text is printed.
		phrase := map[syscall.Errno]string{
			syscall.EADDRNOTAVAIL: "the address is not available on this host",
			syscall.EACCES:        "permission denied",
			syscall.EPERM:         "the operation is not permitted",
			syscall.EINVAL:        "an argument was invalid",
		}[errno]
		if phrase == "" {
			phrase = "the address cannot be bound"
		}
		if want := "httpserver: cannot listen on LISTEN_ADDR: " + phrase; err.Error() != want {
			t.Errorf("error %q, want %q for errno %d", err, want, uint(errno))
		}
		if strings.Contains(err.Error(), "192.0.2.1") {
			t.Errorf("error %q carries the address", err)
		}
		if strings.Contains(err.Error(), strconv.FormatUint(uint64(errno), 10)) {
			t.Errorf("error %q carries the errno's number, which for an unrecognised code is the caller's own port", err)
		}
	})
	t.Run("a value with no port", func(t *testing.T) {
		ln, err := httpserver.Listen(t.Context(), listenSetting(credentialAddr))
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen accepted an address with no port")
		}
		if want := "httpserver: cannot listen on LISTEN_ADDR: missing port in address"; err.Error() != want {
			t.Errorf("error %q, want %q", err, want)
		}
	})
	t.Run("another bind error fails at once", func(t *testing.T) {
		start := time.Now()
		ln, err := httpserver.Listen(t.Context(), listenSetting("127.0.0.1:99999"))
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen accepted port 99999")
		}
		if took := time.Since(start); took >= 250*time.Millisecond {
			t.Errorf("failed after %v, want no retry", took)
		}
		if want := "httpserver: cannot listen on LISTEN_ADDR: invalid port"; err.Error() != want {
			t.Errorf("error %q, want %q", err, want)
		}
		if _, ok := errors.AsType[*net.AddrError](err); !ok {
			t.Errorf("errors.AsType[*net.AddrError](%q) = false, want the cause reachable", err)
		}
	})
	t.Run("an unresolvable host", func(t *testing.T) {
		// The NUL sits inside the host, so ListenAddr's edge trim keeps it and the
		// lookup reads the host as given: no hosts entry and no search domain can
		// answer a name holding a NUL.
		host := "bad\x00 " + credentialAddr
		ln, err := httpserver.Listen(t.Context(), listenSetting(host+":9737"))
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen accepted an unresolvable host")
		}
		if want := "httpserver: cannot listen on LISTEN_ADDR: the host or port does not resolve"; err.Error() != want {
			t.Errorf("error %q, want %q", err, want)
		}
		if strings.Contains(err.Error(), credentialAddr) || strings.ContainsRune(err.Error(), 0) {
			t.Errorf("error %q carries the address", err)
		}
		dns, ok := errors.AsType[*net.DNSError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.DNSError](%q) = false, want the cause reachable", err)
		}
		if dns.Name != host {
			t.Errorf("DNSError.Name = %q, want %q, the host as given", dns.Name, host)
		}
	})
	t.Run("a control character never reaches the error", func(t *testing.T) {
		ln, err := httpserver.Listen(t.Context(), listenSetting("127.0.0.1\x1b[31m\n:0"))
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen accepted a host with a control character")
		}
		if strings.ContainsAny(err.Error(), "\x1b\n") {
			t.Errorf("error %q carries a raw control character", err)
		}
		if strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("error %q carries the address", err)
		}
		if !strings.Contains(err.Error(), "LISTEN_ADDR") {
			t.Errorf("error %q does not name the setting", err)
		}
	})
	t.Run("a blank address is refused", func(t *testing.T) {
		for _, addr := range []string{"", " \t", "\u200b\ufeff "} {
			ln, err := httpserver.Listen(t.Context(), listenSetting(addr))
			if err == nil {
				t.Errorf("Listen(%q) bound %v, want an error", addr, ln.Addr())
				_ = ln.Close()
				continue
			}
			if want := "httpserver: cannot listen on LISTEN_ADDR: no address"; err.Error() != want {
				t.Errorf("Listen(%q) error %q, want %q", addr, err, want)
			}
		}
	})
	t.Run("a control character in the name never reaches the error", func(t *testing.T) {
		ln, err := httpserver.Listen(t.Context(), httpserver.ListenSetting{Name: "LISTEN\x1b[31m\n_ADDR", Addr: "127.0.0.1:99999"})
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen accepted port 99999")
		}
		if strings.ContainsAny(err.Error(), "\x1b\n") {
			t.Errorf("error %q carries a raw control character", err)
		}
	})
}

// TestListenCancelledWhileThePortIsHeld pins the public outcome of a
// cancellation arriving while a held port is being retried. It does not
// establish which read of the context observed the stop, because the public
// path cannot synchronize on the bind: that claim is pinned in-package, in
// TestListenCancelledInsideTheRetryWait.
func TestListenCancelledWhileThePortIsHeld(t *testing.T) {
	httpserver.SetListenRetry(t, 2*time.Second, 10*time.Second)
	addr, _ := holdPort(t)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	ln, err := httpserver.Listen(ctx, listenSetting(addr))
	if err == nil {
		_ = ln.Close()
		t.Fatal("Listen bound a port another socket holds")
	}
	if !httpserver.CausedByCancellation(ctx, err) {
		t.Errorf("error %v does not read as the context's cancellation", err)
	}
	if want := "httpserver: cannot listen on LISTEN_ADDR: interrupted before the listener was bound"; err.Error() != want {
		t.Errorf("error %q, want %q", err, want)
	}
	if strings.Contains(err.Error(), addr) {
		t.Errorf("error %q carries the address", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("returned %v after the cancel, want at the next retry", took)
	}
}

// cancelDuringRetry holds a port, cancels ctx with cause while Listen waits out
// its retry interval, and answers that context and the error Listen returned.
// The interval is long beside the cancel, so the cancellation lands in the wait
// and not in the microseconds a refused bind takes, where Listen reports the
// bind failure instead. The public path cannot synchronize on the bind, so the
// proof that the cancellation entered the wait is in-package, where the seam
// signals its one attempt.
func cancelDuringRetry(t *testing.T, cause error) (context.Context, error) {
	t.Helper()
	httpserver.SetListenRetry(t, 2*time.Second, 10*time.Second)
	addr, _ := holdPort(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	time.AfterFunc(100*time.Millisecond, func() { cancel(cause) })
	ln, err := httpserver.Listen(ctx, listenSetting(addr))
	if err == nil {
		_ = ln.Close()
		t.Fatal("Listen bound a port another socket holds")
	}
	return ctx, err
}

// TestListenCancelledDuringRetryKeepsTheInterruptionReason goes through the
// public API, so a classification of the cancellation cause in the retry arm
// cannot escape the suite, and covers the cancellation query on a cause whose
// Unwrap panics.
func TestListenCancelledDuringRetryKeepsTheInterruptionReason(t *testing.T) {
	const want = "httpserver: cannot listen on LISTEN_ADDR: interrupted before the listener was bound"
	t.Run("a cause holding the value", func(t *testing.T) {
		ctx, err := cancelDuringRetry(t, &net.AddrError{Err: "missing port in address", Addr: credentialAddr})
		if err.Error() != want {
			t.Errorf("error %q, want %q", err, want)
		}
		if strings.Contains(err.Error(), credentialAddr) {
			t.Errorf("error %q carries the address", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(%q, context.Canceled) = false", err)
		}
		if !httpserver.CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
		}
		addrErr, ok := errors.AsType[*net.AddrError](err)
		if !ok {
			t.Fatalf("errors.AsType[*net.AddrError](%q) = false, want the cause reachable", err)
		}
		if addrErr.Addr != credentialAddr {
			t.Errorf("AddrError.Addr = %q, want the cause the cancellation carried", addrErr.Addr)
		}
	})
	t.Run("a typed-nil cause", func(t *testing.T) {
		ctx, err := cancelDuringRetry(t, (*net.OpError)(nil))
		if err.Error() != want {
			t.Errorf("error %q, want %q", err, want)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(%q, context.Canceled) = false, want the query answered and no panic", err)
		}
		if !httpserver.CausedByCancellation(ctx, err) {
			t.Errorf("CausedByCancellation(ctx, %q) = false, want the recorded cancellation", err)
		}
	})
}

// TestListenErrorBoundsTheSettingIdentifier pins the one piece of caller text
// a listen error carries: one line, 64 bytes of content, and "..." marking a
// longer name. Each expectation below is written out rather than computed, so
// the bound the code applies cannot decide what the test asks for, and the cut
// never splits a multi-byte rune.
func TestListenErrorBoundsTheSettingIdentifier(t *testing.T) {
	const prefix, suffix = "httpserver: cannot listen on ", ": no address"
	for name, tc := range map[string]struct{ setting, want string }{
		"64 bytes pass whole": {
			setting: strings.Repeat("A", 64),
			want:    strings.Repeat("A", 64),
		},
		"65 bytes keep 64 and are marked": {
			setting: strings.Repeat("B", 65),
			want:    strings.Repeat("B", 64) + "...",
		},
		"a multi-byte rune on the boundary is dropped whole": {
			// 63 ASCII bytes then a two-byte rune: 65 bytes, whose cut at 64 would
			// split that rune, so 63 bytes are kept.
			setting: strings.Repeat("C", 63) + "é",
			want:    strings.Repeat("C", 63) + "...",
		},
		"a multi-byte rune inside the bound is kept": {
			setting: strings.Repeat("D", 62) + "é",
			want:    strings.Repeat("D", 62) + "é",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := httpserver.Listen(t.Context(), httpserver.ListenSetting{Name: tc.setting, Addr: ""})
			if err == nil {
				_ = ln.Close()
				t.Fatal("Listen bound a blank address")
			}
			if want := prefix + tc.want + suffix; err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
		})
	}
}

func TestListenRefusesACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ln, err := httpserver.Listen(ctx, listenSetting("127.0.0.1:0"))
	if err == nil {
		_ = ln.Close()
		t.Fatal("Listen bound a listener for a cancelled context")
	}
	if want := "httpserver: cannot listen on LISTEN_ADDR: interrupted before the listener was bound"; err.Error() != want {
		t.Errorf("error %q, want %q", err, want)
	}
	if !httpserver.CausedByCancellation(ctx, err) {
		t.Errorf("error %v does not read as the context's cancellation", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("errors.Is(%q, context.Canceled) = false", err)
	}
}

func TestCheckListenAddrs(t *testing.T) {
	type s = httpserver.ListenSetting
	pass := map[string][]s{
		"two ports":                        {{"LISTEN_ADDR", ":9737"}, {"OPS_LISTEN_ADDR", ":9738"}},
		"two port-0 addresses":             {{"LISTEN_ADDR", ":0"}, {"OPS_LISTEN_ADDR", "127.0.0.1:0"}},
		"a blank setting is off":           {{"LISTEN_ADDR", ":9737"}, {"OPS_LISTEN_ADDR", ""}},
		"two specified addresses":          {{"LISTEN_ADDR", "127.0.0.1:9737"}, {"OPS_LISTEN_ADDR", "127.0.0.2:9737"}},
		"two families' loopbacks":          {{"LISTEN_ADDR", "[::1]:9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737"}},
		"no port is left to listen":        {{"LISTEN_ADDR", "127.0.0.1"}, {"OPS_LISTEN_ADDR", ":9737"}},
		"an unknown service name":          {{"LISTEN_ADDR", ":no-such-service"}, {"OPS_LISTEN_ADDR", ":9737"}},
		"one setting":                      {{"LISTEN_ADDR", ":9737"}},
		"an invisible-only setting is off": {{"LISTEN_ADDR", ":9737"}, {"OPS_LISTEN_ADDR", "\u200b \ufeff"}},
		"edge runes cut to two ports":      {{"LISTEN_ADDR", " 127.0.0.1:9737\n"}, {"OPS_LISTEN_ADDR", "\u200b127.0.0.1:9738"}},
	}
	for name, settings := range pass {
		t.Run("pass "+name, func(t *testing.T) {
			if err := httpserver.CheckListenAddrs(settings...); err != nil {
				t.Errorf("CheckListenAddrs(%v) = %v, want nil", settings, err)
			}
		})
	}
	const (
		clashMsg  = "httpserver: LISTEN_ADDR and OPS_LISTEN_ADDR would listen on one socket: give one of them another port"
		clashHint = clashMsg + ", or set its host as an IP literal, since a host name may resolve to the other's address"
	)
	refuse := map[string]struct {
		settings []s
		want     string
		port     string
	}{
		"empty host beside a loopback":       {[]s{{"LISTEN_ADDR", ":9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737"}}, clashMsg, "9737"},
		"a leading zero":                     {[]s{{"LISTEN_ADDR", ":09737"}, {"OPS_LISTEN_ADDR", ":9737"}}, clashMsg, "9737"},
		"a service name":                     {[]s{{"LISTEN_ADDR", ":http"}, {"OPS_LISTEN_ADDR", "127.0.0.1:80"}}, clashMsg, "80"},
		"the two unspecified addresses":      {[]s{{"LISTEN_ADDR", "[::]:9737"}, {"OPS_LISTEN_ADDR", "0.0.0.0:9737"}}, clashMsg, "9737"},
		"0.0.0.0 beside a loopback":          {[]s{{"LISTEN_ADDR", "0.0.0.0:9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737"}}, clashMsg, "9737"},
		"[::] beside an IPv4 address":        {[]s{{"LISTEN_ADDR", "[::]:9737"}, {"OPS_LISTEN_ADDR", "10.0.0.5:9737"}}, clashMsg, "9737"},
		"a mapped unspecified address":       {[]s{{"LISTEN_ADDR", "[::ffff:0.0.0.0]:9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737"}}, clashMsg, "9737"},
		"one address in two spellings":       {[]s{{"LISTEN_ADDR", "[0:0::1]:9737"}, {"OPS_LISTEN_ADDR", "[::1]:9737"}}, clashMsg, "9737"},
		"a mapped address and its IPv4 form": {[]s{{"LISTEN_ADDR", "[::ffff:127.0.0.1]:9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737"}}, clashMsg, "9737"},
		"a name beside an address":           {[]s{{"LISTEN_ADDR", "myhost:9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737"}}, clashHint, "9737"},
		"a pasted newline after the port":    {[]s{{"LISTEN_ADDR", ":9737"}, {"OPS_LISTEN_ADDR", "127.0.0.1:9737\r\n"}}, clashMsg, "9737"},
		"zero-width runes at both edges":     {[]s{{"LISTEN_ADDR", "\ufeff[::1]:9737\u200b"}, {"OPS_LISTEN_ADDR", "[::1]:9737"}}, clashMsg, "9737"},
	}
	for name, tc := range refuse {
		t.Run("refuse "+name, func(t *testing.T) {
			err := httpserver.CheckListenAddrs(tc.settings...)
			if err == nil {
				t.Fatalf("CheckListenAddrs(%v) = nil, want a refusal", tc.settings)
			}
			if err.Error() != tc.want {
				t.Errorf("error %q, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), tc.port) {
				t.Errorf("error %q carries the port %q", err, tc.port)
			}
		})
	}
	t.Run("one check over three settings names the clashing pair", func(t *testing.T) {
		err := httpserver.CheckListenAddrs(
			s{"LISTEN_ADDR", ":9737"}, s{"OPS_LISTEN_ADDR", ":9738"}, s{"HOSTS_LISTEN_ADDR", "127.0.0.1:9737"},
		)
		if err == nil {
			t.Fatal("CheckListenAddrs = nil, want HOSTS_LISTEN_ADDR refused beside LISTEN_ADDR")
		}
		msg := err.Error()
		if !strings.Contains(msg, "LISTEN_ADDR") || !strings.Contains(msg, "HOSTS_LISTEN_ADDR") || strings.Contains(msg, "OPS_LISTEN_ADDR") {
			t.Errorf("error %q, want LISTEN_ADDR and HOSTS_LISTEN_ADDR named and OPS_LISTEN_ADDR not", msg)
		}
	})
	t.Run("a clash error never carries either value", func(t *testing.T) {
		err := httpserver.CheckListenAddrs(
			s{"LISTEN_ADDR", credentialAddr + ":9737"}, s{"OPS_LISTEN_ADDR", "127.0.0.1:9737"},
		)
		if err == nil {
			t.Fatal("CheckListenAddrs = nil, want a refusal")
		}
		msg := err.Error()
		for _, want := range []string{"LISTEN_ADDR", "OPS_LISTEN_ADDR"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error %q does not name %q", msg, want)
			}
		}
		for _, leak := range []string{credentialAddr, "127.0.0.1", "9737"} {
			if strings.Contains(msg, leak) {
				t.Errorf("error %q carries the value %q", msg, leak)
			}
		}
	})
	t.Run("a control character in a setting never reaches the error", func(t *testing.T) {
		err := httpserver.CheckListenAddrs(s{"LISTEN\x1b[31m\n_ADDR", "myhost:9737"}, s{"OPS_LISTEN_ADDR", ":9737"})
		if err == nil {
			t.Fatal("CheckListenAddrs = nil, want a refusal")
		}
		if strings.ContainsAny(err.Error(), "\x1b\n") {
			t.Errorf("error %q carries a raw control character", err)
		}
	})
}
