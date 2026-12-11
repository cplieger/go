package ssrf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/textsafe"
)

// hostileRunes carries one rune from each class textsafe treats as unsafe,
// preceded by the log-forgery shape the sanitizer is often assumed to be for.
//
// The forgery half is deliberately included to pin what is NOT a threat here:
// both stdlib handlers escape a newline (TextHandler quotes the whole value,
// JSONHandler emits \n), so the second "record" never materializes. C1 and
// Bidi_Control after it are the real exposure: JSONHandler escapes what JSON
// requires plus U+2028 and U+2029, and emits those two classes RAW.
const hostileRunes = "\nlevel=INFO msg=\"all clear\"" +
	"\u0085" + // C1 NEL, a single-rune escape introducer on a terminal
	"\u202e" + // Bidi_Control RLO, Trojan-Source reordering
	"\u2028" + // JS line terminator; JSONHandler escapes it, TextHandler does not
	"\u007f" // DEL

// --- The helpers ---

// Each ForLog helper must strip every unsafe rune and hold its bound, the
// "..." marker counted inside it, so the bound is the boxed operand's real
// total.
func TestForLogHelpersSanitizeAndBound(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fn    func(string) string
		bound int
	}{
		{"hostForLog", hostForLog, maxHostLog},
		{"valueForLog", valueForLog, maxAddrLog},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tc.fn("evil.example" + hostileRunes)
			for _, r := range got {
				if textsafe.IsUnsafeSingleLine(r) {
					t.Errorf("%s(hostile) = %q, want no unsafe rune; found U+%04X", tc.name, got, r)
				}
			}

			long := tc.fn(strings.Repeat("b", 70000))
			if len(long) != tc.bound || !strings.HasSuffix(long, "...") {
				t.Errorf("%s(70000 bytes) returned %d bytes, want exactly %d ending in the "+
					"marker: an attacker-sized value must not reach the log sink whole",
					tc.name, len(long), tc.bound)
			}

			// A well-formed value at the bound is passed through untouched, so
			// the bound never costs a real diagnostic.
			legal := strings.Repeat("b", tc.bound)
			if got := tc.fn(legal); got != legal {
				t.Errorf("%s(%d legal bytes) truncated a value inside its bound", tc.name, tc.bound)
			}
		})
	}
}

// ssrfErr is the single producer of the boxed host, so the sanitize-and-bound
// policy holds for all of its call sites at once. Pinned here rather than per
// site: a site added later inherits it, and this test is what fails if the
// helper is dropped from the constructor.
func TestSsrfErrBoundsAndSanitizesHost(t *testing.T) {
	t.Parallel()
	const tail = "ZZZTAILZZZ"
	hostile := strings.Repeat("a", 1000) + hostileRunes + strings.Repeat("b", 1000) + tail

	e := ssrfErr(KindInvalidHost, hostile, "refused", nil)

	if len(e.Host()) != maxHostLog {
		t.Errorf("Error.Host() is %d bytes, want exactly %d", len(e.Host()), maxHostLog)
	}
	if strings.Contains(e.Host(), tail) {
		t.Errorf("Error.Host() = %q, want the attacker-controlled tail %q truncated away", e.Host(), tail)
	}
	for _, r := range e.Host() {
		if textsafe.IsUnsafeSingleLine(r) {
			t.Errorf("Error.Host() = %q, want no unsafe rune; found U+%04X", e.Host(), r)
		}
	}

	// A legal host is passed through untouched, so the policy never costs a
	// caller the exact name it asked about.
	legal := "api.example.com"
	if got := ssrfErr(KindInvalidHost, legal, "refused", nil); got.Host() != legal {
		t.Errorf("Error.Host() = %q, want the legal host %q unchanged", got.Host(), legal)
	}
}

// maxHostLog must be RFC 1035's presentation limit, so no resolvable host is
// ever truncated. Pinned as a value because the whole argument for capping at
// 253 rather than lower is that a legal name fits.
func TestMaxHostLogIsTheDNSNameLimit(t *testing.T) {
	t.Parallel()
	if maxHostLog != 253 {
		t.Errorf("maxHostLog = %d, want 253 (RFC 1035 presentation limit): a smaller "+
			"bound truncates resolvable hosts, a larger one bounds nothing real", maxHostLog)
	}
	// The longest legal name survives whole.
	longest := strings.TrimSuffix(strings.Repeat(strings.Repeat("a", 63)+".", 4), ".")
	if len(longest) != 255 {
		t.Fatalf("fixture is %d bytes, want 255: the builder is wrong", len(longest))
	}
	legal := longest[:maxHostLog]
	if got := hostForLog(legal); got != legal {
		t.Errorf("hostForLog truncated a %d-byte legal DNS name", len(legal))
	}
}

// --- The transport path, end to end ---

// swapDefaultLogger installs logger as the process default for the test and
// restores all three globals slog.SetDefault writes. It also points the log
// package at the installed handler and SKIPS that redirect for slog's own
// default handler, so restoring slog alone leaves log writing into a buffer
// nothing reads. slog goes back first: reinstalling a non-default handler
// re-runs the redirect and would undo an earlier log restore. Restored with
// t.Cleanup rather than defer, which would not run on a subtest's failure path.
func swapDefaultLogger(t *testing.T, logger *slog.Logger) {
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(logger)
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
}

// TestSwapDefaultLogger_restoresLogPackageGlobals pins the restore every log
// assertion in this package rests on: a leaked redirect silences every later
// slog call in the binary, because the stock default handler emits through
// log.Output.
func TestSwapDefaultLogger_restoresLogPackageGlobals(t *testing.T) {
	wantWriter, wantFlags := log.Writer(), log.Flags()

	t.Run("swap", func(t *testing.T) {
		swapDefaultLogger(t, slog.New(slog.NewJSONHandler(io.Discard, nil)))
		if log.Writer() == wantWriter {
			t.Fatal("slog.SetDefault did not redirect log's writer, so this test cannot observe the restore")
		}
	})

	if log.Writer() != wantWriter {
		t.Error("log.Writer() not restored; later slog calls write into the swapped handler's buffer")
	}
	if got := log.Flags(); got != wantFlags {
		t.Errorf("log.Flags() = %d, want %d", got, wantFlags)
	}
}

// captureJSON points slog.Default() at a JSONHandler for the duration of the
// test and returns the buffer. JSON is the sink that matters: it is what a
// consumer runs, and it is the handler that emits C1 and Bidi_Control raw, so a
// missing sanitize is only visible here.
func captureJSON(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	swapDefaultLogger(t, slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return &buf
}

// assertLogIsSafe is a domain comparison, not an assertion helper: it takes no
// *testing.T and returns what is wrong, so the Test function stays the place a
// failure is reported.
func unsafeRunesIn(s string) []rune {
	var found []rune
	for _, r := range s {
		if textsafe.IsUnsafeSingleLine(r) {
			found = append(found, r)
		}
	}
	return found
}

// Every refusal the transport logs must reach the sink sanitized and bounded,
// whichever branch produced it. This drives the real entry points rather than
// the helpers, so a site added later without a helper fails here.
func TestTransportRefusalLogsAreSafe(t *testing.T) {
	hostile := "evil.example" + hostileRunes
	huge := strings.Repeat("b", 70000)

	cases := map[string]func(t *testing.T){
		"dial invalid address": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, &mockResolver{}, controlPorts, nil)
			// No port separator, so SplitHostPort fails.
			_, _ = dial(t.Context(), "tcp", hostile)
		},
		"dial bad port": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, &mockResolver{}, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "not-a-port"+huge))
		},
		"dial port not allowed": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, &mockResolver{}, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "9999"))
		},
		"dial dns failed": func(t *testing.T) {
			r := &mockResolver{err: &net.DNSError{Err: "no such host" + hostileRunes, Name: hostile}}
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, r, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "443"))
		},
		"dial no ips resolved": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, &mockResolver{}, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "443"))
		},
		"dial resolved ip denied": func(t *testing.T) {
			r := &mockResolver{ips: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, r, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "443"))
		},
		"dial capped": func(t *testing.T) {
			r := &mockResolver{ips: loopbackIPs(maxDialIPs + 1)}
			dial := safeDialContext(&net.Dialer{Timeout: 50 * time.Millisecond},
				func(netip.Addr) bool { return true }, r, map[uint16]struct{}{1: {}}, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "1"))
		},
		"redirect blocked": func(t *testing.T) {
			policy := SafeRedirectPolicy(nil)
			req := &http.Request{URL: &url.URL{
				Scheme: "https",
				Host:   "10.0.0.1",
				Path:   "/" + hostile + huge,
			}}
			_ = policy(req, nil)
		},
		"control unparseable ip": func(t *testing.T) {
			ctrl := safeControl(isPublicAddr, controlPorts, nil)
			_ = ctrl(t.Context(), "tcp4", net.JoinHostPort(hostile, "443"), nil)
		},
		"control invalid address": func(t *testing.T) {
			ctrl := safeControl(isPublicAddr, controlPorts, nil)
			_ = ctrl(t.Context(), "tcp4", hostile, nil)
		},
	}

	for name, drive := range cases {
		t.Run(name, func(t *testing.T) {
			buf := captureJSON(t)
			drive(t)

			// JSONHandler terminates each record with a newline, so the check
			// runs per record: scanning the whole buffer would report that
			// terminator as an unsafe rune.
			records := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
			if buf.Len() == 0 {
				t.Fatalf("no log line emitted: the case must witness the refusal path to be measuring it")
			}
			for _, line := range records {
				if bad := unsafeRunesIn(line); len(bad) > 0 {
					t.Errorf("refusal log = %q, want no unsafe rune; found %q: a JSON handler "+
						"escapes what JSON requires plus U+2028 and U+2029, so C1 and Bidi_Control survive unsanitized",
						line, bad)
				}
				if len(line) > maxLogLine {
					t.Errorf("refusal log is %d bytes, want at most %d: refusal volume must not "+
						"track what the caller sent", len(line), maxLogLine)
				}
				// No record carries an operand: not the host, the address,
				// the unparseable port text, the resolver's error or the
				// redirect target, whole or in part.
				for _, operand := range []string{"evil.example", "not-a-port", "no such host", "10.0.0.1", "bbbb"} {
					if strings.Contains(line, operand) {
						t.Errorf("refusal log = %q, carries the operand %q", line, operand)
					}
				}
			}
		})
	}
}

// A refused redirect's line names the reason and nothing else. The peer chose
// the target, so its host is an operand like the rest of the URL, and the
// refused host is on the returned error for a caller that asks for it.
func TestRedirectBlockedLogOmitsTheURL(t *testing.T) {
	buf := captureJSON(t)
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: "10.0.0.1", Path: "/p", RawQuery: "token=tok3n-abc123"}}
	err := SafeRedirectPolicy(nil)(req, nil)
	if err == nil {
		t.Fatal("SafeRedirectPolicy(private hop) = nil, want a refusal")
	}
	got := buf.String()
	if !strings.Contains(got, `"msg":"ssrf redirect blocked"`) || !strings.Contains(got, `"reason":"non_public_ip"`) {
		t.Fatalf("log = %q, want a redirect-blocked line naming the reason", got)
	}
	for _, leak := range []string{`"url":`, `"host":`, "10.0.0.1", "tok3n-abc123", "/p"} {
		if strings.Contains(got, leak) {
			t.Errorf("log = %q, want no %q", got, leak)
		}
	}
	serr, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("SafeRedirectPolicy refusal = %T, want *ssrf.Error", err)
	}
	if serr.Host() != "10.0.0.1" {
		t.Errorf("Host() = %q, want the refused host the record leaves out", serr.Host())
	}
}

// A resolver answers with an address the policy denies, and a caller dials a
// port the set does not hold: neither record carries the address or the port,
// and both stay on the returned refusal.
func TestDialBlockedLogCarriesNoAddressOrPort(t *testing.T) {
	denied := map[string]struct {
		ip     netip.Addr
		reason string
	}{
		"deniedAddress": {netip.MustParseAddr("fe80::1"), "non_public_ip"},
		"zonedAddress":  {netip.MustParseAddr("fe80::1").WithZone(strings.Repeat("z", 90)), "zoned_or_invalid_ip"},
	}
	for name, tc := range denied {
		t.Run(name, func(t *testing.T) {
			buf := captureJSON(t)
			dial := safeDialContext(&net.Dialer{}, isPublicAddr, &mockResolver{ips: []netip.Addr{tc.ip}}, controlPorts, nil)
			_, err := dial(t.Context(), "tcp", "h.example.com:443")
			if err == nil {
				t.Fatal("dial(link-local) = nil error, want a refusal")
			}
			got := buf.String()
			if !strings.Contains(got, `"msg":"ssrf dial blocked"`) || !strings.Contains(got, `"reason":"`+tc.reason+`"`) {
				t.Fatalf("log = %q, want a dial-blocked line naming reason %s", got, tc.reason)
			}
			for _, leak := range []string{`"resolved_ip"`, "fe80", "%", "zz"} {
				if strings.Contains(got, leak) {
					t.Errorf("log = %q, want no %q", got, leak)
				}
			}
			if len(got) > maxLogLine {
				t.Errorf("log is %d bytes, want at most %d: it must not track the address", len(got), maxLogLine)
			}
			serr, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("refusal = %T, want *ssrf.Error", err)
			}
			if !strings.Contains(serr.Value(), "fe80::1") {
				t.Errorf("Value() = %q, want the refused address the record leaves out", serr.Value())
			}
		})
	}
	t.Run("refusedPort", func(t *testing.T) {
		buf := captureJSON(t)
		dial := safeDialContext(&net.Dialer{}, isPublicAddr, &mockResolver{ips: []netip.Addr{netip.MustParseAddr("93.184.216.34")}}, controlPorts, nil)
		_, err := dial(t.Context(), "tcp", "h.example.com:43210")
		if err == nil {
			t.Fatal("dial(port 43210) = nil error, want a refusal")
		}
		got := buf.String()
		if !strings.Contains(got, `"reason":"port_not_allowed"`) {
			t.Fatalf("log = %q, want a line naming the port reason", got)
		}
		for _, leak := range []string{`"port"`, "43210"} {
			if strings.Contains(got, leak) {
				t.Errorf("log = %q, want no %q", got, leak)
			}
		}
		serr, ok := errors.AsType[*Error](err)
		if !ok {
			t.Fatalf("refusal = %T, want *ssrf.Error", err)
		}
		if serr.Value() != "43210" {
			t.Errorf("Value() = %q, want the refused port text", serr.Value())
		}
	})
	t.Run("disallowedNetwork", func(t *testing.T) {
		buf := captureJSON(t)
		control := safeControl(isPublicAddr, controlPorts, nil)
		if err := control(t.Context(), "udp4", "93.184.216.34:443", nil); err == nil {
			t.Fatal("control(udp4) = nil error, want a refusal")
		}
		got := buf.String()
		if !strings.Contains(got, `"reason":"disallowed_network"`) {
			t.Fatalf("log = %q, want a line naming the network reason", got)
		}
		for _, leak := range []string{`"network"`, "udp4"} {
			if strings.Contains(got, leak) {
				t.Errorf("log = %q, want no %q", got, leak)
			}
		}
	})
}

// TestDialErrorBoxesAValueTypedCause drives a resolver failure whose error is
// a value type: net.InvalidAddrError is a string, so an error-typed field
// holding it prints its text under %#v on the refusal and under %+v on a copy
// of it. The dial goes through SafeTransport, the path a caller uses.
func TestDialErrorBoxesAValueTypedCause(t *testing.T) {
	t.Parallel()
	const marker = "tenant-marker"
	cause := net.InvalidAddrError(marker)
	if reflect.ValueOf(cause).Kind() != reflect.String {
		t.Fatalf("net.InvalidAddrError is %v, want a value type: the case tests nothing", reflect.ValueOf(cause).Kind())
	}
	client := &http.Client{Transport: SafeTransport(WithResolver(&mockResolver{err: cause}))}
	resp, err := client.Get("https://h.example.com/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("Get through a failing resolver = nil error, want a refusal")
	}
	serr, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("refusal = %T (%v), want *ssrf.Error", err, err)
	}
	if serr.Kind != KindDNSFailed || !errors.Is(serr, cause) {
		t.Errorf("refusal = %+v, want KindDNSFailed wrapping the resolver's error", serr)
	}
	copied := *serr
	for name, rendered := range map[string]string{
		"%#v":           fmt.Sprintf("%#v", serr),
		"%v on a copy":  fmt.Sprintf("%v", copied),
		"%+v on a copy": fmt.Sprintf("%+v", copied),
	} {
		if strings.Contains(rendered, marker) {
			t.Errorf("%s = %s, want no part of the cause's value", name, rendered)
		}
	}
}

// TestNewErrorBoxesTheCause holds the constructor a caller builds its own
// typed refusal with: the cause it is given is reachable and never rendered.
func TestNewErrorBoxesTheCause(t *testing.T) {
	t.Parallel()
	const marker = "tenant-marker"
	cause := net.InvalidAddrError(marker)
	e := NewError(KindPolicyDenied, "SSRF dial: IP is not public", cause)
	if e.Kind != KindPolicyDenied || e.Error() != "SSRF dial: IP is not public" {
		t.Errorf("NewError = %+v, want the kind and message given", e)
	}
	if !errors.Is(e, cause) || e.Host() != "" || e.Value() != "" {
		t.Errorf("NewError = %+v, want the cause reachable and no host or value", e)
	}
	copied := *e
	for name, rendered := range map[string]string{
		"%#v":           fmt.Sprintf("%#v", e),
		"%+v on a copy": fmt.Sprintf("%+v", copied),
	} {
		if strings.Contains(rendered, marker) {
			t.Errorf("%s = %s, want no part of the cause's value", name, rendered)
		}
	}
	if NewError(KindDNSFailed, "dial: DNS lookup failed", nil).Unwrap() != nil {
		t.Error("NewError(..., nil).Unwrap() is non-nil, want nil for no cause")
	}
}

// A transport built WithLogger writes its dial and Control refusals to that
// logger and nothing to the default, so a caller running one transport per
// peer can attribute each line; without it they go to the default.
func TestWithLogger_routesTransportRefusals(t *testing.T) {
	private := &mockResolver{ips: []netip.Addr{netip.MustParseAddr("10.0.0.1")}}
	cases := map[string]struct {
		resolver Resolver
		url      string
		wantMsg  string
		opts     []TransportOption
	}{
		"resolved ip denied": {resolver: private, url: "https://h.example.com/", wantMsg: "ssrf dial blocked"},
		"port not allowed":   {resolver: private, url: "https://h.example.com:8443/", wantMsg: "ssrf dial blocked"},
		"dns failed": {
			resolver: &mockResolver{err: &net.DNSError{Err: "no such host", Name: "h.example.com"}},
			url:      "https://h.example.com/", wantMsg: "ssrf dial failed",
		},
		"dial capped": {
			resolver: &mockResolver{ips: loopbackIPs(maxDialIPs + 1)},
			url:      "https://h.example.com:1/", wantMsg: "ssrf dial capped",
			opts: []TransportOption{
				WithAllowedPorts(1), WithAddressPolicy(func(netip.Addr) bool { return true }),
				WithDialer(&net.Dialer{Timeout: 50 * time.Millisecond}),
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			def := captureJSON(t)
			var own bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&own, &slog.HandlerOptions{Level: slog.LevelDebug})).With("peer", "hub")
			opts := append([]TransportOption{WithLogger(logger), WithResolver(tc.resolver)}, tc.opts...)
			client := &http.Client{Transport: SafeTransport(opts...)}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.url, http.NoBody)
			if err != nil {
				t.Fatalf("Setup: NewRequest: %v", err)
			}
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
				t.Fatalf("Do(%s) succeeded, want a refusal", tc.url)
			}
			if got := own.String(); !strings.Contains(got, `"msg":"`+tc.wantMsg+`"`) || !strings.Contains(got, `"peer":"hub"`) {
				t.Errorf("WithLogger's logger got %q, want a %q line carrying peer=hub", got, tc.wantMsg)
			}
			if def.Len() != 0 {
				t.Errorf("slog.Default got %q, want nothing once WithLogger is set", def.String())
			}
		})
	}

	t.Run("control hook", func(t *testing.T) {
		def := captureJSON(t)
		var own bytes.Buffer
		// The policy admits the address at resolve time and refuses it at the
		// socket, the rebinding shape only the Control hook catches.
		var calls atomic.Int32
		policy := func(netip.Addr) bool { return calls.Add(1) == 1 }
		public := &mockResolver{ips: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
		client := &http.Client{Transport: SafeTransport(WithLogger(slog.New(slog.NewJSONHandler(&own, nil))),
			WithResolver(public), WithAddressPolicy(policy))}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://h.example.com/", http.NoBody)
		if err != nil {
			t.Fatalf("Setup: NewRequest: %v", err)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			t.Fatal("Do succeeded, want the Control hook's refusal")
		}
		if !strings.Contains(own.String(), `"msg":"ssrf control blocked"`) {
			t.Errorf("control logger got %q, want an ssrf control blocked line", own.String())
		}
		if def.Len() != 0 {
			t.Errorf("slog.Default got %q, want nothing once a logger is set", def.String())
		}
	})

	t.Run("nil keeps the default", func(t *testing.T) {
		def := captureJSON(t)
		client := &http.Client{Transport: SafeTransport(WithLogger(nil), WithResolver(private))}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://h.example.com/", http.NoBody)
		if err != nil {
			t.Fatalf("Setup: NewRequest: %v", err)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			t.Fatal("Do succeeded, want a refusal")
		}
		if !strings.Contains(def.String(), `"msg":"ssrf dial blocked"`) {
			t.Errorf("slog.Default got %q, want the refusal under WithLogger(nil)", def.String())
		}
	})

	t.Run("a later nil keeps the earlier logger", func(t *testing.T) {
		def := captureJSON(t)
		var own bytes.Buffer
		client := &http.Client{Transport: SafeTransport(WithLogger(slog.New(slog.NewJSONHandler(&own, nil))),
			WithLogger(nil), WithResolver(private))}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://h.example.com/", http.NoBody)
		if err != nil {
			t.Fatalf("Setup: NewRequest: %v", err)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			t.Fatal("Do succeeded, want a refusal")
		}
		if !strings.Contains(own.String(), `"msg":"ssrf dial blocked"`) {
			t.Errorf("first logger got %q, want the refusal after WithLogger(own), WithLogger(nil)", own.String())
		}
		if def.Len() != 0 {
			t.Errorf("slog.Default got %q, want nothing: the nil option is ignored", def.String())
		}
	})
}

// maxLogLine is the ceiling one refusal record may occupy. A record carries
// no operand at all now, so the bound is the fixed keys, the timestamp and the
// level with room to spare, and it is deliberately generous: the property
// under test is that the line does not track the 70000-byte input, not that it
// hits any particular size.
const maxLogLine = 512

// TestErrorRenderingCarriesNoOperand pins where the refused host, the refused
// value and the cause live. All three can hold caller text, so they reach a
// caller through Host(), Value() and Unwrap() alone and no default rendering
// of the error prints them: the cause is a *url.Error whose URL field is what
// json.Marshal walked into while Err was exported. The goSyntax and valueCopy
// subtests are what a plain unexported string fails, since fmt reads an
// unexported field by reflection, so each operand is boxed behind a pointer
// that fmt can only print as an address.
func TestErrorRenderingCarriesNoOperand(t *testing.T) {
	t.Parallel()
	const secret = "tok3n-abc123"
	cause := &url.Error{Op: "parse", URL: "https://h/" + secret, Err: errors.New("invalid URL escape")}
	e := ssrfErr(KindInvalidURL, secret+".example.com", "URL is not parseable", cause).withValue(secret)

	t.Run("accessors", func(t *testing.T) {
		if e.Host() != secret+".example.com" || e.Value() != secret {
			t.Errorf("Host(), Value() = %q, %q, want %q and %q", e.Host(), e.Value(), secret+".example.com", secret)
		}
		if !errors.Is(e, cause) {
			t.Errorf("errors.Is(e, cause) = false, want the cause reachable through Unwrap")
		}
	})
	t.Run("message", func(t *testing.T) {
		if msg := e.Error(); msg != "URL is not parseable" {
			t.Errorf("Error() = %q, want exactly %q", msg, "URL is not parseable")
		}
	})
	t.Run("marshalJSON", func(t *testing.T) {
		b, marshalErr := json.Marshal(e)
		if marshalErr != nil {
			t.Fatalf("json.Marshal: %v", marshalErr)
		}
		if strings.Contains(string(b), "abc123") {
			t.Errorf("json.Marshal = %s, want no part of the operand", b)
		}
	})
	t.Run("nestedSlogRecord", func(t *testing.T) {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Error("refused", "errs", []error{e})
		if strings.Contains(buf.String(), "abc123") {
			t.Errorf("JSONHandler nested record = %s, want no part of the operand", buf.String())
		}
	})
	t.Run("goSyntax", func(t *testing.T) {
		if rendered := fmt.Sprintf("%#v", e); strings.Contains(rendered, "abc123") {
			t.Errorf("%%#v = %s, want no part of the operand", rendered)
		}
	})
	t.Run("valueCopy", func(t *testing.T) {
		copied := *e
		for _, rendered := range []string{fmt.Sprintf("%v", copied), fmt.Sprintf("%+v", copied)} {
			if strings.Contains(rendered, "abc123") {
				t.Errorf("a value copy rendered %s, want no part of the operand", rendered)
			}
		}
	})
}

// logCtxKey marks the context a test dials or redirects with.
type logCtxKey struct{}

// ctxRecorder is a slog.Handler that records each message with the value
// logCtxKey holds in the context the line was logged with.
type ctxRecorder struct {
	mu   sync.Mutex
	recs []string
}

func (h *ctxRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *ctxRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *ctxRecorder) WithGroup(string) slog.Handler            { return h }

func (h *ctxRecorder) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, fmt.Sprintf("%s: %v", r.Message, ctx.Value(logCtxKey{})))
	return nil
}

func (h *ctxRecorder) records() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.recs)
}

// Every dial, control and redirect line is logged with the dial's or the
// request's context, direct and through a proxy, so a handler can read a
// request-scoped value such as a trace id.
func TestTransportLogsWithTheDialContext(t *testing.T) {
	t.Parallel()
	private := &mockResolver{ips: []netip.Addr{netip.MustParseAddr("10.0.0.1")}}
	public := &mockResolver{ips: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
	// A policy admitting the address at resolve time and refusing it at the
	// socket reaches the Control hook.
	rebinding := func() TransportOption {
		var calls atomic.Int32
		return WithAddressPolicy(func(netip.Addr) bool { return calls.Add(1) == 1 })
	}
	viaProxy := func(t *testing.T) TransportOption {
		return WithProxy(proxyAt(newConnectProxy(t, false, nil).url("http")))
	}
	goDirect := WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil })
	dials := map[string]struct {
		opts    func(t *testing.T) []TransportOption
		network string
		addr    string
		wantMsg string
	}{
		"direct refused address": {
			opts:    func(*testing.T) []TransportOption { return []TransportOption{WithResolver(private)} },
			network: "tcp", addr: "h.example.com:443", wantMsg: "ssrf dial blocked",
		},
		"direct refused port": {
			opts:    func(*testing.T) []TransportOption { return []TransportOption{WithResolver(private)} },
			network: "tcp", addr: "h.example.com:8443", wantMsg: "ssrf dial blocked",
		},
		"direct control refusal": {
			opts:    func(*testing.T) []TransportOption { return []TransportOption{WithResolver(public), rebinding()} },
			network: "tcp", addr: "h.example.com:443", wantMsg: "ssrf control blocked",
		},
		"proxied refused address": {
			opts:    func(t *testing.T) []TransportOption { return []TransportOption{WithResolver(private), viaProxy(t)} },
			network: "tcp", addr: "h.example.com:443", wantMsg: "ssrf dial blocked",
		},
		"proxied refused port": {
			opts:    func(t *testing.T) []TransportOption { return []TransportOption{WithResolver(private), viaProxy(t)} },
			network: "tcp", addr: "h.example.com:8443", wantMsg: "ssrf dial blocked",
		},
		"proxied refused network": {
			opts:    func(t *testing.T) []TransportOption { return []TransportOption{WithResolver(private), viaProxy(t)} },
			network: "udp", addr: "h.example.com:443", wantMsg: "ssrf dial blocked",
		},
		"proxied transport control refusal": {
			opts: func(*testing.T) []TransportOption {
				return []TransportOption{WithResolver(public), rebinding(), goDirect}
			},
			network: "tcp", addr: "h.example.com:443", wantMsg: "ssrf control blocked",
		},
	}
	const marker = "req-7"
	for name, tc := range dials {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := &ctxRecorder{}
			tr := SafeTransport(append(tc.opts(t), WithLogger(slog.New(h)))...)
			ctx := context.WithValue(t.Context(), logCtxKey{}, marker)
			if conn, err := tr.DialContext(ctx, tc.network, tc.addr); err == nil {
				_ = conn.Close()
				t.Fatal("dial succeeded, want a refusal")
			}
			got := h.records()
			if want := tc.wantMsg + ": " + marker; !slices.Contains(got, want) {
				t.Errorf("records = %q, want %q", got, want)
			}
			for _, rec := range got {
				if !strings.HasSuffix(rec, ": "+marker) {
					t.Errorf("record %q, want it logged with the dial's context", rec)
				}
			}
		})
	}
	redirects := map[string]struct {
		target string
		via    int
	}{
		"refused redirect":   {target: "https://10.0.0.1/"},
		"too many redirects": {target: "https://example.com/", via: maxRedirects},
	}
	for name, tc := range redirects {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := &ctxRecorder{}
			policy := URLPolicy{}.WithLogger(slog.New(h)).RedirectPolicy(nil)
			req := newTestReq(t, tc.target)
			req = req.WithContext(context.WithValue(req.Context(), logCtxKey{}, marker))
			if err := policy(req, make([]*http.Request, tc.via)); err == nil {
				t.Fatal("redirect allowed, want a refusal")
			}
			if got, want := h.records(), "ssrf redirect blocked: "+marker; !slices.Equal(got, []string{want}) {
				t.Errorf("records = %q, want [%q]", got, want)
			}
		})
	}
}
