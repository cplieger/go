package httpcache

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// wireCheckKey carries a stored read's [wireCheck] to [Guard].
type wireCheckKey struct{}

// wireCheck is the request a stored read keyed, as [Guard] compares every
// attempt and redirect hop against it, and the last answer the wire gave it.
type wireCheck struct {
	// header is the keyed request's, and sent that with the held entry's
	// validator, which [Guard] alone adds: no other request carries it.
	header   http.Header
	sent     http.Header
	answered http.Header
	answer   *http.Response
	body     *wireBody
	method   string
	target   string
	host     string
	status   int
	mu       sync.Mutex
	diverged atomic.Bool
}

func newWireCheck(r *http.Request) *wireCheck {
	return &wireCheck{header: r.Header.Clone(), sent: r.Header.Clone(), method: r.Method, target: r.URL.String(), host: effectiveHost(r)}
}

// effectiveHost is the Host a request is sent with: net/http sends Request.Host
// over the URL's host, and a hook can set it with the URL and Header unchanged.
func effectiveHost(r *http.Request) string {
	if r.Host != "" {
		return r.Host
	}
	return r.URL.Host
}

// matches reports whether r is the keyed request with header.
func (w *wireCheck) matches(r *http.Request, header http.Header) bool {
	return r.Method == w.method && r.URL.String() == w.target && effectiveHost(r) == w.host &&
		maps.EqualFunc(r.Header, header, slices.Equal[[]string])
}

// record notes resp as the wire's answer to the latest attempt, its body hashed
// as the owner reads it.
func (w *wireCheck) record(resp *http.Response) {
	body := &wireBody{ReadCloser: resp.Body, sum: sha256.New()}
	resp.Body = body
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answer, w.status, w.answered, w.body = resp, resp.StatusCode, resp.Header.Clone(), body
}

// vouches reports whether every request of the read reached the wire as keyed and
// resp is the wire's last answer, its status and headers, as it gave it. Only
// [Guard] records an answer, so a read that reached no guard, an observer
// that changed a request or those, and a redirect hop are not vouched for;
// [wireCheck.carried] vouches for the body.
func (w *wireCheck) vouches(resp *http.Response) bool {
	if w == nil || w.diverged.Load() {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return resp == w.answer && resp.StatusCode == w.status && maps.EqualFunc(resp.Header, w.answered, slices.Equal[[]string])
}

// carried reports whether body is all the wire's last answer carried, byte for
// byte.
func (w *wireCheck) carried(body []byte) bool {
	w.mu.Lock()
	b := w.body
	w.mu.Unlock()
	if b == nil || !b.done {
		return false
	}
	sum := sha256.Sum256(body)
	return bytes.Equal(b.sum.Sum(nil), sum[:])
}

// wireBody hashes an answer's body as it is read, to the end.
type wireBody struct {
	io.ReadCloser
	sum  hash.Hash
	done bool
}

func (b *wireBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.sum.Write(p[:n])
	if errors.Is(err, io.EOF) {
		b.done = true
	}
	return n, err
}

// Guard is the round tripper a [Cache.Begin] read is sent through, beneath
// every round tripper that may change a request or an answer. It adds the held
// entry's validator to the request prepare keyed, and leaves every other one as it
// is. The answer to a request that differs from the keyed one, and an answer that
// is not next's as next gave it or that reports another request, are neither
// served nor kept. A read that reaches no guard is never served or kept.
// A [RoundTripper] guards its own next; do not put another guard inside it.
// A nil next dials direct, never through HTTP_PROXY or HTTPS_PROXY, as the
// package doc describes.
func Guard(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = direct
	}
	return cacheGuard{next: next}
}

// direct is the one transport every nil next shares, so they share its pool.
// Its values are those of [http.DefaultTransport], which another package can
// replace, without the proxy.
var direct = &http.Transport{
	DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          100,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: time.Second,
}

type cacheGuard struct {
	next http.RoundTripper
}

// RoundTrip adds the held entry's validator to the request its read keyed and to
// no other, because the entry answers only for that one (RFC 9110 section 8.8.1).
func (g cacheGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	check, _ := r.Context().Value(wireCheckKey{}).(*wireCheck)
	if check == nil {
		return g.next.RoundTrip(r)
	}
	if !check.matches(r, check.header) {
		check.diverged.Store(true)
		return g.next.RoundTrip(r)
	}
	keyed := r.Clone(r.Context())
	keyed.Header = check.sent.Clone()
	resp, err := g.next.RoundTrip(keyed)
	if err == nil {
		// An answer that names no request vouches for none, since next may have
		// rewritten the one it was given.
		if resp.Request == nil || !check.matches(resp.Request, check.sent) {
			check.diverged.Store(true)
		} else {
			resp.Request = r // the owner's, which has no validator to carry on
		}
		check.record(resp)
	}
	return resp, err
}

// CloseIdleConnections closes next's idle connections where next can.
func (g cacheGuard) CloseIdleConnections() { closeIdle(g.next) }

// closeIdle closes rt's idle connections where rt has a CloseIdleConnections
// method, as [http.Client.CloseIdleConnections] does.
func closeIdle(rt http.RoundTripper) {
	if c, ok := rt.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
