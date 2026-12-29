package webpush

import (
	"crypto/ecdh"
	"encoding/base64"
	"net/url"
	"strings"
	"time"

	"github.com/cplieger/go/core/urlform"
)

const maxEndpoint = 1024

// target is a subscription that passed checks 1 to 3.
type target struct {
	ua          *ecdh.PublicKey
	host        string
	auth        []byte
	declarative bool
}

func checkSubscription(sub Subscription) (target, *Error) {
	host, ok := endpointHost(sub.Endpoint)
	if !ok {
		return target{}, refusal("", ReasonEndpoint)
	}
	declarative, ok := lookupHost(host)
	if !ok {
		return target{}, refusal("", ReasonHost)
	}
	p, err := decodeKey(sub.P256dh)
	if err != nil || len(p) != 65 {
		return target{}, refusal(host, ReasonKey)
	}
	ua, err := ecdh.P256().NewPublicKey(p)
	if err != nil {
		return target{}, refusal(host, ReasonKey)
	}
	auth, err := decodeKey(sub.Auth)
	if err != nil || len(auth) != 16 {
		return target{}, refusal(host, ReasonKey)
	}
	return target{ua: ua, host: host, auth: auth, declarative: declarative}, nil
}

// endpointHost runs check 1 and returns the lowered push host.
func endpointHost(raw string) (string, bool) {
	if len(raw) > maxEndpoint || strings.Contains(raw, "#") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Scheme != "https" || u.User != nil {
		return "", false
	}
	// Host carries any port and a bare trailing colon; the browser's URL
	// serializer drops the default port, so either was built by hand.
	if u.Host != u.Hostname() {
		return "", false
	}
	return asciiHost(u.Hostname())
}

// asciiHost checks the host form before lowering it, ASCII only: a
// non-ASCII rune can lower to an ASCII one (U+212A to k) and then dial as
// a list host. An A-label is refused because RFC 8292's aud would need
// RFC 6454's Unicode serialization of the origin.
func asciiHost(h string) (string, bool) {
	for label := range strings.SplitSeq(h, ".") {
		if label == "" || !isLDH(label) || len(label) >= 4 && strings.EqualFold(label[:4], "xn--") {
			return "", false
		}
	}
	return urlform.FoldHostASCII(h), true
}

func isLDH(s string) bool {
	for i := range len(s) {
		if !isAlnum(s[i]) && s[i] != '-' {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// decodeKey reads base64url with or without padding, as browsers differ.
func decodeKey(s string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return base64.URLEncoding.DecodeString(s)
	}
	return b, nil
}

func checkMessage(host string, m Message) *Error {
	if len(m.Payload) > MaxPayload {
		return refusal(host, ReasonPayload)
	}
	if m.TTL < time.Second {
		return refusal(host, ReasonTTL)
	}
	switch m.Urgency {
	case "", UrgencyVeryLow, UrgencyLow, UrgencyNormal, UrgencyHigh:
	default:
		return refusal(host, ReasonUrgency)
	}
	if !validTopic(m.Topic) {
		return refusal(host, ReasonTopic)
	}
	return nil
}

// validTopic is RFC 8030 section 5.4: at most 32 characters of the URL and
// filename safe base64 alphabet.
func validTopic(t string) bool {
	if len(t) > 32 {
		return false
	}
	for i := range len(t) {
		if !isAlnum(t[i]) && t[i] != '-' && t[i] != '_' {
			return false
		}
	}
	return true
}
