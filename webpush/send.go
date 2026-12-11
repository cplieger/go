package webpush

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/ssrf/v2"
)

const (
	// sendTimeout bounds one Send, the caller's earlier deadline aside.
	sendTimeout = 10 * time.Second
	// drainLimit is how much of an answer's body Send reads before the
	// close; the body is never kept.
	drainLimit = 4096
)

// Send posts one message. An error means no answer arrived or the
// message was refused before sending; any HTTP answer is a Result.
func (s *Sender) Send(ctx context.Context, sub Subscription, m Message) (Result, error) {
	t, rerr := checkSubscription(sub)
	if rerr != nil {
		return Result{}, rerr
	}
	if rerr := checkMessage(t.host, m); rerr != nil {
		return Result{}, rerr
	}
	ctx, cancel := context.WithTimeout(ctx, s.sendTimeout)
	defer cancel()
	req, err := s.request(ctx, sub.Endpoint, t, m)
	if err != nil {
		// Unreachable once New's GCM probe passed; a crypto fault names
		// unknown.
		return Result{}, failure(t.host, err)
	}
	// One RoundTrip, never an http.Client: a 3xx is an answer, with its
	// Location never parsed or followed.
	resp, err := s.transport.RoundTrip(req)
	if err != nil {
		return Result{}, failure(t.host, err)
	}
	_, _ = io.CopyN(io.Discard, resp.Body, drainLimit)
	_ = resp.Body.Close()
	return Result{
		Host:       t.host,
		Status:     resp.StatusCode,
		Outcome:    outcome(resp.StatusCode),
		RetryAfter: httpclient.ParseRetryAfterResponse(resp),
	}, nil
}

// request builds the encrypted, signed POST for t.
func (s *Sender) request(ctx context.Context, endpoint string, t target, m Message) (*http.Request, error) {
	body, err := s.seal(t, m.Payload)
	if err != nil {
		return nil, err
	}
	auth, err := s.authorization(t.host)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// Close: net/http logs, verbatim through the standard logger, bytes a
	// peer sends on an idle HTTP/1 connection (transport.go,
	// readLoopPeekFailLocked), so no connection is left idle.
	req.Close = true
	h := req.Header
	h.Set("Content-Encoding", "aes128gcm")
	h.Set("Content-Type", "application/octet-stream")
	h.Set("TTL", strconv.FormatInt(int64(m.TTL/time.Second), 10))
	if m.Urgency != "" {
		h.Set("Urgency", string(m.Urgency))
	}
	if m.Topic != "" {
		h.Set("Topic", m.Topic)
	}
	h.Set("Authorization", auth)
	return req, nil
}

func outcome(status int) Outcome {
	switch {
	case status >= 200 && status < 300:
		return Accepted
	case status == http.StatusNotFound, status == http.StatusGone:
		return Gone
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return Unauthorized
	case status == http.StatusRequestEntityTooLarge:
		return TooLarge
	case status == http.StatusTooManyRequests, status == http.StatusNotAcceptable:
		return Limited
	case status >= 500 && status < 600:
		return Unavailable
	}
	return Rejected
}

// failure is the Error for a send that got no answer, its cause named once.
func failure(host string, err error) *Error {
	r, name := causeName(err)
	return newError(host, r, err, name)
}

// causeName names err from a closed set: ssrf's proxy reason or refusal
// kind, then httpclient's cause, then "canceled". A proxy reason that only
// the operator's setting can fix is ReasonProxy.
func causeName(err error) (r Reason, name string) {
	if pe, ok := errors.AsType[*ssrf.ProxyError](err); ok {
		switch pe.Reason {
		case ssrf.ProxySchemeRefused, ssrf.ProxyInvalidURL, ssrf.ProxyFuncFailed,
			ssrf.ProxyAuthRequired, ssrf.ProxyFixedHostInvalid:
			return ReasonProxy, pe.Reason.String()
		}
		return ReasonTransport, pe.Reason.String()
	}
	if se, ok := errors.AsType[*ssrf.Error](err); ok {
		return ReasonTransport, se.Kind.String()
	}
	// RoundTrip returns a hang-up as a bare io.EOF, which CauseOf names
	// reset only inside a *url.Error.
	c := httpclient.CauseOf(&url.Error{Op: "Post", Err: err})
	if c == httpclient.CauseUnknown && errors.Is(err, context.Canceled) {
		return ReasonTransport, "canceled"
	}
	return ReasonTransport, c.String()
}
