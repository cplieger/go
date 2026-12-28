package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A request that a gate counts as HTTPS was sent to an https address, whatever the
// connection from the proxy is.
func TestRequestOrigin_behindAProxy(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://app.example/", http.NoBody)
	for counted, want := range map[bool]string{false: "http://app.example", true: "https://app.example"} {
		ctx := context.WithValue(t.Context(), gateKey{}, &gateRequest{https: counted})
		got, err := requestOrigin(r.WithContext(ctx))
		if err != nil || got.String() != want {
			t.Errorf("counted as HTTPS %v: own origin %v, %v; want %s", counted, got, err, want)
		}
	}
}
