// Package pushtest is a push service for tests of code that sends with
// webpush. Its server decrypts each message as the browser would, verifies
// the VAPID JWT, records what it received and answers as the test sets.
// A Sender reaches it only when built by NewSender.
package pushtest

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cplieger/go/outbound/webpush"
	"github.com/cplieger/go/outbound/webpush/internal/testhook"
)

// Marker is the text the failure modes put in the peer bytes they send.
// A test also puts it in an endpoint and checks no error rendering holds it.
const Marker = "pushtest-marker-7f3a"

const alpnH2, alpnHTTP1 = "h2", "http/1.1"

// certHosts are the push hosts the server's certificate names.
var certHosts = []string{"fcm.googleapis.com", "wns2-db5p.notify.windows.com", "web.push.apple.com"}

// Server is a TLS push service on loopback. Its certificate names
// fcm.googleapis.com, wns2-db5p.notify.windows.com and web.push.apple.com,
// signed by a CA generated for this server.
type Server struct {
	ts    *httptest.Server
	ln    *listener
	ua    *ecdh.PrivateKey
	roots *x509.CertPool
	certs certs
	done  chan struct{}
	reqs  []Request
	auth  []byte
	ans   Answer
	mode  Mode
	mu    sync.Mutex
}

// Answer is what the server answers a message it decrypted and verified.
type Answer struct {
	Location   string // sent as Location when set
	RetryAfter string // sent as Retry-After when set
	Status     int    // 201 when zero
}

// Mode picks how the server treats the next connection or request.
type Mode int

// The modes. Each failure mode applies to every connection accepted while
// it is set.
const (
	// ModeAnswer decrypts, verifies and answers with the set Answer.
	ModeAnswer Mode = iota
	// ModeNeverAnswer reads the request and never answers.
	ModeNeverAnswer
	// ModeCloseBeforeAnswer reads the request and closes the connection.
	ModeCloseBeforeAnswer
	// ModeCloseMidAnswer writes the status line and one header line, then
	// closes before the header ends.
	ModeCloseMidAnswer
	// ModeMalformedStatus answers with Marker as the status code.
	ModeMalformedStatus
	// ModeControlByteLocation answers 302 with a Location holding Marker
	// and a control byte.
	ModeControlByteLocation
	// ModeGoAway answers over HTTP/2 with a GOAWAY frame whose debug data
	// is Marker, then closes.
	ModeGoAway
	// ModeBytesAfterAnswer answers 202 without Connection: close, then
	// writes Marker on the connection.
	ModeBytesAfterAnswer
	// ModeStallHandshake accepts the connection and never reads from it.
	ModeStallHandshake
	// ModeWrongName serves a certificate, from the same CA, for a name
	// that is not a push host.
	ModeWrongName
)

// Request is one message the server received in ModeAnswer or
// ModeNeverAnswer.
type Request struct {
	Header http.Header
	// Err is why the body did not decrypt or the JWT did not verify; in
	// ModeAnswer the server answered 400.
	Err       error
	Claims    Claims
	Host      string
	URI       string
	Payload   []byte
	PaddedLen int
}

// Claims are a VAPID JWT's claims.
type Claims struct {
	Aud string `json:"aud"`
	Sub string `json:"sub"`
	Exp int64  `json:"exp"`
}

// NewServer starts a Server, closed when the test ends.
func NewServer(t testing.TB) *Server {
	t.Helper()
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c, err := newCerts()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{ua: ua, roots: c.roots, certs: c, auth: make([]byte, 16), done: make(chan struct{})}
	rand.Read(s.auth)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(s.serveHTTP))
	ts.EnableHTTP2 = true
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{c.leaf}, NextProtos: []string{alpnH2, alpnHTTP1}, MinVersion: tls.VersionTLS12}
	// The server's own handshake and h2 errors stay off the standard
	// logger, which a test reads for the client's lines.
	ts.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.ln = &listener{Listener: ts.Listener, srv: s, conns: make(map[*conn]struct{})}
	ts.Listener = s.ln
	ts.StartTLS()
	s.ts = ts
	t.Cleanup(s.close)
	return s
}

func (s *Server) close() {
	close(s.done)
	s.ts.CloseClientConnections()
	s.ts.Close()
	s.ln.closeAll()
}

// SetAnswer sets the answer to each later message.
func (s *Server) SetAnswer(a Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ans = a
}

// SetMode sets the mode for each later connection and request.
func (s *Server) SetMode(m Mode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = m
}

func (s *Server) currentMode() Mode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// Requests returns the messages received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, len(s.reqs))
	copy(out, s.reqs)
	for i := range out {
		out[i].Header = out[i].Header.Clone()
		out[i].Payload = append([]byte(nil), out[i].Payload...)
	}
	return out
}

// Accepted is the number of connections accepted so far.
func (s *Server) Accepted() int { return s.ln.accepted() }

// Open is the number of accepted connections not yet closed. The server
// closes one when it reads the client's close.
func (s *Server) Open() int { return s.ln.open() }

// Subscription returns a subscription for s on fcm.googleapis.com, with
// s's browser keys.
func Subscription(s *Server) webpush.Subscription {
	return webpush.Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/pushtest",
		P256dh:   base64.RawURLEncoding.EncodeToString(s.ua.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(s.auth),
	}
}

// NewSender returns a Sender built from cfg that trusts s's CA. With
// cfg.Proxy nil, its TLS dial to any push host connects to s after
// webpush's checks; with a proxy, nothing is rewritten and the proxy must
// forward to s, as NewProxy's does.
func NewSender(t testing.TB, s *Server, cfg webpush.Config) *webpush.Sender {
	t.Helper()
	h := testhook.Hooks{RootCAs: s.roots}
	if cfg.Proxy == nil {
		h.DialTLS = s.dialTLS
	}
	sender, err := testhook.NewSender(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	ws, ok := sender.(*webpush.Sender)
	if !ok {
		t.Fatalf("testhook.NewSender returned %T", sender)
	}
	return ws
}

func (s *Server) dialTLS(ctx context.Context, _, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", s.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	tc := tls.Client(c, &tls.Config{
		RootCAs: s.roots, ServerName: host, NextProtos: []string{alpnH2, alpnHTTP1}, MinVersion: tls.VersionTLS12,
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return tc, nil
}
