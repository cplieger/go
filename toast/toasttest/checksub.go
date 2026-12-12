package toasttest

import (
	"crypto/ecdh"
	"encoding/base64"
	"net/url"
	"strings"

	"github.com/cplieger/go/toast/internal/push"
)

// maxEndpoint is the longest endpoint webpush accepts.
const maxEndpoint = 1024

// pushHosts is webpush's push-host list: an entry with a leading dot
// matches a host with at least one label before it, any other only itself.
var pushHosts = []struct {
	host        string
	declarative bool
}{
	{host: "fcm.googleapis.com"},
	{host: "push.services.mozilla.com"},
	{host: ".push.services.mozilla.com"},
	{host: ".notify.windows.com"},
	{host: ".push.apple.com", declarative: true},
}

// checkSubscription is the Harness's subscription check: webpush's checks
// of the endpoint's form, its push host and the keys, in that order, each
// answering webpush's reason.
func checkSubscription(sub push.Subscription) (push.Endpoint, error) {
	host, ok := endpointHost(sub.Endpoint)
	if !ok {
		return push.Endpoint{}, push.NewError("", push.ReasonEndpoint, "", nil)
	}
	declarative, listed := listedHost(host)
	if !listed {
		return push.Endpoint{}, push.NewError(host, push.ReasonHost, "", nil)
	}
	if !validKeys(sub.P256dh, sub.Auth) {
		return push.Endpoint{}, push.NewError(host, push.ReasonKey, "", nil)
	}
	return push.Endpoint{Host: host, Declarative: declarative}, nil
}

// endpointHost answers the lowered host of an absolute https endpoint of at
// most 1,024 bytes with no userinfo, fragment or port, whose host is ASCII
// labels with no A-label and no trailing dot.
func endpointHost(endpoint string) (string, bool) {
	if len(endpoint) > maxEndpoint {
		return "", false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.Contains(endpoint, "#") || u.Host != u.Hostname() {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	for l := range strings.SplitSeq(host, ".") {
		if l == "" || strings.HasPrefix(l, "xn--") || strings.Trim(l, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return "", false
		}
	}
	return host, true
}

func listedHost(host string) (declarative, listed bool) {
	for _, h := range pushHosts {
		if h.host == host || strings.HasPrefix(h.host, ".") && strings.HasSuffix(host, h.host) && len(host) > len(h.host) {
			return h.declarative, true
		}
	}
	return false, false
}

// validKeys reports a P-256 point and a 16-byte auth secret, each base64url
// with its padding optional.
func validKeys(p256dh, auth string) bool {
	point, ok := decodeKey(p256dh)
	if !ok || len(point) != 65 {
		return false
	}
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return false
	}
	secret, ok := decodeKey(auth)
	return ok && len(secret) == 16
}

func decodeKey(s string) ([]byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	return b, err == nil
}
