// Package wrapglobal stands for an instrumentation package: when Env is set,
// its init replaces http.DefaultTransport with a counting wrapper. A test
// binary that imports it into httpclient's own tests initializes it before
// httpclient.
package wrapglobal

import (
	"net/http"
	"os"
	"sync/atomic"
)

// Env is the variable that turns the wrapping on.
const Env = "HTTPCLIENT_TEST_WRAP_DEFAULT_TRANSPORT"

// Transport is the wrapper; Requests counts the requests it carries.
type Transport struct {
	http.RoundTripper
	Requests atomic.Int64
}

// RoundTrip counts r and sends it through the wrapped transport.
func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.Requests.Add(1)
	return t.RoundTripper.RoundTrip(r)
}

func init() {
	if os.Getenv(Env) != "" {
		http.DefaultTransport = &Transport{RoundTripper: http.DefaultTransport}
	}
}
