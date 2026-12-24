package ssrf

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/textsafe"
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
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, &mockResolver{}, controlPorts, nil)
			// No port separator, so SplitHostPort fails.
			_, _ = dial(t.Context(), "tcp", hostile)
		},
		"dial bad port": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, &mockResolver{}, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "not-a-port"+huge))
		},
		"dial port not allowed": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, &mockResolver{}, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "9999"))
		},
		"dial dns failed": func(t *testing.T) {
			r := &mockResolver{err: &net.DNSError{Err: "no such host" + hostileRunes, Name: hostile}}
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, r, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "443"))
		},
		"dial no ips resolved": func(t *testing.T) {
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, &mockResolver{}, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "443"))
		},
		"dial resolved ip denied": func(t *testing.T) {
			r := &mockResolver{ips: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, r, controlPorts, nil)
			_, _ = dial(t.Context(), "tcp", net.JoinHostPort(hostile, "443"))
		},
		"dial capped": func(t *testing.T) {
			r := &mockResolver{ips: loopbackIPs(maxDialIPs + 1)}
			dial := safeDialContext(&net.Dialer{Timeout: 50 * time.Millisecond},
				func(netip.Addr) bool { return true }, r, map[uint16]bool{1: true}, nil)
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
			ctrl := safeControl(IsPublicAddr, controlPorts, nil)
			_ = ctrl(t.Context(), "tcp4", net.JoinHostPort(hostile, "443"), nil)
		},
		"control invalid address": func(t *testing.T) {
			ctrl := safeControl(IsPublicAddr, controlPorts, nil)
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
		"zonedAddress":  {netip.MustParseAddr("fe80::1").WithZone(strings.Repeat("z", 90)), "non_public_ip"},
	}
	for name, tc := range denied {
		t.Run(name, func(t *testing.T) {
			buf := captureJSON(t)
			dial := safeDialContext(&net.Dialer{}, IsPublicAddr, &mockResolver{ips: []netip.Addr{tc.ip}}, controlPorts, nil)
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
		})
	}
	t.Run("refusedPort", func(t *testing.T) {
		buf := captureJSON(t)
		dial := safeDialContext(&net.Dialer{}, IsPublicAddr, &mockResolver{ips: []netip.Addr{netip.MustParseAddr("93.184.216.34")}}, controlPorts, nil)
		_, err := dial(t.Context(), "tcp", "h.example.com:43210")
		if err == nil {
			t.Fatal("dial(port 43210) = nil error, want a refusal")
		}
		got := buf.String()
		if !strings.Contains(got, `"reason":"bad_port"`) {
			t.Fatalf("log = %q, want a line naming the port reason", got)
		}
		for _, leak := range []string{`"port"`, "43210"} {
			if strings.Contains(got, leak) {
				t.Errorf("log = %q, want no %q", got, leak)
			}
		}
	})
	t.Run("disallowedNetwork", func(t *testing.T) {
		buf := captureJSON(t)
		control := safeControl(IsPublicAddr, controlPorts, nil)
		if err := control(t.Context(), "udp4", "93.184.216.34:443", nil); err == nil {
			t.Fatal("control(udp4) = nil error, want a refusal")
		}
		got := buf.String()
		if !strings.Contains(got, `"reason":"non_public_ip"`) {
			t.Fatalf("log = %q, want a line naming the network reason", got)
		}
		for _, leak := range []string{`"network"`, "udp4"} {
			if strings.Contains(got, leak) {
				t.Errorf("log = %q, want no %q", got, leak)
			}
		}
	})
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

// logCtxKey marks the context a test dials or redirects with.
type logCtxKey struct{}

// ctxRecorder is a slog.Handler that records each message with the value
// logCtxKey holds in the context the line was logged with.
type ctxRecorder struct {
	mu   sync.Mutex
	recs []string
}

func (*ctxRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *ctxRecorder) WithAttrs([]slog.Attr) slog.Handler     { return h }
func (h *ctxRecorder) WithGroup(string) slog.Handler          { return h }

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
