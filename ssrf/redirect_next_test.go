package ssrf

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
)

// TestRedirectPolicyRechecksAfterNext pins that a hop next rewrites is
// validated again and refused with the same *Error a first check gives, that
// next runs only on a hop the policy allows, and that next's own error comes
// back as it is.
func TestRedirectPolicyRechecksAfterNext(t *testing.T) {
	t.Parallel()
	hookErr := errors.New("refused by next")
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
		kind     ErrorKind // zero: no *Error
		wantNext bool
	}{
		{name: "allowed hop runs next", target: "https://cdn.example.com/f", wantNext: true},
		{name: "next error returned as it is", next: func(*http.Request, []*http.Request) error { return hookErr }, target: "https://cdn.example.com/f", wantErr: hookErr, wantNext: true},
		{name: "first check refusal skips next", target: "https://127.0.0.1/f", kind: KindNonPublicIP},
		{name: "rewrite to a private address", next: rewrite("https://127.0.0.1/f?token=secret"), target: "https://cdn.example.com/f", kind: KindNonPublicIP, wantNext: true},
		{name: "rewrite to a refused scheme", next: rewrite("http://cdn.example.com/f"), target: "https://cdn.example.com/f", kind: KindBadScheme, wantNext: true},
		{name: "rewrite to a public host followed", next: rewrite("https://other.example.com/f"), target: "https://cdn.example.com/f", wantNext: true},
		{name: "rewrite to a nil URL", next: func(req *http.Request, _ []*http.Request) error { req.URL = nil; return nil }, target: "https://cdn.example.com/f", kind: KindInvalidURL, wantNext: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called := false
			next := func(req *http.Request, via []*http.Request) error {
				called = true
				if tt.next == nil {
					return nil
				}
				return tt.next(req, via)
			}
			err := SafeRedirectPolicy(next)(newTestReq(t, tt.target), []*http.Request{newTestReq(t, "https://example.com/a")})
			if called != tt.wantNext {
				t.Errorf("next called = %v, want %v", called, tt.wantNext)
			}
			if tt.kind == 0 {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("policy = %v, want %v", err, tt.wantErr)
				}
				return
			}
			se, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("policy = %v (%T), want *ssrf.Error", err, err)
			}
			if se.Kind != tt.kind {
				t.Errorf("Kind = %v, want %v", se.Kind, tt.kind)
			}
		})
	}
}
