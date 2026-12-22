package fixtures_test

import (
	"bufio"
	"bytes"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/apptest/fixtures"
)

// client leaves a gzip body as it arrived.
var client = &http.Client{Transport: &http.Transport{DisableCompression: true}}

// reply is one response, its body read and closed.
type reply struct {
	header http.Header
	body   []byte
	status int
}

// do sends one request and returns its reply.
func do(t *testing.T, method, url string, body io.Reader, header http.Header) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(req.Header, header)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{header: resp.Header, body: b, status: resp.StatusCode}
}

func TestReplayServesEachAnswerAsRecorded(t *testing.T) {
	routes := map[string]fixtures.Answer{
		"GET /System/Info": {
			Header: http.Header{"Content-Type": {"application/json; charset=utf-8"}, "Server": {"Example/1.0"}},
			Body:   []byte(`{"Version":"1.0"}`), Status: 200,
		},
		"GET /archive.gz": {
			Header: http.Header{"Content-Type": {"application/gzip"}, "Content-Encoding": {"gzip"}, "x-upstream": {"one", "two"}},
			Body:   gzipBody(t), Status: 200,
		},
		"POST /Sessions/Logout": {Status: 204},
		"GET /cached":           {Header: http.Header{"ETag": {`"v1"`}}, Status: 304},
		"GET /missing": {
			Header: http.Header{"content-type": {"text/html"}, "via": {"1.1 proxy"}, "x-plex-protocol": {"1.0"}},
			Body:   []byte("<html>not here</html>"), Status: 404,
		},
		"GET /plain?x=1": {Body: []byte("plain text with no type"), Status: 200},
	}
	srv := fixtures.NewReplay(t, routes).Server(t)
	for route, a := range routes {
		t.Run(strings.NewReplacer("/", "_", " ", "_").Replace(route), func(t *testing.T) {
			method, uri, _ := strings.Cut(route, " ")
			resp := do(t, method, srv.URL+uri, nil, nil)
			if resp.status != a.Status {
				t.Errorf("status = %d, want %d", resp.status, a.Status)
			}
			want := http.Header{}
			for name, values := range a.Header {
				want[http.CanonicalHeaderKey(name)] = values
			}
			got := resp.header.Clone()
			delete(got, "Content-Length")
			if !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("headers = %v, want %v and no added Date or Content-Type", got, want)
			}
			if !bytes.Equal(resp.body, a.Body) {
				t.Errorf("body = %q, want %q", resp.body, a.Body)
			}
		})
	}
}

func TestReplayKeepsTheRecordedHeaderCase(t *testing.T) {
	srv := fixtures.ReplayAll(t, fixtures.Answer{Header: http.Header{"x-plex-protocol": {"1.0"}}, Status: 200}).Server(t)
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: replay.invalid\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(bufio.NewReader(conn))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("\r\nx-plex-protocol: 1.0\r\n")) {
		t.Errorf("response does not carry the header as recorded:\n%s", raw)
	}
}

func TestReplayAllAnswersEveryRequest(t *testing.T) {
	p := fixtures.ReplayAll(t, fixtures.Answer{Body: []byte("same"), Status: http.StatusAccepted})
	srv := p.Server(t)
	for _, target := range []struct{ method, uri string }{{http.MethodGet, "/a"}, {http.MethodPost, "/b?c=d"}} {
		resp := do(t, target.method, srv.URL+target.uri, nil, nil)
		if resp.status != http.StatusAccepted || string(resp.body) != "same" {
			t.Errorf("%s %s = %d %q, want 202 %q", target.method, target.uri, resp.status, resp.body, "same")
		}
	}
	if n := len(p.Requests()); n != 2 {
		t.Errorf("Requests() holds %d, want 2", n)
	}
	if m := p.Misses(); len(m) != 0 {
		t.Errorf("Misses() = %v, want none", m)
	}
}

func TestReplayKeepsRequestsAndMisses(t *testing.T) {
	p := fixtures.NewReplay(t, map[string]fixtures.Answer{"POST /items": {Status: http.StatusCreated}})
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)

	resp := do(t, http.MethodPost, srv.URL+"/items", strings.NewReader("synthetic body"), http.Header{"Authorization": {"test-key"}})
	if resp.status != http.StatusCreated {
		t.Errorf("routed POST status = %d, want 201", resp.status)
	}
	resp = do(t, http.MethodGet, srv.URL+"/nowhere?q=1", nil, nil)
	if resp.status != http.StatusNotFound || len(resp.body) != 0 {
		t.Errorf("miss = %d %q, want 404 with an empty body", resp.status, resp.body)
	}
	if _, ok := resp.header["Content-Type"]; ok {
		t.Errorf("miss carries Content-Type %q, want none", resp.header["Content-Type"])
	}
	resp = do(t, http.MethodPost, srv.URL+"/items", bytes.NewReader(make([]byte, fixtures.MaxRequestBody+1)), nil)
	if resp.status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized POST status = %d, want 413", resp.status)
	}

	reqs := p.Requests()
	if len(reqs) != 3 {
		t.Fatalf("Requests() holds %d, want 3", len(reqs))
	}
	first := reqs[0]
	if first.Method != http.MethodPost || first.URI != "/items" || string(first.Body) != "synthetic body" || first.Header.Get("Authorization") != "test-key" {
		t.Errorf("first request = %s %s %q auth %q, want POST /items %q auth test-key",
			first.Method, first.URI, first.Body, first.Header.Get("Authorization"), "synthetic body")
	}
	if got := reqs[1].Route(); got != "GET /nowhere?q=1" {
		t.Errorf("second route = %q, want %q", got, "GET /nowhere?q=1")
	}
	if n := len(reqs[2].Body); n != fixtures.MaxRequestBody {
		t.Errorf("oversized request kept %d bytes, want %d", n, fixtures.MaxRequestBody)
	}
	var misses []string
	for _, m := range p.Misses() {
		misses = append(misses, m.Route())
	}
	if want := []string{"GET /nowhere?q=1", "POST /items"}; !slices.Equal(misses, want) {
		t.Errorf("Misses() = %q, want %q", misses, want)
	}
}

func TestRequestsReturnsACopy(t *testing.T) {
	p := fixtures.ReplayAll(t, fixtures.Answer{Status: 200})
	srv := p.Server(t)
	do(t, http.MethodPost, srv.URL+"/a", strings.NewReader("body"), http.Header{"X-Note": {"a"}})
	got := p.Requests()
	got[0].Header.Set("X-Note", "changed")
	got[0].Body[0] = 'B'
	again := p.Requests()[0]
	if again.Header.Get("X-Note") != "a" || string(again.Body) != "body" {
		t.Errorf("a change to a returned request reached the replay: %q %q", again.Header.Get("X-Note"), again.Body)
	}
}

func TestReplayRequests_Concurrent(t *testing.T) {
	p := fixtures.ReplayAll(t, fixtures.Answer{Status: 200})
	srv := p.Server(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/a", nil)
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		})
	}
	wg.Wait()
	if n := len(p.Requests()); n != 8 {
		t.Errorf("Requests() holds %d, want 8", n)
	}
}

func TestServerFailsOnAMiss(t *testing.T) {
	p := fixtures.NewReplay(t, map[string]fixtures.Answer{"GET /here": {Status: 200}})
	r := run(t, func(tb testing.TB) {
		srv := p.Server(tb)
		do(t, http.MethodGet, srv.URL+"/here", nil, nil)
		do(t, http.MethodGet, srv.URL+"/nowhere", nil, nil)
	})
	if want := []string{"fixtures: request 2 has no recorded answer: no route is its method and URI"}; !slices.Equal(r.errors, want) {
		t.Errorf("errors = %q, want %q", r.errors, want)
	}
}

func TestNewReplayRefuses(t *testing.T) {
	ok := fixtures.Answer{Status: 200}
	tests := []struct {
		name   string
		routes map[string]fixtures.Answer
	}{
		{"a key without a space", map[string]fixtures.Answer{"GET/x": ok}},
		{"a key whose URI is no path", map[string]fixtures.Answer{"GET x": ok}},
		{"a key whose method is no token", map[string]fixtures.Answer{"G(T /x": ok}},
		{"a key whose URI holds a space", map[string]fixtures.Answer{"GET /x y": ok}},
		{"status 0", map[string]fixtures.Answer{"GET /x": {}}},
		{"a framing header", map[string]fixtures.Answer{"GET /x": {Header: http.Header{"Content-Length": {"2"}}, Status: 200}}},
		{"a 304 with a body", map[string]fixtures.Answer{"GET /x": {Body: []byte("x"), Status: 304}}},
		{"Content-Type on a 304", map[string]fixtures.Answer{"GET /x": {Header: http.Header{"Content-Type": {"text/plain"}}, Status: 304}}},
		{"content-type on a 304", map[string]fixtures.Answer{"GET /x": {Header: http.Header{"content-type": {"text/plain"}}, Status: 304}}},
		{"a header value that is not UTF-8", map[string]fixtures.Answer{"GET /x": {Header: http.Header{"Server": {"proxy\xff"}}, Status: 200}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := run(t, func(tb testing.TB) { fixtures.NewReplay(tb, tt.routes) })
			if r.fatal == "" {
				t.Errorf("NewReplay accepted %s", tt.name)
			}
		})
	}
	t.Run("ReplayAll with status 0", func(t *testing.T) {
		r := run(t, func(tb testing.TB) { fixtures.ReplayAll(tb, fixtures.Answer{}) })
		if r.fatal == "" {
			t.Error("ReplayAll accepted an answer with status 0")
		}
	})
}
