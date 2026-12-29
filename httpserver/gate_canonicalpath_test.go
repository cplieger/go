package httpserver_test

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// nonCanonicalTargets are paths CanonicalPaths refuses that would otherwise
// reach the rigs' routes, cleaned by a redirect or matched as written.
var nonCanonicalTargets = []string{"//items/1", "/items/./1", "/x/../items/1", "/items/%2e%2e", "/items/%2E", "/items/a%2Fb", "/items/a%5Cb"}

// wantNonCanonical checks the gates' 400 non_canonical_path, recorded as the
// request's refusal, with no redirect and no echo of the path.
func wantNonCanonical(t *testing.T, resp *gateAnswer, refusal errcode.Code) {
	t.Helper()
	if resp.StatusCode != http.StatusBadRequest || errorCode(t, resp) != "non_canonical_path" || resp.Header.Get("Location") != "" {
		t.Fatalf("status %d Location %q body %s, want 400 non_canonical_path", resp.StatusCode, resp.Header.Get("Location"), resp.Body)
	}
	wantFixedRefusal(t, resp.Body)
	if refusal != "non_canonical_path" {
		t.Errorf("metric refusal %q, want non_canonical_path", refusal)
	}
}

// wantFixedRefusal fails unless body is the non_canonical_path envelope with its fixed code, message and
// remediation and a request_id the server generated, so no field can echo the path. Comparing whole fields keeps a
// path that happens to occur in the fixed text, such as "*", from reading as an echo.
func wantFixedRefusal(t *testing.T, body []byte) {
	t.Helper()
	var env map[string]string
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode the envelope %s: %v", body, err)
	}
	want := map[string]string{"code": "non_canonical_path", "message": "request path is not canonical", "remediation": httpserver.CodeSpecs()["non_canonical_path"].Remediation}
	for k, v := range env {
		switch {
		case k == "request_id":
			if v == "" {
				t.Error("request_id is empty")
			}
		case want[k] != v:
			t.Errorf("envelope %s = %q, want %q", k, v, want[k])
		}
	}
	if len(env) != len(want)+1 {
		t.Errorf("envelope %s has fields beyond code, message, remediation and request_id", body)
	}
}

func caseName(target string) string { return strings.ReplaceAll(target, "/", "|") }

// tlsExchange writes head on a fresh TLS connection to the rig and reads the
// answer, so a request line no client would send arrives as written.
func tlsExchange(t *testing.T, rig *gateRig, head string) *gateAnswer {
	t.Helper()
	conn, err := tls.Dial("tcp", rig.addr, rig.tlsCfg.Clone())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, head+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return readAnswer(t, resp)
}

func TestHTTPSGateRefusesANonCanonicalPathAfterTheHostCheck(t *testing.T) {
	rig := newHTTPSGateRig(t, gateRigConfig{publicURLs: []string{"https://app.example"}, trusted: []string{"127.0.0.1"}})
	for _, target := range nonCanonicalTargets {
		t.Run(caseName(target), func(t *testing.T) {
			req := rig.request(t, http.MethodGet, target)
			req.Header.Set("X-Forwarded-Proto", "https")
			resp := rig.do(t, req)
			wantNonCanonical(t, resp, rig.metric(t).Refusal)
			wantBaseline(t, resp)
			if resp.Header.Get("Strict-Transport-Security") == "" {
				t.Error("the refusal of a request that counts as HTTPS carries no HSTS")
			}

			req = rig.request(t, http.MethodGet, target)
			req.Host = "evil.example"
			req.Header.Set("X-Forwarded-Proto", "https")
			if resp := rig.do(t, req); errorCode(t, resp) != "host_not_allowed" {
				t.Errorf("an off-list Host: status %d, want the Host check's 403 first", resp.StatusCode)
			}
			rig.metric(t)

			req = rig.request(t, http.MethodGet, target)
			if resp := rig.do(t, req); errorCode(t, resp) != "forwarded_proto_required" {
				t.Errorf("a trusted peer's plain request: status %d, want its own 400 forwarded_proto_required", resp.StatusCode)
			}
			rig.metric(t)
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached a route", n)
			}
		})
	}
	t.Run("an origin-form CONNECT is judged", func(t *testing.T) {
		resp := tlsExchange(t, rig, "CONNECT //items/1 HTTP/1.1\r\nHost: app.example\r\nX-Forwarded-Proto: https")
		wantNonCanonical(t, resp, rig.metric(t).Refusal)
	})
	t.Run("an authority-form CONNECT is passed on", func(t *testing.T) {
		resp := tlsExchange(t, rig, "CONNECT app.example:443 HTTP/1.1\r\nHost: app.example\r\nX-Forwarded-Proto: https")
		if m := rig.metric(t); m.Refusal != "" || resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
			t.Errorf("status %d refusal %q body %s, want the chain's answer", resp.StatusCode, m.Refusal, resp.Body)
		}
	})
}

func TestHTTPGateRefusesANonCanonicalPathBeforeTheRedirect(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{publicURLs: []string{"https://app.example"}})
	for _, target := range nonCanonicalTargets {
		t.Run(caseName(target), func(t *testing.T) {
			resp := plainExchange(t, rig.addr, "GET "+target+" HTTP/1.1\r\nHost: app.example", "")
			wantNonCanonical(t, resp, rig.metric(t).Refusal)
			wantBaseline(t, resp)

			resp = plainExchange(t, rig.addr, "POST "+target+" HTTP/1.1\r\nHost: app.example\r\nContent-Length: 100000", "part")
			if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "auth_https_required" || !resp.Close {
				t.Errorf("a write: status %d close %v, want the write refusal's 403 with the connection closed", resp.StatusCode, resp.Close)
			}
			rig.metric(t)
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached a route", n)
			}
		})
	}
}

// Both gates judge the path as the request line spells it: an encoded "/" or
// "\" beside a byte RFC 3986 keeps out of a path, which makes Go rebuild the
// escaped path with a real "/", is refused, and so is such a byte alone, on a
// route's path and on a protocol surface's.
func TestGatesJudgeThePathAsTheRequestSpellsIt(t *testing.T) {
	secure := newHTTPSGateRig(t, gateRigConfig{publicURLs: []string{"https://app.example"}, trusted: []string{"127.0.0.1"}})
	plain := newHTTPGateRig(t, httpRigConfig{publicURLs: []string{"https://app.example"}})
	for _, target := range []string{"/items/a%2Fb{", "/items/a%5Cb|", "/items/1^", "/torznab/a%2F..%2Fb{", "/torznab/a%2Fb`"} {
		t.Run(caseName(target), func(t *testing.T) {
			resp := tlsExchange(t, secure, "GET "+target+" HTTP/1.1\r\nHost: app.example\r\nX-Forwarded-Proto: https")
			wantNonCanonical(t, resp, secure.metric(t).Refusal)
			resp = plainExchange(t, plain.addr, "GET "+target+"?t=caps HTTP/1.1\r\nHost: app.example", "")
			wantNonCanonical(t, resp, plain.metric(t).Refusal)
			if n, r := secure.reached.Load()+plain.reached.Load(), plain.refused.Load(); n != 0 || r != 0 {
				t.Errorf("%d requests reached a route and %d a surface's Refuse", n, r)
			}
		})
	}
}

// A target with no rooted canonical path is refused, so a Location is only
// ever built from a canonical path, which cannot name another host.
func TestHTTPGateRefusesATargetThatIsNoPath(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{publicURLs: []string{"https://app.example"}})
	for _, target := range []string{"x:@evil.example/p", "a:b", "*", "http://app.example", "http://app.example//evil.example/p", "//evil.example/p"} {
		t.Run(caseName(target), func(t *testing.T) {
			resp := plainExchange(t, rig.addr, "GET "+target+" HTTP/1.1\r\nHost: app.example", "")
			wantNonCanonical(t, resp, rig.metric(t).Refusal)
		})
	}
}

// A surface path ServeMux would clean, or one holding an encoded dot segment
// or an encoded separator, is refused before the surface arm, so neither the
// surface's handler nor its Refuse sees it.
func TestHTTPGateRefusesANonCanonicalSurfacePath(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{})
	for _, p := range []string{"/torznab/../api", "/torznab/%2e%2e/api", "/torznab/%2E%2E/api", "/torznab/./api", "/torznab/%2e/api", "/x/../torznab/api", "/torznab//api", "/torznab/a%2F..%2Fb", "/torznab/%2F%2Fx", "/torznab/a%5Cb"} {
		t.Run(caseName(p), func(t *testing.T) {
			for _, query := range []string{"?apikey=k", "?t=caps"} {
				resp := rig.surfaceGet(t, p+query, "")
				wantNonCanonical(t, resp, rig.metric(t).Refusal)
				wantSurfaceHeaders(t, resp)
			}
			if n, r := rig.reached.Load(), rig.refused.Load(); n != 0 || r != 0 {
				t.Errorf("%d requests reached the handler and %d Refuse", n, r)
			}
		})
	}
}

// A canonical path under a prefix is a surface request as ServeMux routes it
// under the prefix as written: a double-encoded slash decodes once to "%2F",
// which is no separator.
func TestHTTPGateServesACanonicalSurfacePathAsWritten(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{})
	for _, p := range []string{"/torznab/a%252F..%252Fb", "/torznab/%252F%252Fx"} {
		t.Run(caseName(p), func(t *testing.T) {
			before := rig.reached.Load()
			resp := rig.surfaceGet(t, p+"?apikey=k", "")
			rig.metric(t)
			if resp.StatusCode != http.StatusOK || rig.reached.Load() != before+1 {
				t.Errorf("status %d, want the surface's route", resp.StatusCode)
			}
		})
	}
}
