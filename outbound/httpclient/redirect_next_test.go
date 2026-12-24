package httpclient_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// TestWithNext pins the hook's place in the policy on hand-built hops: next
// runs only on a hop the policy allows, its own error comes back as it is,
// and a hop next rewrites is judged again and refused with the policy's
// *RedirectRefusedError.
func TestWithNext(t *testing.T) {
	t.Parallel()
	hookErr := errors.New("refused by the hook")
	rewrite := func(target string) func(*http.Request, []*http.Request) error {
		return func(req *http.Request, _ []*http.Request) error {
			u, err := url.Parse(target)
			if err != nil {
				return err
			}
			req.URL = u
			return nil
		}
	}
	tests := []struct {
		name     string
		next     func(*http.Request, []*http.Request) error
		target   string
		wantErr  error
		reason   httpclient.RedirectReason // zero: no RedirectRefusedError
		wantNext bool
	}{
		{name: "allowed hop runs next", next: func(*http.Request, []*http.Request) error { return nil }, target: "https://arr.example/b", wantNext: true},
		{name: "next error returned as it is", next: func(*http.Request, []*http.Request) error { return hookErr }, target: "https://arr.example/b", wantErr: hookErr, wantNext: true},
		{name: "next answering ErrUseLastResponse", next: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, target: "https://arr.example/b", wantErr: http.ErrUseLastResponse, wantNext: true},
		{name: "first check refusal skips next", target: "https://evil.example/b", reason: httpclient.RedirectOtherOrigin},
		{name: "rewrite to another host judged again", next: rewrite("https://evil.example/c?token=secret"), target: "https://arr.example/b", reason: httpclient.RedirectOtherOrigin, wantNext: true},
		{name: "rewrite to a downgrade judged again", next: rewrite("http://arr.example/c"), target: "https://arr.example/b", reason: httpclient.RedirectOtherOrigin, wantNext: true},
		{name: "rewrite to an allowed target followed", next: rewrite("https://arr.example/c"), target: "https://arr.example/b", wantNext: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var called atomic.Bool
			next := func(req *http.Request, via []*http.Request) error {
				called.Store(true)
				if tt.next == nil {
					return nil
				}
				return tt.next(req, via)
			}
			policy := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithNext(next))
			err := hop(t, policy, tt.target, "https://arr.example/a")
			if called.Load() != tt.wantNext {
				t.Errorf("next called = %v, want %v", called.Load(), tt.wantNext)
			}
			switch {
			case tt.reason != 0:
				if refused, ok := errors.AsType[*httpclient.RedirectRefusedError](err); !ok || refused.Reason != tt.reason {
					t.Errorf("policy = %v, want a refusal with reason %d", err, tt.reason)
				}
			case !errors.Is(err, tt.wantErr):
				t.Errorf("policy = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// TestWithNextEndToEnd follows a same-origin policy through net/http with a
// hook that rewrites the hop to another server and sets Referer: the rewritten
// hop never reaches that server, the client returns the policy's refusal, and
// a hop the hook leaves alone arrives without the Referer it set.
func TestWithNextEndToEnd(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { otherHits.Add(1) }))
	t.Cleanup(other.Close)
	var endReferer atomic.Pointer[string]
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/end", http.StatusFound)
			return
		}
		ref := r.Header.Get("Referer")
		endReferer.Store(&ref)
	}))
	t.Cleanup(origin.Close)
	otherURL, err := url.Parse(other.URL + "/end?token=secret")
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}

	tests := []struct {
		name    string
		hook    func(*http.Request, []*http.Request) error
		refused bool
	}{
		{name: "hook rewrites to another origin", hook: func(req *http.Request, _ []*http.Request) error { req.URL = otherURL; return nil }, refused: true},
		{name: "hook sets Referer", hook: func(req *http.Request, _ []*http.Request) error {
			req.Header.Set("Referer", "https://caller.example/private")
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			endReferer.Store(nil)
			client := &http.Client{
				Timeout:       5 * time.Second,
				CheckRedirect: httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithNext(tt.hook)),
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+"/a", http.NoBody)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			resp, err := client.Do(req)
			if err == nil {
				httpclient.Drain(resp.Body)
				resp.Body.Close()
			}
			if !tt.refused {
				if err != nil {
					t.Fatalf("Do: %v, want the hop followed", err)
				}
				if got := endReferer.Load(); got == nil || *got != "" {
					t.Errorf("hop Referer = %v, want the hop reached with none", got)
				}
				return
			}
			if err == nil {
				t.Fatal("Do = nil error, want the rewritten hop refused")
			}
			refused, ok := errors.AsType[*httpclient.RedirectRefusedError](err)
			if !ok || refused.Reason != httpclient.RedirectOtherOrigin {
				t.Errorf("Do error = %v, want a RedirectOtherOrigin refusal", err)
			}
			if n := otherHits.Load(); n != 0 {
				t.Errorf("other server hits = %d, want 0", n)
			}
		})
	}
}
