package probe

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
)

// What CheckHandler writes is what the probe prints: the names of the parts that
// failed, and neither their sentences nor a name it cannot trust.
func TestCheckSetting_namesTheFailingParts(t *testing.T) {
	down := health.SignalFunc(func() bool { return false })
	srv := httptest.NewServer(health.CheckHandler(
		health.Check{Signal: down, Reason: "SENTENCE", Name: "store"},
		health.Check{Signal: health.SignalFunc(func() bool { return true }), Name: "web"},
		health.Check{Signal: down, Name: "NO NAME"},
		health.Check{Signal: down, Name: "scan:movies"},
		health.Check{Signal: down},
	))
	defer srv.Close()
	var out bytes.Buffer
	code := CheckSetting(&out, 5*time.Second, "LISTEN_ADDR", strings.TrimPrefix(srv.URL, "http://"), "/healthz")
	if want := "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable: store, scan:movies\n"; code != 1 || out.String() != want {
		t.Errorf("CheckSetting = %d %q, want 1 %q", code, out.String(), want)
	}
}

func TestGet_failingNamesOfAnyPeer(t *testing.T) {
	const plain = "answered 500 Internal Server Error"
	for name, c := range map[string]struct{ body, want string }{
		"two parts":           {`{"failing":["store","scan_1"]}`, plain + ": store, scan_1"},
		"more than five":      {`{"failing":["a","b","c","d","e","f","g"]}`, plain + ": a, b, c, d, e and 2 more"},
		"not plain":           {`{"failing":["A","a b","a\\nb","\u001b[31m","","é","` + strings.Repeat("a", 65) + `"]}`, plain},
		"one plain among all": {`{"failing":["KEY=x","store"]}`, plain + ": store"},
		"another shape":       {`{"failing":"store"}`, plain},
		"no JSON":             {`store`, plain},
		"nothing":             {``, plain},
		"cut off":             {`{"failing":["store"],"rest":"` + strings.Repeat("x", 5000) + `"}`, plain},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			if got := get(t.Context(), 5*time.Second, srv.URL); got != c.want {
				t.Errorf("get = %q, want %q", got, c.want)
			}
		})
	}
}
