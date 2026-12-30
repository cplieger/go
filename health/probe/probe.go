// Package probe is an HTTP liveness probe for containers with no shell. A
// service that serves GET /healthz uses it in its own `health` subcommand,
// with LocalURL deriving the address from its listen address. An image that
// wraps a server it did not write uses the ready-made binary in cmd/probe.
//
// It speaks HTTP/1.1 only and makes one attempt per URL: the orchestrator
// owns retries, and the probe asks its own listener, where HTTP/2 gains it
// nothing.
//
// The verdict lines this package writes hold no part of the probed URL and no
// text an answering peer chose beyond a validated status code from 300 to 599
// and the short names of failing parts that health.CheckHandler lists.
// A native build refuses what it cannot validate: any informational (1xx)
// response, a status not written as three digits, and a redirect to another
// origin. A js/wasm build using the browser's Fetch API gets only the parsed
// status of a response the browser already followed, so there the spelling is
// unchecked, a redirect is not refused and an interim 1xx is not seen. The
// guarantee covers those bytes on the writer the caller passes, even os.Stderr
// or log.Writer(), and nothing else written there: net/http logs bytes it read
// on a connection with no request pending through the default logger, also
// after a check returns, so a caller whose stderr is collected diverts that
// logger with log.SetOutput until it exits, as cmd/probe does.
package probe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

// DefaultTimeout is the default total budget for one probe run, all URLs
// together. Five seconds sits below Docker's default HEALTHCHECK --timeout,
// so a hung endpoint fails with a written reason instead of a kill.
const DefaultTimeout = 5 * time.Second

// The two schemes the probe sends to. It builds a URL with http itself; an
// https URL is the caller's own, for a listener that terminates TLS.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// probeTransport is one probe run's network transport. It has no proxy, so a
// probe of a listener in the same container never leaves it. It speaks
// HTTP/1.1 only: an empty TLSNextProto map with ForceAttemptHTTP2 false is
// net/http's documented way to turn HTTP/2 off, so no h2 is offered in ALPN
// and no prior-knowledge h2c is sent. It keeps no idle connection, so every
// request dials afresh; without HTTP/2, net/http retries a request only on a
// reused connection (persistConn.shouldRetryRequest), so each is one attempt.
func probeTransport() *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true,
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
}

// runTransport returns the transport under checked for one probed URL. A
// test replaces it.
var runTransport = func() http.RoundTripper { return probeTransport() }

// newClient is the client of one probed URL, on a transport of its own, so
// nothing carries over between URLs. Its zero Timeout leaves the deadline to
// the context.
func newClient() *http.Client {
	return &http.Client{
		Transport:     &checked{next: runTransport()},
		CheckRedirect: keepRedirectsQuiet,
	}
}

// LocalURL's and CheckSetting's errors. Each names the part that failed and no
// value, because a miswired setting holds whatever it was given.
var (
	errListenAddr = errors.New("the listen address is not a host and a port")
	errPort       = errors.New("the port is not a number from 1 to 65535")
	errPath       = errors.New("the path does not start with a slash")
	errRoute      = errors.New("the route is not a valid path")
	errNoURL      = errors.New("the listen address gives no valid URL")
)

// The refusals of checked and keepRedirectsQuiet. get writes the text of each
// but errTooManyRedirects, which reads as the request failed: a CheckRedirect
// func replaces http.Client's own policy, so it carries that policy's limit.
var (
	errInvalidStatus    = errors.New("answered an invalid status code")
	errInformational    = errors.New("answered an informational status code")
	errCrossOrigin      = errors.New("redirected to another origin")
	errTooManyRedirects = errors.New("too many redirects")
)

// checked is the probe client's transport: next, refusing every response the
// probe cannot validate before http.Client reads its status or its Location.
// Any 1xx is refused: on HTTP/1.1 Got1xxResponse fires for each interim
// response before the final one is read, and a final 101 Switching Protocols
// ends the response.
type checked struct{ next http.RoundTripper }

func (c *checked) RoundTrip(req *http.Request) (*http.Response, error) {
	var interim atomic.Bool
	trace := &httptrace.ClientTrace{Got1xxResponse: func(int, textproto.MIMEHeader) error {
		interim.Store(true)
		return errInformational
	}}
	resp, err := c.next.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	// Invariant: every return below consults the latch first. The hook's
	// error reaches here wrapped, and a transport is free to return a
	// response anyway, so the observation, not err, decides the refusal.
	if interim.Load() {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, errInformational
	}
	if err != nil {
		return nil, err
	}
	// HTTP/1 parses exactly three bytes as the code, so a sign makes it at
	// most 99 (net/http/response.go), and ends a response at 101.
	switch code := resp.StatusCode; {
	case code < 100 || code > 599:
		_ = resp.Body.Close()
		return nil, errInvalidStatus
	case code < http.StatusOK:
		_ = resp.Body.Close()
		return nil, errInformational
	}
	return resp, nil
}

// keepRedirectsQuiet follows a redirect only within the first request's
// origin, so no request leaves the listener the caller named, and sends at
// most ten requests, nine redirects after the first, http.Client's own limit.
// The origin is compared first, so a cross-origin hop gets its own refusal
// even at the limit. The client sets Referer to the previous URL, fragment
// included (net/http's refererForURL), so it drops the fragment, as RFC 9110
// section 10.1.3 requires, and the whole header when the host carries an IPv6
// zone, which names an interface of this machine (RFC 9844).
func keepRedirectsQuiet(req *http.Request, via []*http.Request) error {
	if origin(req.URL) != origin(via[0].URL) {
		return errCrossOrigin
	}
	if len(via) >= 10 {
		return errTooManyRedirects
	}
	if a, err := netip.ParseAddr(req.URL.Hostname()); err == nil && a.Zone() != "" {
		req.Header.Del("Referer")
	} else if ref, _, cut := strings.Cut(req.Header.Get("Referer"), "#"); cut {
		req.Header.Set("Referer", ref)
	}
	return nil
}

// webOrigin is a URL's origin, RFC 6454 section 4's scheme, host and port.
type webOrigin struct{ scheme, host, port string }

// origin returns u's origin: the scheme url.Parse lowercased, an IP literal as
// netip writes it with its zone as written, any other host with its ASCII
// letters lowercased and a trailing dot kept, and the port's digits, which
// url.Parse guarantees, without leading zeros, or the scheme's default when u
// names none.
func origin(u *url.URL) webOrigin {
	o := webOrigin{scheme: u.Scheme, host: asciiLowerHost(u.Hostname()), port: u.Port()}
	if a, err := netip.ParseAddr(u.Hostname()); err == nil {
		o.host = a.String()
	}
	switch {
	case o.port != "":
		o.port = strings.TrimLeft(o.port, "0")
	case u.Scheme == schemeHTTPS:
		o.port = "443"
	default:
		// The scheme is http, or one http.Client refuses to send, whose
		// origin differs from the first request's by its scheme already.
		o.port = "80"
	}
	return o
}

// asciiLowerHost lowercases host's ASCII letters and keeps every other byte as
// written: DNS compares names without regard to ASCII case alone (RFC 4343).
// It folds bytes, not runes, because url.Parse keeps a host byte that is no
// valid UTF-8, which strings.Map would decode as U+FFFD, making the distinct
// names "a\xfe.test" and "a\xff.test" one origin.
func asciiLowerHost(host string) string {
	b := []byte(host)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// get probes target and returns why the probe failed, empty when the final
// response, after redirects, is 2xx. No reason holds a part of target or any
// text the answering peer chose beyond a validated status code and the names
// failing lets through, since a reason reaches a Docker health log.
func get(ctx context.Context, timeout time.Duration, target string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil || !probeable(req.URL) {
		return "the URL is not valid"
	}
	// js/wasm's Fetch transport calls fetch before it reads the request's
	// context (net/http/roundtrip_js.go), and without an AbortController the
	// submitted request outlives the verdict, so a spent budget is answered
	// here rather than dispatched.
	if ctx.Err() != nil {
		return failure(ctx, ctx.Err(), timeout)
	}
	resp, err := newClient().Do(req)
	if err != nil {
		for _, refusal := range []error{errInvalidStatus, errInformational, errCrossOrigin} {
			if errors.Is(err, refusal) {
				return refusal.Error()
			}
		}
		return failure(ctx, err, timeout)
	}
	defer func() { _ = resp.Body.Close() }()
	// checked passed only a valid code from 200 to 599.
	if code := resp.StatusCode; code > 299 {
		// resp.Status carries the reason phrase the peer wrote, so the status
		// is named from this process's own table.
		reason := strings.TrimSpace(fmt.Sprintf("answered %d %s", code, http.StatusText(code)))
		if parts := failing(resp.Body); parts != "" {
			reason += ": " + parts
		}
		return reason
	}
	// A transport may hand back a ready response after the budget expired
	// (net/http's cancellation path and js/wasm's Fetch both select it), and
	// a spent budget is never healthy.
	if ctx.Err() != nil {
		return failure(ctx, ctx.Err(), timeout)
	}
	return ""
}

const (
	maxBody  = 4 << 10
	maxParts = 5
	maxName  = 64
)

// failing is the names in the "failing" list of a health body, as
// health.CheckHandler writes it, and "" for any other body. A name that is not of
// that grammar's plain signs is left out, so nothing else a peer writes gets by.
func failing(body io.Reader) string {
	b, err := io.ReadAll(io.LimitReader(body, maxBody))
	if err != nil {
		return ""
	}
	var answer struct {
		Failing []string `json:"failing"`
	}
	if json.Unmarshal(b, &answer) != nil {
		return ""
	}
	names := slices.DeleteFunc(answer.Failing, func(s string) bool {
		return s == "" || len(s) > maxName || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789._:-") != ""
	})
	if more := len(names) - maxParts; more > 0 {
		return strings.Join(names[:maxParts], ", ") + " and " + strconv.Itoa(more) + " more"
	}
	return strings.Join(names, ", ")
}

// probeable reports whether u names a listener this probe sends a request to:
// an absolute http or https URL with a host. A port-only authority such as
// "http://:8080" has none, and a native dial of it reaches the local system
// (net.Dial's empty host). The browser's Fetch API answers
// a data: URL from the browser itself and resolves a relative reference
// against the hosting page (net/http/roundtrip_js.go), so either would read as
// healthy with no listener behind it.
func probeable(u *url.URL) bool {
	return (u.Scheme == schemeHTTP || u.Scheme == schemeHTTPS) && u.Hostname() != ""
}

// failure states why the GET failed, naming no part of the URL: the *url.Error
// client.Do returns quotes it, and a lookup failure inside it repeats the
// host. Only this probe's own expired deadline is "no answer": a resolver's
// shorter timeout also wraps context.DeadlineExceeded, and is a lookup failure.
func failure(ctx context.Context, err error, timeout time.Duration) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf("no answer within %v", timeout)
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		switch {
		case dnsErr.IsTimeout:
			return "the host lookup timed out"
		case dnsErr.IsTemporary:
			return "the host lookup failed temporarily"
		case dnsErr.IsNotFound:
			return "the host does not resolve"
		}
		// A resolver that answers REFUSED establishes no fact about the name.
		return "the host lookup failed"
	}
	if errno, ok := socketErrno(err); ok {
		return oneLine(errnoMessage(errno))
	}
	return "the request failed"
}

// errnoMessage is the operating system's text for an errno. A test replaces
// it with a Windows system message, the one platform whose text spans lines.
var errnoMessage = syscall.Errno.Error

// socketErrno returns the errno a socket operation failed with, the cause of a
// *net.OpError directly or through its *os.SyscallError. An errno deeper in the
// chain, such as one under a certificate error, is a local file's and says
// nothing about the connection.
func socketErrno(err error) (syscall.Errno, bool) {
	opErr, ok := errors.AsType[*net.OpError](err)
	if !ok {
		return 0, false
	}
	cause := opErr.Err
	if sysErr, isSyscall := cause.(*os.SyscallError); isSyscall {
		cause = sysErr.Err
	}
	errno, ok := cause.(syscall.Errno)
	return errno, ok
}

// oneLine is an operating system's message as one line of printable text, or a
// fixed reason when it is empty or holds a rune that is not printable, such as
// a control byte or U+200B: Windows keeps the line breaks inside a system
// message, which are joined first.
func oneLine(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" || strings.ContainsFunc(msg, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "the connection failed"
	}
	return msg
}

// fail writes one failure line, naming the probed target by the name its
// caller knows it under.
func fail(w io.Writer, name, reason string) {
	fmt.Fprintf(w, "unhealthy: %s: %s\n", name, reason)
}

// settingName returns setting when it is 1 to 64 bytes of [A-Za-z0-9_.-], and
// the fixed word "setting" otherwise, so no control byte reaches the line fail
// writes. An identifier-shaped value passed in the label's place goes through.
func settingName(setting string) string {
	if setting == "" || len(setting) > 64 {
		return "setting"
	}
	for _, c := range []byte(setting) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_', c == '.', c == '-':
		default:
			return "setting"
		}
	}
	return setting
}

// Check probes every URL within one shared timeout and returns 0 when all
// answer 2xx, 1 otherwise, writing "unhealthy: URL <n>: <reason>" to w for
// each failure, n its position counted from 1. It probes every URL even after
// one fails; zero URLs, a non-positive timeout, or a URL that is not absolute
// http or https with a host is unhealthy. A native build uses no proxy and a
// new connection per URL and follows up to nine redirects within the URL's
// origin, its scheme, host and port: a redirect to another origin fails before
// any request reaches it. The package doc owns the guarantee.
func Check(w io.Writer, timeout time.Duration, urls ...string) int {
	if len(urls) == 0 {
		fmt.Fprintln(w, "unhealthy: no URLs to probe")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	code := 0
	for i, u := range urls {
		if reason := get(ctx, timeout, u); reason != "" {
			fail(w, "URL "+strconv.Itoa(i+1), reason)
			code = 1
		}
	}
	return code
}

// CheckSetting probes route on the listener bound to listenAddr, which the
// setting named setting holds, and returns 0 on a 2xx within timeout and 1
// otherwise, writing "unhealthy: <setting>: <reason>" to w; no reason holds
// text derived from the address. setting is public text written verbatim when
// it is 1 to 64 bytes of [A-Za-z0-9_.-] and "setting" otherwise, so pass the
// setting's name, never a value. route keeps its escaping and query, not its
// fragment, and starts with a literal "/". A TLS listener takes Check with its
// https URL. The package doc owns the guarantee, its logger and js/wasm.
func CheckSetting(w io.Writer, timeout time.Duration, setting, listenAddr, route string) int {
	name := settingName(setting)
	target, err := settingTarget(listenAddr, route)
	if err != nil {
		fail(w, name, err.Error())
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if reason := get(ctx, timeout, target); reason != "" {
		fail(w, name, reason)
		return 1
	}
	return 0
}

// Run is Check writing to os.Stderr, as a probe process's last call: it exits
// with Check's result. A process probing one named setting calls
// os.Exit(CheckSetting(os.Stderr, timeout, setting, listenAddr, route))
// instead. It changes no process-global logger, so a caller whose stderr is
// collected redirects the default logger itself for the rest of the process,
// as the package doc says and the binary in cmd/probe does.
func Run(timeout time.Duration, urls ...string) {
	os.Exit(Check(os.Stderr, timeout, urls...))
}

// LocalURL returns the http URL at which a probe in the same container reaches
// path on a listener bound to listenAddr, a net.Listen address such as ":8080".
// An empty or unspecified host (0.0.0.0, ::) becomes 127.0.0.1, which a
// listener on network tcp or tcp4 answers on; for a tcp6 listener, pass
// [::1]:port. Any other host is kept and an IPv6 host is bracketed. It errors
// when listenAddr has no port of digits from 1 to 65535, its host makes no
// valid URL, or path does not start with a slash; the error names the part
// that failed and no value.
func LocalURL(listenAddr, path string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", errListenAddr
	}
	if !validPort(port) {
		return "", errPort
	}
	if path == "" || path[0] != '/' {
		return "", errPath
	}
	host = localHost(host)
	s := (&url.URL{Scheme: schemeHTTP, Host: net.JoinHostPort(host, port), Path: path}).String()
	// SplitHostPort passes hosts url.Parse refuses ("a b", a control byte).
	if _, err := url.Parse(s); err != nil {
		return "", errNoURL
	}
	return s, nil
}

// settingTarget is CheckSetting's URL: localHost's mapping of listenAddr's
// host, with route's own escaped path and query kept as written, so the
// listener receives the request the application asked for. It drops route's
// fragment and errors on a route that is not a path, since an absolute or
// network-path route would send the probe somewhere else.
func settingTarget(listenAddr, route string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", errListenAddr
	}
	if !validPort(port) {
		return "", errPort
	}
	ref, err := url.Parse(route)
	if err != nil {
		return "", errRoute
	}
	if ref.Scheme != "" || ref.Host != "" || ref.Opaque != "" || ref.User != nil {
		return "", errRoute
	}
	// The literal slash, not the decoded Path's: "%2Fready" decodes to
	// "/ready" and renders after the authority as "/%2Fready".
	if !strings.HasPrefix(route, "/") || ref.Path == "" {
		return "", errPath
	}
	s := (&url.URL{
		Scheme:     schemeHTTP,
		Host:       net.JoinHostPort(localHost(host), port),
		Path:       ref.Path,
		RawPath:    ref.RawPath,
		RawQuery:   ref.RawQuery,
		ForceQuery: ref.ForceQuery,
	}).String()
	if _, err := url.Parse(s); err != nil {
		return "", errNoURL
	}
	return s, nil
}

// localHost is the host a probe in the same container reaches a listener on:
// loopback for a wildcard bind, the bind host itself otherwise.
func localHost(host string) string {
	if wildcard(host) {
		return "127.0.0.1"
	}
	return host
}

// validPort checks the digits first because strconv.Atoi accepts a sign,
// which url.Parse refuses in a port.
func validPort(port string) bool {
	if port == "" || len(port) > 5 {
		return false
	}
	for _, c := range []byte(port) {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, _ := strconv.Atoi(port)
	return n >= 1 && n <= 65535
}

// wildcard reports a host net.Listen binds on every address. Like net.Listen,
// it ignores a zone and reads ::ffff:0.0.0.0 as unspecified.
func wildcard(host string) bool {
	if host == "" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.WithZone("").Unmap().IsUnspecified()
}
