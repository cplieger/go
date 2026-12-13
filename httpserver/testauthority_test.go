package httpserver_test

import (
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

func TestWithTestAuthorityMarksTheContextAsGated(t *testing.T) {
	ctx := httpserver.WithTestAuthority(t.Context(), "app.example:8443")
	if entry, ok := httpserver.MatchedAuthority(ctx); entry != "app.example:8443" || !ok {
		t.Errorf("MatchedAuthority = %q, %v; want app.example:8443, true", entry, ok)
	}
	if httpserver.CountsAsHTTPS(ctx) {
		t.Error("CountsAsHTTPS = true, want false")
	}
	if entry, ok := httpserver.MatchedAuthority(t.Context()); entry != "" || ok {
		t.Errorf("parent context: MatchedAuthority = %q, %v; want \"\", false", entry, ok)
	}
}
