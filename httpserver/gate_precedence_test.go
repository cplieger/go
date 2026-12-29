package httpserver_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"golang.org/x/net/http2/hpack"
)

// A trusted peer that sends no single X-Forwarded-Proto: https counts as
// plain on the HTTPS port: a write or a credential is 403, anything else 400,
// with no HSTS and the connection ended.
func TestHTTPSGateTrustedPlainPrecedence(t *testing.T) {
	rig := newHTTPSGateRig(t, gateRigConfig{trusted: []string{"127.0.0.1"}})
	for _, tc := range []struct {
		edit   func(*http.Request)
		name   string
		method string
		path   string
		code   errcode.Code
		status int
	}{
		{
			name: "an Authorization header", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") },
			status: http.StatusForbidden, code: "auth_https_required",
		},
		{
			name: "a credential cookie", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) { r.Header.Set("Cookie", "theme=dark; sid=1") },
			status: http.StatusForbidden, code: "auth_https_required",
		},
		{name: "a credential query parameter", method: http.MethodGet, path: "/items/1?apikey=k", status: http.StatusForbidden, code: "auth_https_required"},
		{name: "a HEAD with a credential", method: http.MethodHead, path: "/items/1?apikey=k", status: http.StatusForbidden, code: "auth_https_required"},
		{name: "a credential-free write", method: http.MethodPost, path: "/items", status: http.StatusForbidden, code: "auth_https_required"},
		{name: "a credential-free DELETE", method: http.MethodDelete, path: "/items/1", status: http.StatusForbidden, code: "auth_https_required"},
		{name: "a credential-free GET", method: http.MethodGet, path: "/items/1", status: http.StatusBadRequest, code: "forwarded_proto_required"},
		{
			name: "a GET with another cookie", method: http.MethodGet, path: "/items/1?q=1", edit: func(r *http.Request) { r.Header.Set("Cookie", "theme=dark") },
			status: http.StatusBadRequest, code: "forwarded_proto_required",
		},
		{
			name: "X-Forwarded-Proto: http", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") },
			status: http.StatusBadRequest, code: "forwarded_proto_required",
		},
		{name: "two X-Forwarded-Proto: https fields", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) {
			r.Header.Add("X-Forwarded-Proto", "https")
			r.Header.Add("X-Forwarded-Proto", "https")
		}, status: http.StatusBadRequest, code: "forwarded_proto_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := rig.request(t, tc.method, tc.path)
			if tc.edit != nil {
				tc.edit(req)
			}
			resp := rig.do(t, req)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.status)
			}
			if tc.method != http.MethodHead {
				if got := errorCode(t, resp); got != tc.code {
					t.Errorf("code %q, want %q", got, tc.code)
				}
			}
			if !resp.Close {
				t.Error("the answer does not end the connection")
			}
			if got := resp.Header.Get("Strict-Transport-Security"); got != "" {
				t.Errorf("HSTS %q on a request that counts as plain", got)
			}
			wantBaseline(t, resp)
			if m := rig.metric(t); m.Refusal != tc.code || m.Status != tc.status {
				t.Errorf("metric = %+v, want refusal %q with %d", m, tc.code, tc.status)
			}
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached a route", n)
			}
		})
	}
	t.Run("the 400 names the header the proxy must set", func(t *testing.T) {
		env := strictEnvelopeFrom(t, rig.do(t, rig.request(t, http.MethodGet, "/items/1")))
		if !strings.Contains(env.Message, "X-Forwarded-Proto") || !strings.Contains(env.Remediation, "X-Forwarded-Proto") {
			t.Errorf("message %q, remediation %q; want both to name X-Forwarded-Proto", env.Message, env.Remediation)
		}
		rig.metric(t)
	})
}

// rawExchange writes head and a partial body on a fresh TLS connection and
// reads the answer, which must arrive while the rest of the body is unsent.
func rawExchange(t *testing.T, rig *gateRig, head string) *gateAnswer {
	t.Helper()
	cfg := rig.tlsCfg.Clone()
	cfg.NextProtos = []string{"http/1.1"}
	conn, err := tls.Dial("tcp", rig.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, head+"\r\n\r\npart"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer while the body is still arriving: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	return readAnswer(t, resp)
}

// The gate answers a body-carrying request from its headers: the answer
// arrives while most of the declared body is unsent, and the body-reading
// route below the gate never runs.
func TestHTTPSGateAnswersBeforeTheBody(t *testing.T) {
	rig := newHTTPSGateRig(t, gateRigConfig{trusted: []string{"127.0.0.1"}})
	for _, tc := range []struct {
		name, head string
		status     int
	}{
		{name: "a write", head: "POST /items HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100000", status: http.StatusForbidden},
		{name: "a chunked write", head: "POST /items HTTP/1.1\r\nHost: localhost\r\nTransfer-Encoding: chunked", status: http.StatusForbidden},
		{name: "a credential-free GET with a body", head: "GET /items/1 HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100000", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := rawExchange(t, rig, tc.head)
			if resp.StatusCode != tc.status || !resp.Close {
				t.Errorf("status %d, close %v; want %d and the connection ended", resp.StatusCode, resp.Close, tc.status)
			}
			rig.metric(t)
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached the body-reading route", n)
			}
		})
	}
}

// h2Answer is what an HTTP/2 client saw for its one stream.
type h2Answer struct {
	fields []hpack.HeaderField
	goAway bool
	closed bool
}

// The HTTP/2 frame types and flags the exchange reads (RFC 9113 section 6).
const (
	h2Data, h2Headers, h2RSTStream, h2Settings, h2GoAway, h2Continuation = 0x0, 0x1, 0x3, 0x4, 0x7, 0x9
	h2EndStream, h2EndHeaders, h2Ack                                     = 0x1, 0x4, 0x1
)

func writeH2Frame(w io.Writer, typ, flags byte, stream uint32, payload []byte) error {
	var head [9]byte
	n := len(payload)
	head[0], head[1], head[2], head[3], head[4] = byte(n>>16), byte(n>>8), byte(n), typ, flags
	binary.BigEndian.PutUint32(head[5:], stream)
	_, err := w.Write(append(head[:], payload...))
	return err
}

func readH2Frame(r io.Reader) (typ, flags byte, stream uint32, payload []byte, err error) {
	var head [9]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, 0, 0, nil, err
	}
	payload = make([]byte, int(head[0])<<16|int(head[1])<<8|int(head[2]))
	_, err = io.ReadFull(r, payload)
	return head[3], head[4], binary.BigEndian.Uint32(head[5:]) &^ (1 << 31), payload, err
}

// h2Refusal opens stream 1 with a POST whose body never ends and reads frames
// until the server has sent GOAWAY and closed the stream, or stops talking.
func h2Refusal(t *testing.T, rig *gateRig) h2Answer {
	t.Helper()
	cfg := rig.tlsCfg.Clone()
	cfg.NextProtos = []string{"h2"}
	conn, err := tls.Dial("tcp", rig.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if p := conn.ConnectionState().NegotiatedProtocol; p != "h2" {
		t.Fatalf("negotiated %q, want h2", p)
	}
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for _, f := range [][2]string{{":method", "POST"}, {":scheme", "https"}, {":authority", "localhost"}, {":path", "/items"}} {
		if err := enc.WriteField(hpack.HeaderField{Name: f[0], Value: f[1]}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(conn, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeH2Frame(conn, h2Settings, 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	// No END_STREAM: the request's body stays open.
	if err := writeH2Frame(conn, h2Headers, h2EndHeaders, 1, block.Bytes()); err != nil {
		t.Fatal(err)
	}
	var a h2Answer
	var fragment []byte
	dec := hpack.NewDecoder(4096, func(f hpack.HeaderField) { a.fields = append(a.fields, f) })
	for !a.goAway || !a.closed {
		typ, flags, stream, payload, err := readH2Frame(conn)
		if err != nil {
			t.Logf("read: %v", err)
			return a
		}
		switch {
		case typ == h2Settings && flags&h2Ack == 0:
			_ = writeH2Frame(conn, h2Settings, h2Ack, 0, nil)
		case (typ == h2Headers || typ == h2Continuation) && stream == 1:
			fragment = append(fragment, payload...)
			if flags&h2EndHeaders != 0 {
				if _, err := dec.Write(fragment); err != nil {
					t.Fatalf("decode the answer's headers: %v", err)
				}
			}
			a.closed = a.closed || typ == h2Headers && flags&h2EndStream != 0
		case typ == h2Data && stream == 1:
			a.closed = a.closed || flags&h2EndStream != 0
		case typ == h2RSTStream && stream == 1:
			a.closed = true
		case typ == h2GoAway:
			a.goAway = true
		}
	}
	return a
}

// On HTTP/2 the gate's Connection: close never reaches the wire; the server
// sends GOAWAY instead and ends the refused stream.
func TestHTTPSGateTrustedPlainWriteOverHTTP2(t *testing.T) {
	rig := newHTTPSGateRig(t, gateRigConfig{trusted: []string{"127.0.0.1"}})
	a := h2Refusal(t, rig)
	status := ""
	for _, f := range a.fields {
		if f.Name == ":status" {
			status = f.Value
		}
		if strings.EqualFold(f.Name, "connection") {
			t.Errorf("the answer carries a connection field %q", f.Value)
		}
	}
	if status != "403" {
		t.Errorf(":status %q, want 403", status)
	}
	if !a.goAway || !a.closed {
		t.Errorf("GOAWAY %v, stream closed %v; want both", a.goAway, a.closed)
	}
	if m := rig.metric(t); m.Refusal != "auth_https_required" {
		t.Errorf("metric refusal %q, want auth_https_required", m.Refusal)
	}
	if n := rig.reached.Load(); n != 0 {
		t.Errorf("%d requests reached the body-reading route", n)
	}
}
