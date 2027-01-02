package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A gate goes by its own trusted proxies, also for a request that a port has judged by others.
func TestArrived_byTheSetThatIsAsked(t *testing.T) {
	set := func(entries ...string) *TrustedProxies {
		p, refused := NewTrustedProxies(t.Context(), entries, nil)
		if len(refused) != 0 {
			t.Fatalf("refused: %v", refused)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://app.internal/", http.NoBody) // from 192.0.2.1
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	r.Header.Set("X-Forwarded-Proto", "https")
	port, other := &Ports{trusted: set("192.0.2.1")}, set()
	var kept, own *arrival
	port.keepArrival(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		kept, own = port.trusted.arrived(r), other.arrived(r)
	})).ServeHTTP(httptest.NewRecorder(), r)
	if !kept.https || !kept.forwarded || own.https || own.forwarded {
		t.Errorf("the port counts %+v and a gate that trusts nobody %+v, want HTTPS through a proxy and neither", *kept, *own)
	}
}
