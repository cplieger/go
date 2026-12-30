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

// What CheckHandler writes is what the probe prints, at its longest too.
func TestCheckSetting_namesTheFailingParts(t *testing.T) {
	long := strings.Repeat("a", 128)
	for name, c := range map[string]struct {
		want  string
		names []string
	}{
		"two":                      {"store, scan:movies", []string{"store", "scan:movies"}},
		"the longest there can be": {strings.Repeat(long+", ", 4) + long + " and 4 more", []string{long, long, long, long, long, long, long, long, long}},
	} {
		t.Run(name, func(t *testing.T) {
			var checks []health.Check
			for _, n := range c.names {
				checks = append(checks, health.Check{Signal: health.SignalFunc(func() bool { return false }), Reason: "SENTENCE", Name: n})
			}
			srv := httptest.NewServer(health.CheckHandler(checks...))
			defer srv.Close()
			var out bytes.Buffer
			code := CheckSetting(&out, 5*time.Second, "LISTEN_ADDR", strings.TrimPrefix(srv.URL, "http://"), "/healthz")
			if want := "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable: " + c.want + "\n"; code != 1 || out.String() != want {
				t.Errorf("CheckSetting = %d %q, want 1 %q", code, out.String(), want)
			}
		})
	}
}

// Of what another server writes there, only plain words get into the line.
func TestGet_failingHeaderOfAnyPeer(t *testing.T) {
	const plain = "answered 500 Internal Server Error"
	for name, c := range map[string]struct{ header, want string }{
		"plain":       {"store, scan_1", plain + ": store, scan_1"},
		"none":        {"", plain},
		"capitals":    {"store, KEY", plain},
		"a sign":      {"key=x", plain},
		"an escape":   {"\x1b[31m", plain},
		"no ASCII":    {"\u00e9", plain},
		"a long text": {strings.Repeat("a", 701), plain},
	} {
		t.Run(name, func(t *testing.T) {
			next := runTransport
			t.Cleanup(func() { runTransport = next })
			runTransport = func() http.RoundTripper {
				return answers{&http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{"Health-Failing": {c.header}}, Body: http.NoBody}}
			}
			if got := get(t.Context(), 5*time.Second, "http://127.0.0.1:1/healthz"); got != c.want {
				t.Errorf("get = %q, want %q", got, c.want)
			}
		})
	}
}

type answers struct{ resp *http.Response }

func (a answers) RoundTrip(req *http.Request) (*http.Response, error) {
	a.resp.Request = req
	return a.resp, nil
}
