package pushtest

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/webpush"
)

// RFC 8292 section 2.4's example, unwrapped.
const (
	rfcToken = "eyJ0eXAiOiJKV1QiLCJhbGciOiJFUzI1NiJ9.eyJhdWQiOiJodHRwczovL3B1c2guZXhhbXBsZS5uZXQiLCJleHAiOjE0NTM1MjM3NjgsInN1YiI6Im1haWx0bzpwdXNoQGV4YW1wbGUuY29tIn0.i3CYb7t4xfxCDquptFOepC9GAu_HLGkMlMuCGSK2rpiUfnK9ojFwDXb1JrErtmysazNjjvW2L9OkSSHzvoD1oA" // gitleaks:allow
	rfcKey   = "BA1Hxzyi1RUM1b5wjxsn7nGxAszw2u61m164i3MrAIxHF6YK5h4SDYic-dRuU_RCPCfA5aq9ojSwk5Y2EmClBPs"                                                                                                                                                     // gitleaks:allow
)

const contact = "mailto:push@example.com"

func TestVerifyVAPIDRFC8292(t *testing.T) {
	t.Run("published token", func(t *testing.T) {
		c, err := verifyVAPID("vapid t=" + rfcToken + ", k=" + rfcKey)
		if err != nil {
			t.Fatal(err)
		}
		want := Claims{Aud: "https://push.example.net", Exp: 1453523768, Sub: "mailto:push@example.com"}
		if c != want {
			t.Errorf("claims = %+v, want %+v", c, want)
		}
	})
	t.Run("one signature byte flipped", func(t *testing.T) {
		b := []byte(rfcToken)
		i := len(b) - 10
		b[i] ^= 'A' ^ 'B'
		if b[i] == rfcToken[i] {
			t.Fatal("byte not changed")
		}
		if _, err := verifyVAPID("vapid t=" + string(b) + ", k=" + rfcKey); err == nil {
			t.Error("a token with a changed signature verified")
		}
	})
	t.Run("expired", func(t *testing.T) {
		c, _ := verifyVAPID("vapid t=" + rfcToken + ", k=" + rfcKey)
		if err := checkClaims(c, "push.example.net", time.Now()); err == nil {
			t.Error("checkClaims accepted an exp in 2016")
		}
	})
}

func TestRoundTrip(t *testing.T) {
	srv := NewServer(t)
	s := NewSender(t, srv, webpush.Config{Key: newKey(t), Contact: contact})
	m := webpush.Message{Payload: []byte("hello"), TTL: 90 * time.Second, Urgency: webpush.UrgencyHigh, Topic: "news"}
	res, err := s.Send(t.Context(), Subscription(srv), m)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != http.StatusCreated || res.Outcome != webpush.Accepted || res.Host != "fcm.googleapis.com" {
		t.Errorf("Result = %+v, want 201 Accepted from fcm.googleapis.com", res)
	}
	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("server received %d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Err != nil {
		t.Fatalf("server could not read the message: %v", r.Err)
	}
	if string(r.Payload) != "hello" || r.PaddedLen != 1024 {
		t.Errorf("payload %q padded to %d, want hello padded to 1024", r.Payload, r.PaddedLen)
	}
	for k, v := range map[string]string{"Ttl": "90", "Urgency": "high", "Topic": "news", "Content-Encoding": "aes128gcm"} {
		if got := r.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if r.Claims.Aud != "https://fcm.googleapis.com" || r.Claims.Sub != contact {
		t.Errorf("claims = %+v", r.Claims)
	}
	if r.Host != "fcm.googleapis.com" || r.URI != "/fcm/send/pushtest" {
		t.Errorf("request reached %s%s, want fcm.googleapis.com/fcm/send/pushtest", r.Host, r.URI)
	}
}

// TestNewSenderIsNotTrusted sends with a Sender from webpush.New through a
// proxy that forwards to the server: the Sender does not trust the
// server's CA, so the message never arrives.
func TestNewSenderIsNotTrusted(t *testing.T) {
	srv := NewServer(t)
	p := NewProxy(t, srv)
	s, err := webpush.New(webpush.Config{
		Key: newKey(t), Contact: contact,
		Proxy: func(*http.Request) (*url.URL, error) { return p.URL(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err = s.Send(ctx, Subscription(srv), webpush.Message{TTL: time.Minute})
	e, ok := errors.AsType[*webpush.Error](err)
	if !ok || e.Reason != webpush.ReasonTransport || e.Cause() != "tls" {
		t.Errorf("Send error = %v, want transport: tls", err)
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("server received %d requests, want 0", n)
	}
	if got := p.Connects(); len(got) != 1 || got[0] != "CONNECT fcm.googleapis.com:443" {
		t.Errorf("proxy saw %q, want one CONNECT fcm.googleapis.com:443", got)
	}
}

func TestCheckClaimsFoldsHostASCIIOnly(t *testing.T) {
	now := time.Now()
	c := Claims{Aud: "https://kube.example", Exp: now.Add(time.Hour).Unix()}
	if err := checkClaims(c, "KUBE.example", now); err != nil {
		t.Errorf("checkClaims(host in another case) = %v, want nil", err)
	}
	if err := checkClaims(c, "\u212aube.example", now); err == nil {
		t.Error("checkClaims accepted an aud for kube.example from a host spelled with U+212A")
	}
}
