package httpserver_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

func TestMuxRefusals(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	var pattern string
	served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		pattern = r.Pattern
		_, _ = io.WriteString(w, "served "+string(body))
	})
	mux.Handle("GET /things/{id}", served)
	mux.Handle("PUT /things/{id}", served)
	mux.Handle("/tree/", served)
	mux.Handle("POST /own", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "mine", http.StatusNotFound) }))
	locations := map[string]string{"/tree/../nothing": "/nothing", "/tree": "/tree/"}
	h := httpserver.MuxRefusals(mux, func(w http.ResponseWriter, _ *http.Request, status int, code errcode.Code, msg string) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "app: "+string(code)+", "+msg)
	})
	for _, c := range []struct {
		method, target, body string
		status               int
		want, allow, pattern string
	}{
		{"GET", "/things/1", "", 200, "served ", "", "GET /things/{id}"},
		{"PUT", "/things/1", "the body", 200, "served the body", "", "PUT /things/{id}"},
		{"POST", "/things/1", "the body", 405, "app: method_not_allowed, method not allowed", "GET, HEAD, PUT", ""},
		{"GET", "/nothing", "", 404, "app: not_found, not found", "", ""},
		{"GET", "/tree/../nothing", "", 307, "", "", ""},
		{"GET", "/tree", "", 307, "", "", ""},
		{"POST", "/own", "", 404, "mine\n", "", ""}, // a handler's own answer is its own
	} {
		pattern = ""
		r := httptest.NewRequest(c.method, "http://app.example"+c.target, strings.NewReader(c.body))
		r.Pattern = "/" // of a mux before this one
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Length", "999")
		h.ServeHTTP(rec, r)
		if rec.Code != c.status || rec.Header().Get("Allow") != c.allow || pattern != c.pattern || c.status != 307 && rec.Body.String() != c.want {
			t.Errorf("%s %s = %d %q, Allow %q, pattern %q; want %d %q, %q, %q", c.method, c.target,
				rec.Code, rec.Body, rec.Header().Get("Allow"), pattern, c.status, c.want, c.allow, c.pattern)
		}
		if got := rec.Header().Get("Location"); got != locations[c.target] {
			t.Errorf("%s %s leads to %q, want %q", c.method, c.target, got, locations[c.target])
		}
		if r.Pattern != c.pattern && c.status != 307 && c.target != "/own" {
			t.Errorf("%s %s leaves the pattern %q, want %q", c.method, c.target, r.Pattern, c.pattern)
		}
		if refused := c.status == 404 || c.status == 405; refused && rec.Header().Get("Content-Length") != "" {
			t.Errorf("%s %s keeps a Content-Length of another answer", c.method, c.target)
		}
	}
	star := httptest.NewRequest(http.MethodOptions, "*", nil)
	star.RequestURI = "*"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, star)
	if rec.Code != http.StatusBadRequest || strings.HasPrefix(rec.Body.String(), "app") {
		t.Errorf("a * request = %d %q, want the mux's own answer", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	httpserver.MuxRefusals(mux, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nothing", nil))
	if env := strictEnvelope(t, rec); env.Code != "not_found" {
		t.Errorf("without a writer = %+v, want the standard envelope", env)
	}
}
