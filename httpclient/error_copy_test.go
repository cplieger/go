package httpclient_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

func TestStatusError_copyHidesTheOrigin(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	_, err := httpclient.GetBytes(t.Context(), srv.Client(), srv.URL)
	se, ok := errors.AsType[*httpclient.StatusError](err)
	if !ok || se.RequestOrigin() != srv.URL {
		t.Fatalf("GetBytes of a missing page = %v, want a *StatusError with the origin %s", err, srv.URL)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	type holder struct{ v any }
	for _, v := range []any{se, *se, holder{se}, holder{*se}, []any{*se}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			if s := fmt.Sprintf(verb, v); strings.Contains(s, host) || strings.Contains(s, fmt.Sprintf("%x", host)) {
				t.Errorf("%s of %T shows the origin: %s", verb, v, s)
			}
		}
	}
}

// peerError is an error whose value is the other side's text, as reading a
// closed HTTP/2 connection returns one.
type peerError struct{ text string }

func (peerError) Error() string { return "peer" }

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestGetBytes_errorHidesThePeersText(t *testing.T) {
	cause := peerError{"PEERTEXT"}
	_, err := httpclient.GetBytes(t.Context(), &http.Client{Transport: failingTransport{cause}}, "http://example.com")
	if !errors.Is(err, cause) {
		t.Fatalf("GetBytes = %v, want an error that is the transport's", err)
	}
	for verb := 'A'; verb <= 'z'; verb++ {
		for _, flag := range []string{"%", "%+", "%#"} {
			if s := fmt.Sprintf(flag+string(verb), err); strings.Contains(s, cause.text) {
				t.Errorf("%s%c shows the peer's text: %s", flag, verb, s)
			}
		}
	}
}
