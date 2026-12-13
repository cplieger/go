package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// MaxPayload is the largest payload Send accepts: the top size class's
// 2,560 padded bytes less RFC 8291's one-byte padding delimiter.
const MaxPayload = 2559

// Config configures a Sender.
type Config struct {
	// Key is the VAPID signing key, ECDSA on P-256. Required.
	Key *ecdsa.PrivateKey
	// Proxy picks the outbound proxy per connection, the function
	// envx.Proxy(httpclient.ProxyFunc) returns. nil dials direct. It is
	// explicit only: webpush never reads the environment. An https proxy
	// is verified against the system roots.
	Proxy func(*http.Request) (*url.URL, error)
	// Contact is the JWT "sub": an https: or mailto: URL, one per app
	// (its repository's page). Required.
	Contact string
}

// Sender is safe for concurrent use. Its JWT cache is per audience.
type Sender struct {
	now         func() time.Time
	transport   *http.Transport
	key         *ecdsa.PrivateKey
	jwts        map[string]cachedJWT // by audience, under mu
	newKey      func() (*ecdh.PrivateKey, error)
	newSalt     func([]byte) error
	contact     string
	public      string
	sendTimeout time.Duration
	mu          sync.Mutex
}

var (
	errKeyNil     = errors.New("webpush: Config.Key is nil")
	errKeyCurve   = errors.New("webpush: Config.Key is not a P-256 key")
	errKeyInvalid = errors.New("webpush: Config.Key is not a valid P-256 key")
	errContact    = errors.New("webpush: Config.Contact is not an absolute https: or mailto: URL")
	errNoGCM      = errors.New("webpush: AES-GCM with a derived nonce is unavailable under GODEBUG fips140=only")
)

// New checks cfg and builds a Sender. It refuses a key not on P-256,
// a Contact that is not an absolute https: or mailto: URL, and a nil key.
// It also refuses when the process cannot run AES-GCM with RFC 8188's
// derived nonce, as under GODEBUG=fips140=only.
func New(cfg Config) (*Sender, error) {
	if cfg.Key == nil {
		return nil, errKeyNil
	}
	if cfg.Key.Curve != elliptic.P256() {
		return nil, errKeyCurve
	}
	k, err := cfg.Key.ECDH()
	if err != nil {
		return nil, errKeyInvalid
	}
	if !validContact(cfg.Contact) {
		return nil, errContact
	}
	if !gcmAvailable() {
		return nil, errNoGCM
	}
	return &Sender{
		now:         time.Now,
		transport:   buildTransport(cfg.Proxy),
		sendTimeout: sendTimeout,
		key:         cfg.Key,
		jwts:        make(map[string]cachedJWT),
		newKey:      generateKey,
		newSalt:     readSalt,
		contact:     cfg.Contact,
		public:      base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()),
	}, nil
}

func validContact(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != ""
	case "mailto":
		return u.Opaque != ""
	}
	return false
}

// PublicKey is the VAPID public key as the browser's
// applicationServerKey: base64url, no padding, uncompressed point.
func (s *Sender) PublicKey() string { return s.public }

// Subscription is PushSubscription.toJSON()'s three strings.
type Subscription struct {
	Endpoint string
	P256dh   string // base64url, a 65-byte uncompressed P-256 point
	Auth     string // base64url, 16 bytes
}

// CheckSubscription runs every check Send runs on sub, with no network
// call, and reports the endpoint's push host.
func CheckSubscription(sub Subscription) (Endpoint, error) {
	t, err := checkSubscription(sub)
	if err != nil {
		return Endpoint{}, err
	}
	return Endpoint{Host: t.host, Declarative: t.declarative}, nil
}

// Endpoint is the push host a subscription's endpoint names.
type Endpoint struct {
	Host        string // the push host, lower case
	Declarative bool   // the host takes the declarative envelope (Apple)
}

// Message is one push message.
type Message struct {
	Urgency Urgency       // zero sends no Urgency header (RFC 8030: normal)
	Topic   string        // optional; at most 32 base64url characters
	Payload []byte        // at most MaxPayload bytes, sent encrypted
	TTL     time.Duration // at least 1 s; sent in whole seconds, rounded down
}

// Urgency is RFC 8030 section 5.3's Urgency header value.
type Urgency string

// The four urgencies RFC 8030 section 5.3 defines.
const (
	UrgencyVeryLow Urgency = "very-low"
	UrgencyLow     Urgency = "low"
	UrgencyNormal  Urgency = "normal"
	UrgencyHigh    Urgency = "high"
)

// Result is the push service's answer to one Send.
type Result struct {
	Host       string        // the push host
	Status     int           // the HTTP status
	Outcome    Outcome       // the class below
	RetryAfter time.Duration // the stated wait, uncapped; 0 when absent
}

// Outcome classifies an answer's status.
type Outcome int

// The answer classes.
const (
	Accepted     Outcome = iota + 1 // 2xx
	Gone                            // 404, 410: the subscription is dead
	Unauthorized                    // 401, 403
	TooLarge                        // 413
	Limited                         // 429, and 406 (native WNS's throttle answer)
	Unavailable                     // 5xx
	Rejected                        // any other status, a 3xx included
)
