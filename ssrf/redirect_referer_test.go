package ssrf

import (
	"errors"
	"net/http"
	"testing"
)

// TestRedirectPolicyDropsReferer pins that a followed hop leaves the policy
// without the Referer net/http set on it, whatever next does, and that a
// refused hop is answered with its refusal.
func TestRedirectPolicyDropsReferer(t *testing.T) {
	t.Parallel()
	const leak = "https://example.com/a?token=secret"
	restore := func(req *http.Request, _ []*http.Request) error {
		if len(req.Header) != 0 {
			t.Errorf("next sees %v, want no header", req.Header)
		}
		req.Header.Set("Referer", leak)
		req.Header["referer"] = []string{leak}
		return nil
	}
	refuse := errors.New("refused by next")
	tests := []struct {
		name    string
		policy  func(*http.Request, []*http.Request) error
		wantErr error
	}{
		{"SafeRedirectPolicy nil next", SafeRedirectPolicy(nil), nil},
		{"URLPolicy nil next", NewURLPolicy("https", "http").RedirectPolicy(nil), nil},
		{"next sets it again", SafeRedirectPolicy(restore), nil},
		{"next refuses", SafeRedirectPolicy(func(*http.Request, []*http.Request) error { return refuse }), refuse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := newTestReq(t, "https://cdn.example.com/file")
			req.Header.Set("Referer", leak)
			req.Header["referer"] = []string{leak}
			err := tt.policy(req, []*http.Request{newTestReq(t, "https://example.com/a")})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("policy = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && len(req.Header) != 0 {
				t.Errorf("header = %v, want no Referer on a followed hop", req.Header)
			}
		})
	}
}
