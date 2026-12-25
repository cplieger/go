package site

import (
	"bytes"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Wrap returns a transport that sends each request over next when its turn
// comes, and learns from the status and the headers of each answer. The turn
// lasts until the answer's body is read to its end or closed. A redirect to
// another host, or from https to http, passes without a turn, since what that
// host says is not about this site. It takes no key along: nothing of the
// request but what it accepts, and none with a body is sent there.
func (s *Site) Wrap(next http.RoundTripper) http.RoundTripper {
	return &transport{site: s, next: next}
}

type transport struct {
	site *Site
	next http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if elsewhere(req) {
		return t.leaveSite(req)
	}
	turn, err := t.site.Enter(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	resp, err := t.next.RoundTrip(req)
	if err == nil && resp.Request == nil {
		resp.Request = req // or a redirect would not be known as one, see elsewhere
	}
	if err != nil {
		_, held := errors.AsType[*Error](err) // by another Site below
		turn.leave(!held)
		return nil, err
	}
	if resp.Body == nil { // allowed by http.Client
		resp.Body = http.NoBody
	}
	turn.learn(t.site.read(resp))
	if resp.StatusCode == http.StatusSwitchingProtocols {
		turn.leave(true)
		return resp, nil
	}
	resp.Body = &body{ReadCloser: resp.Body, turn: turn}
	return resp, nil
}

// leaveSite sends a request to another host, without what is only for this one.
func (t *transport) leaveSite(req *http.Request) (*http.Response, error) {
	if req.Body != nil && req.Body != http.NoBody {
		_ = req.Body.Close()
		return nil, errors.New("site: a redirect to another host would take the content of the request along")
	}
	bare := req.Clone(req.Context())
	bare.Header = http.Header{}
	for _, name := range []string{"Accept", "Accept-Encoding", "Accept-Language", "Range", "User-Agent"} {
		if v := req.Header.Values(name); v != nil {
			bare.Header[name] = v
		}
	}
	resp, err := t.next.RoundTrip(bare)
	if err == nil {
		resp.Request = req // with where it came from, for a redirect after this one
	}
	return resp, err
}

// CloseIdleConnections passes http.Client.CloseIdleConnections on.
func (t *transport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// elsewhere reports whether req follows a redirect to another host than the
// one the app asked, or to one without its encryption.
func elsewhere(req *http.Request) bool {
	asked := req
	for asked.Response != nil && asked.Response.Request != nil {
		asked = asked.Response.Request
	}
	return !strings.EqualFold(asked.URL.Hostname(), req.URL.Hostname()) || asked.URL.Scheme == "https" && req.URL.Scheme != "https"
}

type body struct {
	io.ReadCloser
	turn *Turn
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.end()
	}
	return n, err
}

func (b *body) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}

func (b *body) end() { b.turn.once.Do(func() { b.turn.leave(true) }) }

// Read is what the status and the headers of resp say: 401 is a refused key.
// 429 is too many, and so is any other refusal that names a time to come
// again or says that no request is left.
func Read(resp *http.Response) Answer {
	if resp.StatusCode == http.StatusUnauthorized {
		return Answer{Kind: Refused}
	}
	now := time.Now()
	if t, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		now = t // the times below are of the site's clock
	}
	a := Answer{Wait: untilReset(resp.Header, now)}
	switch {
	case resp.StatusCode/100 == 2, resp.StatusCode == http.StatusNotModified:
		a.Kind = Good
		return a
	case resp.StatusCode < 400:
		return a
	}
	if wait := retryAfter(resp.Header.Get("Retry-After"), now); wait > 0 {
		a.Wait = wait
	}
	if resp.StatusCode == http.StatusTooManyRequests || a.Wait > 0 || secondLimit(resp) {
		a.Kind = TooMany
	}
	return a
}

// secondLimit reports GitHub's second limit, which can come as a 403 that
// only its text tells from a missing right.
func secondLimit(resp *http.Response) bool {
	return resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-Github-Request-Id") != "" &&
		bytes.Contains(Peek(resp, 4096), []byte("secondary rate limit"))
}

// Peek returns the first limit bytes of the content at most, and leaves the
// content whole for who reads it next.
func Peek(resp *http.Response, limit int64) []byte {
	start, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	rest := io.Reader(resp.Body)
	if err != nil {
		rest = failed{err}
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(start), rest), resp.Body}
	return start
}

// failed gives the reader after Peek the error that Peek met.
type failed struct{ err error }

func (f failed) Read([]byte) (int, error) { return 0, f.err }

func retryAfter(v string, now time.Time) time.Duration {
	if wait := seconds(v); wait > 0 {
		return wait
	}
	if t, err := http.ParseTime(v); err == nil {
		return t.Sub(now)
	}
	return 0
}

// untilReset is how long no request is left, 0 if some are. The headers have
// no standard: the reset is a number of seconds, or a time in Unix seconds
// (GitHub, GitLab, AniList).
func untilReset(h http.Header, now time.Time) time.Duration {
	for _, p := range []string{"X-Ratelimit-", "Ratelimit-", "X-Rate-Limit-"} {
		if strings.TrimSpace(h.Get(p+"Remaining")) != "0" {
			continue
		}
		wait := seconds(h.Get(p + "Reset"))
		if wait > 10*365*24*time.Hour {
			wait -= time.Duration(now.Unix()) * time.Second
		}
		return max(wait, 0)
	}
	return 0
}

// seconds reads a number of seconds, rounded up (Discord sends "1.5"), 0 for
// anything else.
func seconds(v string) time.Duration {
	n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || !(n > 0 && n < 1<<33) {
		return 0
	}
	return time.Duration(math.Ceil(n)) * time.Second
}
