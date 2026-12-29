package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

// Where a gate knows that a proxy ended TLS, a page without encryption is another page.
func TestSameHost_belowAGate(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://app.example/ws", http.NoBody)
	page, err := urlform.ParseOrigin("http://app.example")
	if err != nil {
		t.Fatal(err)
	}
	for counted, want := range map[bool]bool{false: true, true: false} {
		ctx := context.WithValue(t.Context(), gateKey{}, &gateRequest{https: counted})
		if got := sameHost(r.WithContext(ctx), page); got != want {
			t.Errorf("counted as HTTPS %v: %v, want %v", counted, got, want)
		}
	}
}
