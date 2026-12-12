package toasttest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/toast/internal/push"
)

// Push is one push a FakeSender received.
type Push struct {
	At             time.Time      // the Harness clock's time at the send
	Payload        map[string]any // the decoded payload JSON
	SubscriptionID string         // the stored subscription the endpoint belongs to
	Endpoint       string
	Topic          string
	Urgency        string
	TTL            time.Duration
	size           int // the payload's length in bytes as Send received it
}

// FakeSender records each push and answers from a script. Its zero value
// answers 201 to every push; each Answer answers one push, in order,
// before the 201s resume.
type FakeSender struct {
	now     func() time.Time
	lookup  func(endpoint string) string
	answers []fakeAnswer
	sent    []Push
	keys    []string // the public keys of the senders built, one per key pair
	mu      sync.Mutex
}

type fakeAnswer struct {
	err        error
	status     int
	retryAfter time.Duration
}

// fail scripts the next unanswered push to answer err, as webpush answers
// a refusal or a failure with no answer.
func (f *FakeSender) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, fakeAnswer{err: err})
}

// Answer scripts the next unanswered push's HTTP status and Retry-After.
func (f *FakeSender) Answer(status int, retryAfter time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, fakeAnswer{status: status, retryAfter: retryAfter})
}

// Sent answers every push Send received so far, oldest first, those a
// scripted answer refused included.
func (f *FakeSender) Sent() []Push {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.sent)
	for i := range out {
		out[i].Payload = cloneJSON(out[i].Payload)
	}
	return out
}

// built answers the public keys of the senders built, oldest first.
func (f *FakeSender) built() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.keys)
}

// backend answers a push.Backend whose senders record into f, reading the
// time from now and each endpoint's subscription id from lookup, and whose
// subscription check is checkSubscription.
func (f *FakeSender) backend(now func() time.Time, lookup func(endpoint string) string) push.Backend {
	f.mu.Lock()
	f.now, f.lookup = now, lookup
	f.mu.Unlock()
	return push.Backend{New: f.build, CheckSubscription: checkSubscription}
}

func (f *FakeSender) build(cfg push.Config) (push.Sender, error) {
	if cfg.Key == nil {
		return nil, push.NewError("", push.ReasonKey, "", nil)
	}
	pub, err := cfg.Key.PublicKey.Bytes()
	if err != nil {
		return nil, push.NewError("", push.ReasonKey, "", err)
	}
	k := base64.RawURLEncoding.EncodeToString(pub)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, k)
	return &fakeKeyed{f: f, public: k}, nil
}

// fakeKeyed is one sender, over one key pair.
type fakeKeyed struct {
	f      *FakeSender
	public string
}

func (s *fakeKeyed) PublicKey() string { return s.public }

func (s *fakeKeyed) Send(_ context.Context, sub push.Subscription, m push.Message) (push.Result, error) {
	f := s.f
	f.mu.Lock()
	now, lookup := f.now, f.lookup
	a := fakeAnswer{status: http.StatusCreated}
	if len(f.answers) > 0 {
		a, f.answers = f.answers[0], f.answers[1:]
	}
	f.mu.Unlock()
	p := Push{Endpoint: sub.Endpoint, Topic: m.Topic, Urgency: string(m.Urgency), TTL: m.TTL, size: len(m.Payload)}
	if now != nil {
		p.At = now()
	}
	if lookup != nil {
		p.SubscriptionID = lookup(sub.Endpoint)
	}
	if err := json.Unmarshal(m.Payload, &p.Payload); err != nil {
		p.Payload = nil
	}
	f.mu.Lock()
	f.sent = append(f.sent, p)
	f.mu.Unlock()
	if a.err != nil {
		return push.Result{}, a.err
	}
	host := ""
	if u, err := url.Parse(sub.Endpoint); err == nil {
		host = u.Hostname()
	}
	return push.Result{Host: host, Status: a.status, Outcome: outcome(a.status), RetryAfter: a.retryAfter}, nil
}

// outcome classes a status as webpush does.
func outcome(status int) push.Outcome {
	switch {
	case status >= 200 && status < 300:
		return push.Accepted
	case status == http.StatusNotFound, status == http.StatusGone:
		return push.Gone
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return push.Unauthorized
	case status == http.StatusRequestEntityTooLarge:
		return push.TooLarge
	case status == http.StatusTooManyRequests, status == http.StatusNotAcceptable:
		return push.Limited
	case status >= 500 && status < 600:
		return push.Unavailable
	default:
		return push.Rejected
	}
}

// cloneJSON copies a decoded JSON value, so a caller of Sent cannot change
// what the FakeSender recorded.
func cloneJSON(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}
