package webpush_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/outbound/webpush"
)

// onList is an independent copy of the push-host list's rule.
func onList(h string) bool {
	return h == "fcm.googleapis.com" || h == "push.services.mozilla.com" ||
		strings.HasSuffix(h, ".push.services.mozilla.com") || strings.HasSuffix(h, ".notify.windows.com") ||
		strings.HasSuffix(h, ".push.apple.com")
}

func FuzzCheckSubscription(f *testing.F) {
	p, a := browserKeys(f)
	pb, _ := base64.RawURLEncoding.DecodeString(p)
	for _, e := range []string{
		"https://fcm.googleapis.com/fcm/send/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/x?y=z",
		"https://wns2-db5p.notify.windows.com/w/?token=x",
		"https://web.push.apple.com/x",
		"https://FCM.googleapis.com:/x",
		"https://\u212Aa.push.apple.com/x",
		"https://xn--2xa.push.apple.com/x",
		"https://evilnotify.windows.com/x",
		"https://u@fcm.googleapis.com/x#f",
		"https://[::1]:443/x",
		"https:fcm.googleapis.com",
	} {
		f.Add(e, p, a)
	}
	f.Add("https://fcm.googleapis.com/x", base64.URLEncoding.EncodeToString(pb), a+"==")
	f.Add("https://fcm.googleapis.com/x", p[:20], a)
	f.Fuzz(func(t *testing.T, endpoint, p256dh, auth string) {
		ep, err := webpush.CheckSubscription(webpush.Subscription{Endpoint: endpoint, P256dh: p256dh, Auth: auth})
		if err != nil {
			return
		}
		req, rerr := http.NewRequest(http.MethodPost, endpoint, http.NoBody)
		if rerr != nil {
			t.Fatalf("accepted %q, but http.NewRequest fails: %v", endpoint, rerr)
		}
		if h := strings.ToLower(req.URL.Hostname()); h != ep.Host {
			t.Fatalf("accepted %q as host %q, but net/http reads %q", endpoint, ep.Host, h)
		}
		if !onList(ep.Host) {
			t.Fatalf("accepted %q, off the list", ep.Host)
		}
	})
}
