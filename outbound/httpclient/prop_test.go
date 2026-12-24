package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/urlform"
	"pgregory.net/rapid"
)

func TestJitteredBackoff_property(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		d := time.Duration(rapid.Int64Range(1, math.MaxInt64/2).Draw(t, "duration"))
		result := JitteredBackoff(d)
		half := d / 2
		if result < half {
			t.Fatalf("JitteredBackoff(%v) = %v, want >= %v", d, result, half)
		}
		if result > d {
			t.Fatalf("JitteredBackoff(%v) = %v, want <= %v", d, result, d)
		}
	})
}

func TestSafeDouble_property(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		d := time.Duration(rapid.Int64Range(1, math.MaxInt64).Draw(t, "duration"))
		result := SafeDouble(d)
		if result < d {
			t.Fatalf("SafeDouble(%v) = %v, want >= %v", d, result, d)
		}
		doubled := d * 2
		if doubled >= d {
			if result != doubled {
				t.Fatalf("SafeDouble(%v) = %v, want %v", d, result, doubled)
			}
		} else {
			if result != time.Duration(math.MaxInt64) {
				t.Fatalf("SafeDouble(%v) = %v, want MaxInt64 on overflow", d, result)
			}
		}
	})
}

func FuzzParseRetryAfter(f *testing.F) {
	f.Add("")
	f.Add("60")
	f.Add("-1")
	f.Add("0")
	f.Add("3600")
	f.Add("garbage!@#$%")
	f.Add("  30  ")
	f.Add("\t60\n")
	f.Add("Mon, 02 Jan 2006 15:04:05 GMT")

	f.Fuzz(func(t *testing.T, val string) {
		d := ParseRetryAfter(val)
		if d < 0 {
			t.Fatalf("ParseRetryAfter(%q) returned negative: %v", val, d)
		}
		if d > RetryAfterCap {
			t.Fatalf("ParseRetryAfter(%q) = %v exceeds cap %v", val, d, RetryAfterCap)
		}
	})
}

func FuzzParseRetryAfterResponse(f *testing.F) {
	f.Add("")
	f.Add("60")
	f.Add("-1")
	f.Add("0")
	f.Add("3600")
	f.Add("garbage!@#$%")
	f.Add("  30  ")
	f.Add("\t60\n")
	f.Add("Mon, 02 Jan 2006 15:04:05 GMT")

	f.Fuzz(func(t *testing.T, val string) {
		resp := &http.Response{Header: http.Header{}}
		if val != "" {
			resp.Header.Set("Retry-After", val)
		}
		d := ParseRetryAfterResponse(resp)
		if d < 0 {
			t.Fatalf("ParseRetryAfterResponse(%q) returned negative: %v", val, d)
		}
		// Cross-function consistency invariant: both delegate to the shared
		// parseRetryAfterValue, so they must differ only by the cap:
		// ParseRetryAfter(val) == min(ParseRetryAfterResponse(resp), cap).
		// A tolerance absorbs the sub-microsecond clock drift between the two
		// time.Until evaluations an HTTP-date value triggers; a real regression
		// (either function ceasing to delegate, or the cap being dropped) moves
		// the value by whole seconds, far past the margin.
		capped := min(d, RetryAfterCap)
		pra := ParseRetryAfter(val)
		diff := pra - capped
		if diff < 0 {
			diff = -diff
		}
		if diff > 2*time.Second {
			t.Fatalf("ParseRetryAfter(%q)=%v but min(ParseRetryAfterResponse, cap)=%v (diff %v): consistency broken",
				val, pra, capped, diff)
		}
	})
}

// specSameHost is the host identity this package promises: a name by ASCII
// folding, an IP literal by address with its zone exact, never an IP literal
// equal to a name.
func specSameHost(a, b string) bool {
	aAddr, aErr := netip.ParseAddr(a)
	bAddr, bErr := netip.ParseAddr(b)
	if aErr == nil || bErr == nil {
		return aErr == nil && bErr == nil && aAddr == bAddr
	}
	return a != "" && urlform.EqualASCIIFold(a, b)
}

func dialablePort(port string) bool {
	if port == "" {
		return true
	}
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}

// TestIsRetryableStatus_cross_classifier_invariants_property pins, for any
// code, that the status classifiers agree: one retry verdict across the status
// error (less 429, which Do leaves to WithRateLimitRetry), nothing CheckStatus
// calls success retried, and 408 and 429 the only retried client errors.
func TestIsRetryableStatus_cross_classifier_invariants_property(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		code := rapid.IntRange(0, 999).Draw(t, "status")
		retryable := IsRetryableStatus(code)
		if retryable && CheckStatus(&http.Response{StatusCode: code, Header: http.Header{}}) == nil {
			t.Fatalf("IsRetryableStatus(%d) = true but CheckStatus calls it success: a delivered 2xx must never be repeated", code)
		}
		if got, want := (&StatusError{Code: code}).IsTransient(), retryable && code != http.StatusTooManyRequests; got != want {
			t.Fatalf("StatusError{%d}.IsTransient() = %v, want %v (IsRetryableStatus = %v)", code, got, want, retryable)
		}
		if retryable && code >= 400 && code < 500 &&
			code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
			t.Fatalf("IsRetryableStatus(%d) = true: the only retryable client errors are 408 and 429", code)
		}
	})
}

// DefaultRedirectPolicy follows a redirect when its host is the first one
// (specSameHost) and it does not lead from https to http, and else never.
func FuzzSameHostRedirect(f *testing.F) {
	f.Add("https", "arr.example", "https", "arr.example")            // same origin
	f.Add("http", "arr.example", "https", "arr.example")             // upgrade
	f.Add("https", "arr.example", "http", "arr.example")             // downgrade
	f.Add("https", "arr.example", "https", "other.example")          // cross-host
	f.Add("https", "ARR.example", "https", "arr.example")            // case-fold
	f.Add("https", "[fe80::1%25eth0]", "https", "[fe80::1%25ETH0]")  // zone case
	f.Add("https", "[2001:db8::a]", "https", "[2001:DB8:0::A]:8443") // IPv6 spelling
	f.Add("http", "192.0.2.1", "http", "[::ffff:192.0.2.1]")         // IPv4-mapped

	f.Fuzz(func(t *testing.T, origScheme, origHost, tgtScheme, tgtHost string) {
		if (origScheme != "http" && origScheme != "https") || (tgtScheme != "http" && tgtScheme != "https") {
			return
		}
		orig, err := url.Parse(origScheme + "://" + origHost + "/a")
		if err != nil || orig.Hostname() == "" || !dialablePort(orig.Port()) {
			return
		}
		tgt, err := url.Parse(tgtScheme + "://" + tgtHost + "/b")
		if err != nil || tgt.Hostname() == "" || !dialablePort(tgt.Port()) {
			return
		}
		via := []*http.Request{{URL: orig}}
		sameHost := specSameHost(tgt.Hostname(), orig.Hostname())
		downgrade := orig.Scheme == "https" && tgt.Scheme == "http"

		gotErr := DefaultRedirectPolicy(&http.Request{URL: tgt}, via)
		if want := sameHost && !downgrade; want != (gotErr == nil) {
			t.Fatalf("DefaultRedirectPolicy %s->%s: err=%v (sameHost=%v downgrade=%v, wantAllowed=%v)", orig, tgt, gotErr, sameHost, downgrade, want)
		}
	})
}

// TestSameOriginRedirect_property checks WithSameOrigin(true) against a model
// over random schemes, ports and host spellings in random ASCII case: a hop
// is followed iff scheme, host and effective port are equal, where a host is
// its address for an IP literal, zone case kept, and its folded
// name otherwise. DefaultRedirectPolicy follows iff the hosts are equal and no
// https->http.
func TestSameOriginRedirect_property(t *testing.T) {
	t.Parallel()
	schemes := []string{"http", "https"}
	type host struct {
		id        string
		spellings []string
	}
	hosts := []host{
		{"arr.example", []string{"arr.example"}},
		{"other.example", []string{"other.example"}},
		{"127.0.0.1", []string{"127.0.0.1"}},
		{"::1", []string{"[::1]", "[0:0::1]"}},
		{"2001:db8::a", []string{"[2001:db8::a]", "[2001:db8:0:0::a]"}},
		{"fe80::1%", []string{"[fe80::1%25eth0]", "[fe80:0::1%25eth0]"}},
	}
	ports := []string{"", "80", "443", "8989"}
	effective := func(scheme, port string) string {
		switch {
		case port != "":
			return port
		case scheme == "http":
			return "80"
		}
		return "443"
	}
	rapid.Check(t, func(t *rapid.T) {
		type end struct{ scheme, host, written, port string }
		draw := func(label string, h host) end {
			e := end{
				scheme: rapid.SampledFrom(schemes).Draw(t, label+"Scheme"),
				host:   h.id,
				port:   rapid.SampledFrom(ports).Draw(t, label+"Port"),
			}
			b := []byte(rapid.SampledFrom(h.spellings).Draw(t, label+"Spelling"))
			for i, c := range b {
				if 'a' <= c && c <= 'z' && rapid.Bool().Draw(t, label+"Upper") {
					b[i] = c - ('a' - 'A')
				}
			}
			e.written = string(b)
			if _, zone, zoned := strings.Cut(e.written, "%25"); zoned {
				e.host += strings.TrimSuffix(zone, "]")
			}
			return e
		}
		parse := func(e end, path string) *url.URL {
			hostport := e.written
			if e.port != "" {
				hostport += ":" + e.port
			}
			u, err := url.Parse(e.scheme + "://" + hostport + path)
			if err != nil {
				t.Fatalf("url.Parse: %v", err)
			}
			return u
		}
		origHost := rapid.SampledFrom(hosts).Draw(t, "origHost")
		targetHost := origHost
		if !rapid.Bool().Draw(t, "targetOnOrigHost") {
			targetHost = rapid.SampledFrom(hosts).Draw(t, "targetHost")
		}
		o, g := draw("orig", origHost), draw("target", targetHost)
		via := []*http.Request{{URL: parse(o, "/a")}}
		target := &http.Request{URL: parse(g, "/b?k=v")}
		want := o.scheme == g.scheme && o.host == g.host && effective(o.scheme, o.port) == effective(g.scheme, g.port)

		err := RedirectPolicy(WithSameOrigin(true))(target, via)
		if want != (err == nil) {
			t.Fatalf("WithSameOrigin(true) %s -> %s = %v, want followed=%v", via[0].URL, target.URL, err, want)
		}
		if err != nil {
			refused, ok := errors.AsType[*RedirectRefusedError](err)
			if !ok || refused.Reason != RedirectOtherOrigin {
				t.Fatalf("refusal = %#v, want Reason RedirectOtherOrigin", err)
			}
		}
		wantHost := o.host == g.host && (o.scheme != "https" || g.scheme != "http")
		if hostOnly := DefaultRedirectPolicy(target, via); wantHost != (hostOnly == nil) {
			t.Fatalf("DefaultRedirectPolicy %s -> %s = %v, want followed=%v", via[0].URL, target.URL, hostOnly, wantHost)
		}
	})
}

// Any tree of this package's wrappers, joins, *url.Error envelopes, network
// errors and a caller's words, over leaves with fixed answers, reduces to an
// error that renders none of the foreign words, answers CauseOf, IsTransient
// and the timeout verdict as the tree did, and reduces to itself again.
func TestPropLogSafeErrorKeepsTheAnswers(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := drawErrorTree(t, 4)
		got := LogSafeError(in)
		if all := fmt.Sprintf("%v|%+v|%#v", got, got, got); strings.Contains(all, operand) {
			t.Fatalf("LogSafeError renders a foreign word: %s", all)
		}
		if CauseOf(got) != CauseOf(in) || IsTransient(got) != IsTransient(in) || isTimeout(got) != isTimeout(in) {
			t.Fatalf("answers changed: CauseOf %s -> %s, IsTransient %v -> %v, timeout %v -> %v",
				CauseOf(in), CauseOf(got), IsTransient(in), IsTransient(got), isTimeout(in), isTimeout(got))
		}
		if again := LogSafeError(got); again.Error() != got.Error() {
			t.Fatalf("LogSafeError(LogSafeError) = %q, want %q", again, got)
		}
	})
}

func drawErrorTree(t *rapid.T, depth int) error {
	if depth == 0 || rapid.Bool().Draw(t, "leaf") {
		leaves := []error{
			io.EOF, io.ErrUnexpectedEOF, context.Canceled, context.DeadlineExceeded,
			syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ETIMEDOUT,
			ioTimeout{},
			NewStatusError(http.StatusServiceUnavailable, 0), NewStatusError(http.StatusTooManyRequests, 0),
			&ResponseTooLargeError{}, &net.DNSError{Name: operand, IsNotFound: true},
			says{transient: true},
			says{},
			errors.New(operand),
		}
		return leaves[rapid.IntRange(0, len(leaves)-1).Draw(t, "which")]
	}
	child := drawErrorTree(t, depth-1)
	switch rapid.IntRange(0, 7).Draw(t, "wrap") {
	case 0:
		return &url.Error{Op: "Get", URL: "https://" + operand + "/", Err: child}
	case 1:
		return fmt.Errorf("%s: %w", operand, child)
	case 2:
		return errors.Join(child, drawErrorTree(t, depth-1))
	case 3:
		return Permanent(child)
	case 4:
		return MarkTransient(child)
	case 5:
		return AttemptTimeout(child)
	case 6:
		return &stageError{stage: "check retry", err: child}
	}
	return &net.OpError{Op: "read", Net: "tcp", Err: child}
}

// A log line has a URL's scheme and host, and no part of it that can hold a key.
func TestLogOrigin(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://user:tok3n@api.example/hooks/tok3n?key=tok3n#tok3n": "https://api.example",
		"http://127.0.0.1:8080/healthz":                              "http://127.0.0.1:8080",
		"://\x7f-tok3n":                                              "[unparseable url]",
	} {
		if got := logOrigin(in); got != want {
			t.Errorf("logOrigin(%q) = %q, want %q", in, got, want)
		}
	}
}
