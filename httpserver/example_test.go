package httpserver_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/masked"
)

func ExampleValidRequestID() {
	fmt.Println(httpserver.ValidRequestID("abc-123_XYZ"))
	fmt.Println(httpserver.ValidRequestID("bad id"))
	// Output:
	// true
	// false
}

func ExampleOK() {
	rr := httptest.NewRecorder()
	httpserver.OK(rr)
	fmt.Print(rr.Body.String())
	// Output:
	// {"ok":true}
}

func ExampleWriteError() {
	rr := httptest.NewRecorder()
	// Logging puts the request id in the context; without one WriteError
	// mints a fresh id.
	r := httptest.NewRequest(http.MethodPost, "/things", nil)
	r = r.WithContext(httpserver.WithRequestID(r.Context(), "req-1"))
	httpserver.WriteError(rr, r, http.StatusBadRequest, "bad_request", "invalid payload")
	fmt.Print(rr.Body.String())
	// Output:
	// {"code":"bad_request","message":"invalid payload","remediation":"Fix the request as the message describes, then resend it.","request_id":"req-1"}
}

func ExampleMethodNotAllowed() {
	rr := httptest.NewRecorder()
	// A route serving GET and POST refuses everything else, and RFC 9110
	// requires the 405 to advertise BOTH permitted methods, not just one.
	r := httptest.NewRequest(http.MethodDelete, "/things", nil)
	r = r.WithContext(httpserver.WithRequestID(r.Context(), "req-2"))
	httpserver.MethodNotAllowed(nil, http.MethodGet, http.MethodPost).ServeHTTP(rr, r)
	fmt.Println(rr.Code)
	fmt.Println(rr.Header().Get("Allow"))
	fmt.Print(rr.Body.String())
	// Output:
	// 405
	// GET, POST
	// {"code":"method_not_allowed","message":"method not allowed","remediation":"Resend with a method the Allow header lists.","request_id":"req-2"}
}

func ExampleWithRecordRouteMetric() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /beat/{id}", func(http.ResponseWriter, *http.Request) {})
	h := httpserver.Logging(
		httpserver.WithLogger(slog.New(slog.DiscardHandler)),
		httpserver.WithRecordRouteMetric(func(m httpserver.RequestMetric) {
			fmt.Println(m.Method, m.Path, m.Status)
		}),
	)(mux)

	// A HEAD probe records HEAD, not the pattern's GET, so the metric and the
	// access line agree on the method; every id records as one series.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodHead, "/beat/7", nil))
	// A non-standard method collapses onto one bucket, so a caller cannot mint
	// a series per invented token. The access line still records the token.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PROPFIND", "/beat/7", nil))
	// Nothing matched: every unrouted request shares one path label.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nope", nil))
	// Output:
	// HEAD /beat/{id} 200
	// other unmatched 405
	// GET unmatched 404
}

func ExampleNewStaticTokenVerifier() {
	v := httpserver.NewStaticTokenVerifier(masked.NewSecret("s3cr3t"))
	fmt.Println(v.Verify("s3cr3t"))
	fmt.Println(v.Verify("wrong"))
	// An unset secret fails closed: even an empty presented value is rejected.
	unset := httpserver.NewStaticTokenVerifier(masked.Secret{})
	fmt.Println(unset.Verify(""))
	// Output:
	// true
	// false
	// false
}

func ExampleGzip() {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[` + strings.Repeat(`"item",`, 400) + `"item"]}`))
	})
	// The event stream must reach the client write by write, so it is skipped.
	events := func(r *http.Request) bool { return r.URL.Path == "/events" }
	h := httpserver.Chain(api, httpserver.Recoverer(), httpserver.Gzip(httpserver.WithGzipSkip(events)))

	for _, path := range []string{"/items", "/events"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		fmt.Printf("%s: %q\n", path, rec.Header().Get("Content-Encoding"))
	}
	// Output:
	// /items: "gzip"
	// /events: ""
}

func ExampleSetChallenge() {
	h := http.Header{}
	httpserver.SetChallenge(h, httpserver.Challenge{
		Scheme: "Bearer",
		Params: []httpserver.AuthParam{{Name: "realm", Value: "myapp"}},
	})
	fmt.Println(h.Get("WWW-Authenticate"))
	// Output: Bearer realm="myapp"
}

func ExampleCheckFieldValue() {
	err := httpserver.CheckFieldValue("a-token-pasted-with-a-newline\n")
	fmt.Println(errors.Is(err, httpserver.ErrFieldControl), err)
	// Output: true httpserver: field value holds an ASCII control byte or DEL at byte 29
}
