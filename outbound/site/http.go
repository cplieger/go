package site

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Wrap returns a transport that sends each request over next when its turn
// comes, and learns from the status and the headers of each answer. The turn
// lasts until the answer's body is closed. A redirect to another host passes
// without a turn: what that host says is not about this site.
func (s *Site) Wrap(next http.RoundTripper) http.RoundTripper {
	return &transport{site: s, next: next}
}

type transport struct {
	site *Site
	next http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if elsewhere(req) {
		return t.next.RoundTrip(req)
	}
	turn, err := t.site.Enter(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		if _, ok := errors.AsType[*Error](err); ok {
			turn.unsent() // another Site below held it back
		}
		turn.End(Answer{})
		return nil, err
	}
	turn.learn(Read(resp))
	if resp.StatusCode == http.StatusSwitchingProtocols {
		turn.End(Answer{})
		return resp, nil
	}
	resp.Body = &body{ReadCloser: resp.Body, turn: turn}
	return resp, nil
}

// CloseIdleConnections passes http.Client.CloseIdleConnections on.
func (t *transport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// elsewhere reports whether req follows a redirect to another host than the
// one the app asked.
func elsewhere(req *http.Request) bool {
	asked := req
	for asked.Response != nil && asked.Response.Request != nil {
		asked = asked.Response.Request
	}
	return !strings.EqualFold(asked.URL.Host, req.URL.Host)
}

type body struct {
	io.ReadCloser
	turn *Turn
}

func (b *body) Close() error {
	defer b.turn.End(Answer{})
	return b.ReadCloser.Close()
}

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
	if resp.StatusCode == http.StatusTooManyRequests || a.Wait > 0 {
		a.Kind = TooMany
	}
	return a
}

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

// seconds reads a whole number of seconds, 0 for anything else.
func seconds(v string) time.Duration {
	n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 33)
	if err != nil {
		return 0
	}
	return time.Duration(n) * time.Second
}
