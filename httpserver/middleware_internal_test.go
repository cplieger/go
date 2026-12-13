package httpserver

import (
	"testing"
	"time"
)

// The rendering follows RFC 6797 §6.1 and the preload list's submission rules
// (hstspreload.org): preload needs includeSubDomains and a one-year max-age.
func TestHSTSHeader(t *testing.T) {
	cases := []struct {
		name   string
		policy HSTS
		want   string
	}{
		{"max-age only", HSTS{MaxAge: 24 * time.Hour}, "max-age=86400"},
		{"includeSubDomains", HSTS{MaxAge: 24 * time.Hour, IncludeSubdomains: true}, "max-age=86400; includeSubDomains"},
		{"includeSubDomains and preload", HSTS{MaxAge: 365 * 24 * time.Hour, IncludeSubdomains: true, Preload: true}, "max-age=31536000; includeSubDomains; preload"},
		{"preload without subdomains drops the directive", HSTS{MaxAge: 365 * 24 * time.Hour, Preload: true}, "max-age=31536000"},
		{"preload under one year drops the directive", HSTS{MaxAge: time.Hour, IncludeSubdomains: true, Preload: true}, "max-age=3600; includeSubDomains"},
		{"negative max-age renders zero", HSTS{MaxAge: -1 * time.Hour}, "max-age=0"},
		{"zero value forgets the policy", HSTS{}, "max-age=0"},
		{"max-age truncated to whole seconds", HSTS{MaxAge: 1500 * time.Millisecond}, "max-age=1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.header(); got != tc.want {
				t.Errorf("header() = %q, want %q", got, tc.want)
			}
		})
	}
}
