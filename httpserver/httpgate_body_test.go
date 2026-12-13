package httpserver_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// plainExchange writes head and, when part is set, the start of a body the
// request declares longer, on a fresh connection, and reads the answer.
func plainExchange(t *testing.T, addr, head, part string) *gateAnswer {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, head+"\r\n\r\n"+part); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer while the body is still arriving: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	return readAnswer(t, resp)
}

// The HTTP port decides "carries a body" from the length the server parsed,
// on requests sent through a real connection, and answers before reading it.
func TestHTTPGateDecidesTheBodyFromTheParsedLength(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{publicURLs: []string{"https://app.example"}})
	for _, tc := range []struct {
		name, head, part string
		status           int
	}{
		{name: "a chunked GET", head: "GET /items/1 HTTP/1.1\r\nHost: app.example\r\nTransfer-Encoding: chunked", part: "5\r\nhel", status: http.StatusForbidden},
		{name: "a GET with Content-Length: 5", head: "GET /items/1 HTTP/1.1\r\nHost: app.example\r\nContent-Length: 5", part: "he", status: http.StatusForbidden},
		{name: "a surface GET with a body", head: "GET /torznab/api?apikey=k HTTP/1.1\r\nHost: app.example\r\nContent-Length: 5", part: "he", status: http.StatusForbidden},
		{name: "a write whose body is still arriving", head: "POST /items HTTP/1.1\r\nHost: app.example\r\nContent-Length: 100000", part: "part", status: http.StatusForbidden},
		{name: "a bodyless GET", head: "GET /items/1 HTTP/1.1\r\nHost: app.example", status: http.StatusPermanentRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := plainExchange(t, rig.addr, tc.head, tc.part)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.status)
			}
			if wantClose := tc.status != http.StatusPermanentRedirect; resp.Close != wantClose {
				t.Errorf("close %v, want %v", resp.Close, wantClose)
			}
			if tc.status == http.StatusForbidden && errorCode(t, resp) != "auth_https_required" {
				t.Error("want auth_https_required")
			}
			rig.metric(t)
			if n, r := rig.reached.Load(), rig.refused.Load(); n != 0 || r != 0 {
				t.Errorf("%d requests reached a route and %d the surface's Refuse", n, r)
			}
		})
	}
}
