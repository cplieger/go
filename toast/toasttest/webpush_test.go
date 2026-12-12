package toasttest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
	"github.com/cplieger/go/webpush"
	"github.com/cplieger/go/webpush/pushtest"
)

// fixtureContact is the Harness's Config.Push.Contact.
const fixtureContact = "https://example.com/fixture"

// withPushService makes the Harness send through real webpush Senders to
// srv, pushtest's push service, in place of its FakeSender.
func withPushService(t *testing.T, srv *pushtest.Server) HarnessOption {
	t.Helper()
	return func(o *harnessOptions) {
		o.newSender = func(cfg webpush.Config) (testhook.Sender, error) { return pushtest.NewSender(t, srv, cfg), nil }
	}
}

func vapidKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return k
}

// webpushFailure answers the error a real webpush Send answers for reason,
// so a FakeSender script carries webpush's own *webpush.Error: a hang-up
// for ReasonTransport (cause reset), a failing proxy function for
// ReasonProxy, and for every refusal a subscription or a message Send
// refuses before it sends.
func webpushFailure(t *testing.T, reason webpush.Reason) error {
	t.Helper()
	if reason == webpush.ReasonProxy {
		return proxyFailure(t, proxyFailing)
	}
	srv := pushtest.NewServer(t)
	sub := pushtest.Subscription(srv)
	msg := webpush.Message{Payload: []byte("{}"), TTL: time.Minute}
	switch reason {
	case webpush.ReasonTransport:
		srv.SetMode(pushtest.ModeCloseBeforeAnswer)
	case webpush.ReasonEndpoint:
		sub.Endpoint = strings.Replace(sub.Endpoint, "https:", "http:", 1)
	case webpush.ReasonHost:
		sub.Endpoint = "https://push.example.com/send/1"
	case webpush.ReasonKey:
		sub.Auth = "AAAA"
	case webpush.ReasonPayload:
		msg.Payload = make([]byte, webpush.MaxPayload+1)
	case webpush.ReasonTTL:
		msg.TTL = 0
	case webpush.ReasonTopic:
		msg.Topic = "not base64url!"
	case webpush.ReasonUrgency:
		msg.Urgency = "urgent"
	}
	sender := pushtest.NewSender(t, srv, webpush.Config{Key: vapidKey(t), Contact: fixtureContact})
	return wantReason(t, reason, sender, sub, msg)
}

// proxyFailure answers the error a real webpush Send answers through proxy.
func proxyFailure(t *testing.T, proxy func(*http.Request) (*url.URL, error)) error {
	t.Helper()
	srv := pushtest.NewServer(t)
	sender := pushtest.NewSender(t, srv, webpush.Config{Key: vapidKey(t), Contact: fixtureContact, Proxy: proxy})
	return wantReason(t, webpush.ReasonProxy, sender, pushtest.Subscription(srv), webpush.Message{Payload: []byte("{}"), TTL: time.Minute})
}

func wantReason(t *testing.T, reason webpush.Reason, sender *webpush.Sender, sub webpush.Subscription, msg webpush.Message) error {
	t.Helper()
	_, err := sender.Send(t.Context(), sub, msg)
	if perr, ok := errors.AsType[*webpush.Error](err); !ok || perr.Reason != reason {
		t.Fatalf("Send = %v, want a %s error", err, reason)
	}
	return err
}

func proxyFailing(*http.Request) (*url.URL, error) { return nil, errors.New("no proxy") }

// proxyAt answers a proxy function naming a proxy URL of scheme.
func proxyAt(scheme string) func(*http.Request) (*url.URL, error) {
	return func(*http.Request) (*url.URL, error) { return &url.URL{Scheme: scheme, Host: "127.0.0.1:1"}, nil }
}

// newWebpushRig is newPushRig over pushtest's push service: alice's one
// device is srv's subscription, past the start's hold.
func newWebpushRig(t *testing.T, srv *pushtest.Server) (*rig, toast.Created) {
	t.Helper()
	r := newGrantRig(t, withPushService(t, srv))
	r.everything(alice)
	sub := pushtest.Subscription(srv)
	c := r.subscribe(testdata.Session(alice), subscribeReq(toast.Subscription{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth}))
	r.h.Advance(time.Minute)
	return r, c
}

// TestWebpushEndToEnd sends through webpush to pushtest, which decrypts
// each message as a browser would and verifies its VAPID JWT.
func TestWebpushEndToEnd(t *testing.T) {
	t.Run("a push arrives decrypted, signed with the key Key answers, with toast's headers", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		r, _ := newWebpushRig(t, srv)
		r.raise(itemFailed("item:1"))
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryAccepted {
			t.Fatalf("deliveries = %+v, want one accepted", ds)
		}
		reqs := srv.Requests()
		if len(reqs) != 1 {
			t.Fatalf("the push service received %d messages, want 1", len(reqs))
		}
		req := reqs[0]
		if req.Err != nil {
			t.Fatalf("the message did not decrypt or verify: %v", req.Err)
		}
		var payload map[string]any
		if err := json.Unmarshal(req.Payload, &payload); err != nil {
			t.Fatalf("payload %q: %v", req.Payload, err)
		}
		if n := notification(t, Push{Payload: payload}); n["title"] == nil {
			t.Errorf("notification = %v, want a title", n)
		}
		if req.Claims.Sub != fixtureContact || req.Claims.Aud != "https://fcm.googleapis.com" {
			t.Errorf("claims = %+v, want sub %s and the push host's origin", req.Claims, fixtureContact)
		}
		key, err := r.svc.Key(t.Context())
		if err != nil {
			t.Fatalf("Key: %v", err)
		}
		if auth := req.Header.Get("Authorization"); !strings.HasSuffix(auth, ", k="+key.PublicKey) {
			t.Errorf("Authorization %q is not signed with Key's %s", auth, key.PublicKey)
		}
		if ttl, err := strconv.Atoi(req.Header.Get("TTL")); err != nil || ttl < 1 {
			t.Errorf("TTL header %q, want whole seconds of at least 1", req.Header.Get("TTL"))
		}
		if topic := req.Header.Get("Topic"); len(topic) != 32 {
			t.Errorf("Topic header %q, want 32 base64url characters", topic)
		}
		if req.Header.Get("Urgency") == "" {
			t.Error("no Urgency header")
		}
	})
	t.Run("a 410 deletes the subscription", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		r, c := newWebpushRig(t, srv)
		srv.SetAnswer(pushtest.Answer{Status: http.StatusGone})
		r.raise(itemFailed("item:1"))
		if _, found := r.subscription(c.ID); found {
			t.Error("the subscription is kept")
		}
	})
	t.Run("a 429's Retry-After schedules the retry", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		r, _ := newWebpushRig(t, srv)
		srv.SetAnswer(pushtest.Answer{Status: http.StatusTooManyRequests, RetryAfter: "30"})
		r.raise(itemFailed("item:1"))
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryPending || !ds[0].NextAt.Equal(r.clock.Now().Add(30*time.Second)) {
			t.Errorf("deliveries = %+v, want pending for the Retry-After", ds)
		}
	})
	t.Run("a hang-up retries after 2 s and logs the cause", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		r, _ := newWebpushRig(t, srv)
		srv.SetMode(pushtest.ModeCloseBeforeAnswer)
		r.raise(itemFailed("item:1"))
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryPending || !ds[0].NextAt.Equal(r.clock.Now().Add(2*time.Second)) {
			t.Errorf("deliveries = %+v, want pending for 2 s", ds)
		}
		if lines := r.log.named("toast.delivery.attempt"); len(lines) != 1 || lines[0].attrs["cause"] != "reset" {
			t.Errorf("attempt lines = %+v, want one with cause reset", lines)
		}
	})
}
