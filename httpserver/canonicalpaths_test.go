package httpserver_test

import (
	"bufio"
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// canonicalProbes are raw request lines and whether CanonicalPaths refuses
// each: every spelling ServeMux would 307 to a cleaned path, every segment
// that decodes to "." or ".." or holds "/" or "\" once decoded, every path
// with a byte RFC 3986 keeps out of a path, which ServeMux would route
// re-escaped from the decoded path, and none of the legitimate escapes,
// escaped aliases, double-encoded separators, sub-delimiters or
// authority-form CONNECT targets.
var canonicalProbes = []struct {
	method, target string
	refuse         bool
}{
	{"GET", "//healthz", true},
	{"GET", "/./healthz", true},
	{"GET", "/x/../healthz", true},
	{"GET", "/api//tools", true},
	{"GET", "/api/./tools", true},
	{"GET", "//api/tools", true},
	{"GET", "/api/tools//gopls", true},
	{"POST", "/api/kiro-cli/./rescan", true},
	{"GET", "/api/sessions//abc", true},
	{"POST", "/beat//", true},
	{"POST", "/beat/./abc", true},
	{"POST", "//beat/abc", true},
	{"GET", "/static//app.js", true},
	{"GET", "//heal%74hz", true},
	{"GET", "/api/%73essions//abc", true},
	{"POST", "/%62eat//", true},
	{"GET", "http://probe.test//healthz", true},
	{"GET", "http://probe.test", true},
	{"GET", "/api/%2e/tools", true},
	{"GET", "/%2e%2e/healthz", true},
	{"GET", "/api/tools/%2e%2e", true},
	{"GET", "/api/tools/%2E", true},
	{"GET", "/api/sessions/%2e%2e", true},
	{"POST", "/beat/%2e%2e", true},
	{"POST", "/beat/%2E/x", true},
	{"GET", "/files/%2e%2e", true},
	{"GET", "/raw/a/%2e%2e/b", true},
	{"GET", "/raw/a/.%2e/b", true},
	{"GET", "/raw/a/%2E./b", true},
	{"GET", "/files/..%2F..%2Fx", true},
	{"GET", "/files/a%2Fb", true},
	{"GET", "/files/a%2fb", true},
	{"GET", "/files/a%5Cb", true},
	{"GET", "/files/a%5cb", true},
	{"GET", `/files/a\b`, true},
	{"GET", "/files/%2F", true},
	{"GET", "/files/a%2F%2Fb", true},
	{"GET", "/files/https:%2F%2Fexample.com", true},
	{"GET", "/files/https%3A%2F%2Fexample.com%2F", true},
	{"GET", "/api/tools%2F%2Fgopls", true},
	{"GET", "/raw/a/b%2Fc", true},
	{"GET", "/api/sessions/a%5C..%5Cb", true},
	{"GET", "/files/a%2Fb{", true},
	{"GET", "/files/a%2Fb|", true},
	{"GET", "/files/a%2fb^", true},
	{"GET", "/files/a%2Fb`", true},
	{"GET", `/files/a%2Fb"`, true},
	{"GET", "/files/a%5Cb}", true},
	{"GET", "/files/{a%2Fb", true},
	{"GET", "/files/a%2Fb\xc3\xa9", true},
	{"GET", "/raw/a/b%2Fc|", true},
	{"GET", "/raw/a/%2e%2e/b{", true},
	{"GET", "/files/a{b", true},
	{"GET", "/files/a|b", true},
	{"GET", "/files/a<b>", true},
	{"GET", "/files/caf\xc3\xa9", true},
	{"GET", "/files/a#b", true},
	{"GET", "/healthz/", false},
	{"GET", "/healthz", false},
	{"GET", "/api/tools/gopls", false},
	{"POST", "/beat/abc", false},
	{"GET", "/api/%74ools", false},
	{"GET", "/heal%74hz", false},
	{"GET", "/api/sessions/%61bc", false},
	{"GET", "/files/a%3Ab", false},
	{"GET", "/files/caf%C3%A9", false},
	{"GET", "/files/a%20b", false},
	{"GET", "/files/a%7Eb", false},
	{"GET", "/files/a%2Eb", false},
	{"GET", "/files/%2e%2e%2e", false},
	{"GET", "/files/a%25b", false},
	{"GET", "/files/%252F", false},
	{"GET", "/files/a%252Fb", false},
	{"GET", "/files/a%255Cb", false},
	{"GET", "/raw/a/b/c", false},
	{"GET", "/files/...", false},
	{"GET", "/files/a!$&'()*+,;=:@b", false},
	{"GET", "/files/a-._~b", false},
	{"GET", "/files/a%7Bb", false},
	{"GET", "/files/a%7cb", false},
	{"GET", "/healthz?x=//a/../b", false},
	{"GET", "/static", false},
	{"CONNECT", "/api//tools", true},
	{"CONNECT", "/files/%2e%2e", true},
	{"CONNECT", "/beat/%2e%2e/x", true},
	{"CONNECT", "/files/a%2Fb", true},
	{"CONNECT", "probe.test:443", false},
}

// canonicalRig is CanonicalPaths below Logging over a mux of the probe's
// route shapes, on a real listener so each request line arrives as written.
type canonicalRig struct {
	metrics chan httpserver.RequestMetric
	reached atomic.Int32
	addr    string
}

func newCanonicalRig(t *testing.T, errs httpserver.ErrorResponder) *canonicalRig {
	t.Helper()
	rig := &canonicalRig{metrics: make(chan httpserver.RequestMetric, 8)}
	mux := http.NewServeMux()
	for _, p := range []string{
		"/healthz", "GET /api/sessions/{id}", "/api/tools", "/api/tools/", "POST /api/kiro-cli/rescan",
		"POST /beat/{id}", "/beat/{$}", "/beat/{id}/{rest...}", "GET /static/", "GET /files/{name}", "GET /raw/{rest...}",
	} {
		mux.HandleFunc(p, func(http.ResponseWriter, *http.Request) { rig.reached.Add(1) })
	}
	h := httpserver.Chain(mux,
		httpserver.Logging(
			httpserver.WithLogger(slog.New(slog.DiscardHandler)),
			httpserver.WithRecordRouteMetric(func(m httpserver.RequestMetric) { rig.metrics <- m }),
		),
		httpserver.CanonicalPaths(errs),
	)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rig.addr = srv.Listener.Addr().String()
	return rig
}

func (g *canonicalRig) send(t *testing.T, method, target string) *gateAnswer {
	t.Helper()
	return plainExchange(t, g.addr, method+" "+target+" HTTP/1.1\r\nHost: probe.test\r\nConnection: close", "")
}

func TestCanonicalPathsRefusesEveryNonCanonicalSpelling(t *testing.T) {
	rig := newCanonicalRig(t, nil)
	for _, p := range canonicalProbes {
		t.Run(p.method+" "+strings.ReplaceAll(p.target, "/", "|"), func(t *testing.T) {
			before := rig.reached.Load()
			resp := rig.send(t, p.method, p.target)
			m := (&gateRig{metrics: rig.metrics}).metric(t)
			if !p.refuse {
				if resp.StatusCode == http.StatusBadRequest && bytes.Contains(resp.Body, []byte("non_canonical_path")) {
					t.Fatalf("refused a request it must pass: %s", resp.Body)
				}
				if m.Refusal != "" {
					t.Errorf("metric refusal %q on a passed request", m.Refusal)
				}
				return
			}
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", resp.StatusCode)
			}
			env := strictEnvelopeFrom(t, resp)
			want := httpserver.CodeSpecs()["non_canonical_path"]
			if env.Code != "non_canonical_path" || env.Message != "request path is not canonical" || env.Remediation != want.Remediation || want.Remediation == "" {
				t.Errorf("envelope %+v, want non_canonical_path with the fixed message and CodeSpecs' remediation", env)
			}
			wantFixedRefusal(t, resp.Body)
			if m.Refusal != "non_canonical_path" {
				t.Errorf("metric refusal %q, want non_canonical_path", m.Refusal)
			}
			if n := rig.reached.Load() - before; n != 0 {
				t.Errorf("%d requests reached a route", n)
			}
		})
	}
}

// An encoded "/" or "\" is refused whatever other byte the path holds, in
// particular one RFC 3986 keeps out of a path, which makes Go rebuild the
// escaped path from the decoded one, where the "%2F" is a real "/".
func TestCanonicalPathsRefusesAnEncodedSeparatorBesideAnyByte(t *testing.T) {
	h := httpserver.CanonicalPaths(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a path holding an encoded separator reached the handler")
	}))
	cases := 0
	for b := 0x21; b <= 0xff; b++ {
		switch b {
		case '?', '%', 0x7f: // '?' starts the query, a lone '%' is no escape, DEL is a control byte
			continue
		}
		for _, sep := range []string{"%2F", "%2f", "%5C", "%5c"} {
			for _, target := range []string{"/files/a" + sep + "b" + string([]byte{byte(b)}), "/files/" + string([]byte{byte(b)}) + "a" + sep + "b"} {
				r, err := http.ReadRequest(bufio.NewReader(strings.NewReader("GET " + target + " HTTP/1.1\r\nHost: x\r\n\r\n")))
				if err != nil {
					t.Fatalf("%q: %v", target, err)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte(`"non_canonical_path"`)) {
					t.Errorf("%q: status %d body %s, want 400 non_canonical_path", target, rec.Code, rec.Body)
				}
				cases++
			}
		}
	}
	if cases != 220*8 {
		t.Errorf("%d cases, want %d", cases, 220*8)
	}
}

func TestCanonicalPathsWritesThroughItsResponder(t *testing.T) {
	var got errcode.Code
	rig := newCanonicalRig(t, func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
		got = code
		w.WriteHeader(status)
		_, _ = io.WriteString(w, msg)
	})
	resp := rig.send(t, http.MethodGet, "//healthz")
	(&gateRig{metrics: rig.metrics}).metric(t)
	if resp.StatusCode != http.StatusBadRequest || got != "non_canonical_path" || string(resp.Body) != "request path is not canonical" {
		t.Errorf("status %d, code %q, body %q; want the 400 written through errs", resp.StatusCode, got, resp.Body)
	}
}

func TestCodeSpecsHoldsNonCanonicalPath(t *testing.T) {
	want := errcode.Spec{
		Status:      http.StatusBadRequest,
		Remediation: "Resend the path exactly as the API documents it, with no empty, \".\" or \"..\" segment, written or percent-encoded, no percent-encoded \"/\" or \"\\\" inside a segment, and every byte but a letter, a digit and -._~!$&'()*+,;=:@ percent-encoded.",
		NoEffect:    true,
	}
	if got := httpserver.CodeSpecs()["non_canonical_path"]; got != want {
		t.Errorf("CodeSpecs()[non_canonical_path] = %+v, want %+v", got, want)
	}
}
