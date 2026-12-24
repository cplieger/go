package webpush_test

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/cplieger/go/outbound/webpush"
)

// browserKeys returns a valid p256dh and auth, unpadded base64url as
// Chrome sends them.
func browserKeys(t testing.TB) (p256dh, auth string) {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]byte, 16)
	_, _ = rand.Read(a)
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(a)
}

func TestCheckSubscriptionAdmits(t *testing.T) {
	p, a := browserKeys(t)
	pb, _ := base64.RawURLEncoding.DecodeString(p)
	ab, _ := base64.RawURLEncoding.DecodeString(a)
	padP, padA := base64.URLEncoding.EncodeToString(pb), base64.URLEncoding.EncodeToString(ab)
	long := "https://fcm.googleapis.com/fcm/send/"
	long += strings.Repeat("a", 1024-len(long))
	tests := []struct {
		name, endpoint, p256dh, auth, host string
		declarative                        bool
	}{
		{"fcm", "https://fcm.googleapis.com/fcm/send/abc:def", p, a, "fcm.googleapis.com", false},
		{"mozilla suffix", "https://updates.push.services.mozilla.com/wpush/v2/gAAAA", p, a, "updates.push.services.mozilla.com", false},
		{"mozilla apex", "https://push.services.mozilla.com/wpush/v1/gAAAA", p, a, "push.services.mozilla.com", false},
		{"wns with token query", "https://wns2-db5p.notify.windows.com/w/?token=AwYAAAB", p, a, "wns2-db5p.notify.windows.com", false},
		{"apple", "https://web.push.apple.com/QGuP", p, a, "web.push.apple.com", true},
		{"upper case host", "https://FCM.GoogleAPIs.com/fcm/send/abc", p, a, "fcm.googleapis.com", false},
		{"endpoint of 1024 bytes", long, p, a, "fcm.googleapis.com", false},
		{"padded keys", "https://fcm.googleapis.com/fcm/send/abc", padP, padA, "fcm.googleapis.com", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ep, err := webpush.CheckSubscription(webpush.Subscription{Endpoint: tt.endpoint, P256dh: tt.p256dh, Auth: tt.auth})
			if err != nil {
				t.Fatalf("CheckSubscription: %v", err)
			}
			if ep.Host != tt.host || ep.Declarative != tt.declarative {
				t.Errorf("Endpoint = %+v, want {Host:%s Declarative:%v}", ep, tt.host, tt.declarative)
			}
		})
	}
}

// refusalCase is a subscription one check refuses, with the Reason and
// Host the Error carries.
type refusalCase struct {
	name, endpoint, p256dh, auth string
	reason                       webpush.Reason
	host                         string
}

func subscriptionRefusals(t testing.TB) []refusalCase {
	t.Helper()
	p, a := browserKeys(t)
	pb, _ := base64.RawURLEncoding.DecodeString(p)
	enc := base64.RawURLEncoding.EncodeToString
	offCurve := append([]byte{4}, make([]byte, 64)...)
	offCurve[64] = 1
	const fcm = "https://fcm.googleapis.com/fcm/send/abc"
	long := fcm + "/" + strings.Repeat("a", 1024-len(fcm))
	return []refusalCase{
		{"empty port", "https://fcm.googleapis.com:/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"port 443", "https://fcm.googleapis.com:443/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"U+0130 lowers to i", "https://\u0130.push.apple.com/x", p, a, webpush.ReasonEndpoint, ""},
		{"Kelvin sign lowers to k", "https://\u212Aa.push.apple.com/x", p, a, webpush.ReasonEndpoint, ""},
		{"non-ASCII label", "https://web.push.\u00e4pple.com/x", p, a, webpush.ReasonEndpoint, ""},
		{"upper-case A-label", "https://XN--2xa.push.apple.com/x", p, a, webpush.ReasonEndpoint, ""},
		{"lower-case A-label", "https://xn--2xa.push.apple.com/x", p, a, webpush.ReasonEndpoint, ""},
		{"over 1024 bytes", long, p, a, webpush.ReasonEndpoint, ""},
		{"http", "http://fcm.googleapis.com/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"userinfo", "https://user@fcm.googleapis.com/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"fragment", "https://fcm.googleapis.com/fcm/send/abc#x", p, a, webpush.ReasonEndpoint, ""},
		{"empty fragment", "https://fcm.googleapis.com/fcm/send/abc#", p, a, webpush.ReasonEndpoint, ""},
		{"relative", "/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"empty", "", p, a, webpush.ReasonEndpoint, ""},
		{"opaque", "https:fcm.googleapis.com", p, a, webpush.ReasonEndpoint, ""},
		{"unparsable", "https://fcm.googleapis.com/%zz", p, a, webpush.ReasonEndpoint, ""},
		{"trailing dot", "https://fcm.googleapis.com./fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"empty label", "https://fcm..googleapis.com/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"underscore", "https://fcm_x.googleapis.com/fcm/send/abc", p, a, webpush.ReasonEndpoint, ""},
		{"IPv6 literal", "https://[::1]/x", p, a, webpush.ReasonEndpoint, ""},
		{"bare notify.windows.com", "https://notify.windows.com/w/?token=x", p, a, webpush.ReasonHost, ""},
		{"bare push.apple.com", "https://push.apple.com/x", p, a, webpush.ReasonHost, ""},
		{"glued evilnotify.windows.com", "https://evilnotify.windows.com/w/?token=x", p, a, webpush.ReasonHost, ""},
		{"glued notpush.services.mozilla.com", "https://notpush.services.mozilla.com/wpush/v1/x", p, a, webpush.ReasonHost, ""},
		{"jmt17.google.com", "https://jmt17.google.com/fcm/send/abc", p, a, webpush.ReasonHost, ""},
		{"mozaws staging", "https://updates-autopush.stage.mozaws.net/wpush/v1/x", p, a, webpush.ReasonHost, ""},
		{"IPv4 literal", "https://1.2.3.4/x", p, a, webpush.ReasonHost, ""},
		{"p256dh 64 bytes", fcm, enc(pb[:64]), a, webpush.ReasonKey, "fcm.googleapis.com"},
		{"p256dh compressed", fcm, enc(append([]byte{2 + pb[64]&1}, pb[1:33]...)), a, webpush.ReasonKey, "fcm.googleapis.com"},
		{"p256dh off the curve", fcm, enc(offCurve), a, webpush.ReasonKey, "fcm.googleapis.com"},
		{"p256dh not base64url", fcm, "+/" + p[2:], a, webpush.ReasonKey, "fcm.googleapis.com"},
		{"auth 15 bytes", fcm, p, enc(make([]byte, 15)), webpush.ReasonKey, "fcm.googleapis.com"},
		{"auth 17 bytes", fcm, p, enc(make([]byte, 17)), webpush.ReasonKey, "fcm.googleapis.com"},
		{"auth empty", fcm, p, "", webpush.ReasonKey, "fcm.googleapis.com"},
	}
}

func TestCheckSubscriptionRefuses(t *testing.T) {
	for _, tt := range subscriptionRefusals(t) {
		t.Run(tt.name, func(t *testing.T) {
			ep, err := webpush.CheckSubscription(webpush.Subscription{Endpoint: tt.endpoint, P256dh: tt.p256dh, Auth: tt.auth})
			we, ok := errors.AsType[*webpush.Error](err)
			if !ok {
				t.Fatalf("CheckSubscription = %+v, %v; want an *Error %s", ep, err, tt.reason)
			}
			if we.Reason != tt.reason || we.Host != tt.host {
				t.Errorf("Error{Reason:%s Host:%q}, want {Reason:%s Host:%q}", we.Reason, we.Host, tt.reason, tt.host)
			}
			if ep != (webpush.Endpoint{}) {
				t.Errorf("Endpoint = %+v on a refusal", ep)
			}
		})
	}
}
