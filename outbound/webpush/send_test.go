package webpush_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/webpush"
	"github.com/cplieger/go/outbound/webpush/pushtest"
)

const contact = "https://github.com/cplieger/go"

var message = webpush.Message{Payload: []byte("hello"), TTL: time.Minute}

func newSender(t *testing.T, srv *pushtest.Server) *webpush.Sender {
	t.Helper()
	return pushtest.NewSender(t, srv, webpush.Config{Key: p256Key(t), Contact: contact})
}

// sendError fails the test unless err is an *Error.
func sendError(t *testing.T, err error) *webpush.Error {
	t.Helper()
	e, ok := errors.AsType[*webpush.Error](err)
	if !ok {
		t.Fatalf("Send error = %v, want an *Error", err)
	}
	return e
}

// waitClosed polls until the server has seen every connection closed.
func waitClosed(t *testing.T, srv *pushtest.Server, limit time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(limit); srv.Open() != 0; {
		if time.Now().After(deadline) {
			t.Fatalf("%d connections still open after %v", srv.Open(), limit)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSendOutcome(t *testing.T) {
	srv := pushtest.NewServer(t)
	s := newSender(t, srv)
	tests := []struct {
		status int
		want   webpush.Outcome
	}{
		{200, webpush.Accepted},
		{201, webpush.Accepted},
		{202, webpush.Accepted},
		{204, webpush.Accepted},
		{404, webpush.Gone},
		{410, webpush.Gone},
		{401, webpush.Unauthorized},
		{403, webpush.Unauthorized},
		{413, webpush.TooLarge},
		{429, webpush.Limited},
		{406, webpush.Limited},
		{500, webpush.Unavailable},
		{502, webpush.Unavailable},
		{503, webpush.Unavailable},
		{599, webpush.Unavailable},
		{400, webpush.Rejected},
		{418, webpush.Rejected},
		{499, webpush.Rejected},
		{301, webpush.Rejected},
		{302, webpush.Rejected},
		{307, webpush.Rejected},
		{308, webpush.Rejected},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			a := pushtest.Answer{Status: tt.status}
			if tt.status >= 300 && tt.status < 400 {
				a.Location = "https://fcm.googleapis.com/fcm/send/elsewhere"
			}
			srv.SetAnswer(a)
			before := len(srv.Requests())
			res, err := s.Send(t.Context(), pushtest.Subscription(srv), message)
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			want := webpush.Result{Host: "fcm.googleapis.com", Status: tt.status, Outcome: tt.want}
			if res != want {
				t.Errorf("Result = %+v, want %+v", res, want)
			}
			if n := len(srv.Requests()) - before; n != 1 {
				t.Errorf("server received %d requests, want 1", n)
			}
		})
	}
}

func TestSendRetryAfter(t *testing.T) {
	srv := pushtest.NewServer(t)
	s := newSender(t, srv)
	send := func(t *testing.T, status int, retryAfter string) time.Duration {
		t.Helper()
		srv.SetAnswer(pushtest.Answer{Status: status, RetryAfter: retryAfter})
		res, err := s.Send(t.Context(), pushtest.Subscription(srv), message)
		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		return res.RetryAfter
	}
	t.Run("seconds over 60 returned whole", func(t *testing.T) {
		if got := send(t, http.StatusTooManyRequests, "120"); got != 120*time.Second {
			t.Errorf("RetryAfter = %v, want 2m0s", got)
		}
	})
	t.Run("date 120 s ahead", func(t *testing.T) {
		// An HTTP date has whole seconds: start in a second's first half so
		// the truncation costs at most 0.5 s.
		if ns := time.Now().Nanosecond(); ns > 5e8 {
			time.Sleep(time.Second - time.Duration(ns))
		}
		when := time.Now().Add(120 * time.Second).UTC().Format(http.TimeFormat)
		got := send(t, http.StatusServiceUnavailable, when)
		if got < 119*time.Second || got > 120*time.Second {
			t.Errorf("RetryAfter = %v, want 1m59s to 2m0s", got)
		}
	})
	t.Run("on a 2xx", func(t *testing.T) {
		if got := send(t, http.StatusCreated, "5"); got != 5*time.Second {
			t.Errorf("RetryAfter = %v, want 5s", got)
		}
	})
	t.Run("absent", func(t *testing.T) {
		if got := send(t, http.StatusServiceUnavailable, ""); got != 0 {
			t.Errorf("RetryAfter = %v, want 0", got)
		}
	})
}

func TestSendRedirect(t *testing.T) {
	t.Run("not followed", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		srv.SetAnswer(pushtest.Answer{Status: http.StatusFound, Location: "https://fcm.googleapis.com/fcm/send/elsewhere"})
		res, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message)
		if err != nil || res.Outcome != webpush.Rejected {
			t.Fatalf("Send = %+v, %v; want Rejected", res, err)
		}
		if n := len(srv.Requests()); n != 1 {
			t.Errorf("server received %d requests, want 1", n)
		}
	})
	t.Run("Location not a URL", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		srv.SetAnswer(pushtest.Answer{Status: http.StatusFound, Location: "https://%zz/"})
		res, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message)
		if err != nil || res.Outcome != webpush.Rejected || res.Status != http.StatusFound {
			t.Errorf("Send = %+v, %v; want 302 Rejected", res, err)
		}
	})
	t.Run("Location with a control byte", func(t *testing.T) {
		srv := pushtest.NewServer(t)
		srv.SetMode(pushtest.ModeControlByteLocation)
		_, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message)
		if e := sendError(t, err); e.Reason != webpush.ReasonTransport {
			t.Errorf("Reason = %s, want transport", e.Reason)
		}
	})
}

// TestSendRefusalsSendNothing runs every refusal through Send: none opens
// a connection.
func TestSendRefusalsSendNothing(t *testing.T) {
	srv := pushtest.NewServer(t)
	s := newSender(t, srv)
	for _, tt := range subscriptionRefusals(t) {
		t.Run(tt.name, func(t *testing.T) {
			sub := webpush.Subscription{Endpoint: tt.endpoint, P256dh: tt.p256dh, Auth: tt.auth}
			res, err := s.Send(t.Context(), sub, message)
			e := sendError(t, err)
			if e.Reason != tt.reason || e.Host != tt.host || res != (webpush.Result{}) {
				t.Errorf("Send = %+v, Error{Reason:%s Host:%q}; want {Reason:%s Host:%q}", res, e.Reason, e.Host, tt.reason, tt.host)
			}
		})
	}
	messages := []struct {
		name   string
		m      webpush.Message
		reason webpush.Reason
	}{
		{"payload 2560", webpush.Message{Payload: make([]byte, webpush.MaxPayload+1), TTL: time.Minute}, webpush.ReasonPayload},
		{"TTL 0", webpush.Message{}, webpush.ReasonTTL},
		{"TTL 999 ms", webpush.Message{TTL: 999 * time.Millisecond}, webpush.ReasonTTL},
		{"urgency urgent", webpush.Message{TTL: time.Minute, Urgency: "urgent"}, webpush.ReasonUrgency},
		{"topic 33", webpush.Message{TTL: time.Minute, Topic: strings.Repeat("a", 33)}, webpush.ReasonTopic},
		{"topic with +", webpush.Message{TTL: time.Minute, Topic: "a+b"}, webpush.ReasonTopic},
		{"topic with slash", webpush.Message{TTL: time.Minute, Topic: "a/b"}, webpush.ReasonTopic},
	}
	for _, tt := range messages {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.Send(t.Context(), pushtest.Subscription(srv), tt.m)
			e := sendError(t, err)
			if e.Reason != tt.reason || e.Host != "fcm.googleapis.com" {
				t.Errorf("Error{Reason:%s Host:%q}, want {Reason:%s Host:fcm.googleapis.com}", e.Reason, e.Host, tt.reason)
			}
		})
	}
	if n := srv.Accepted(); n != 0 {
		t.Errorf("server accepted %d connections, want 0", n)
	}
}

func TestSendOneAttempt(t *testing.T) {
	srv := pushtest.NewServer(t)
	srv.SetAnswer(pushtest.Answer{Status: http.StatusServiceUnavailable})
	res, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message)
	if err != nil || res.Outcome != webpush.Unavailable {
		t.Fatalf("Send = %+v, %v; want Unavailable", res, err)
	}
	if n, c := len(srv.Requests()), srv.Accepted(); n != 1 || c != 1 {
		t.Errorf("server received %d requests on %d connections, want 1 on 1", n, c)
	}
}

func TestSendHangUp(t *testing.T) {
	for _, m := range []pushtest.Mode{pushtest.ModeCloseBeforeAnswer, pushtest.ModeCloseMidAnswer} {
		srv := pushtest.NewServer(t)
		srv.SetMode(m)
		_, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message)
		if e := sendError(t, err); e.Reason != webpush.ReasonTransport || e.Cause() != "reset" {
			t.Errorf("mode %d: Error = %v, want transport: reset", m, err)
		}
	}
}

func TestSendCanceled(t *testing.T) {
	srv := pushtest.NewServer(t)
	srv.SetMode(pushtest.ModeNeverAnswer)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for len(srv.Requests()) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	_, err := newSender(t, srv).Send(ctx, pushtest.Subscription(srv), message)
	e := sendError(t, err)
	if e.Reason != webpush.ReasonTransport || e.Cause() != "canceled" || !errors.Is(err, context.Canceled) {
		t.Errorf("Error = %v, errors.Is(context.Canceled) = %v; want transport: canceled, true", err, errors.Is(err, context.Canceled))
	}
}

// TestSendLeavesNoIdleConnection answers without Connection: close (the
// server speaks HTTP/2): the connection still closes after the answer, and
// the next send opens a new one.
func TestSendLeavesNoIdleConnection(t *testing.T) {
	srv := pushtest.NewServer(t)
	s := newSender(t, srv)
	if _, err := s.Send(t.Context(), pushtest.Subscription(srv), message); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, srv, time.Second)
	if _, err := s.Send(t.Context(), pushtest.Subscription(srv), message); err != nil {
		t.Fatal(err)
	}
	if n := srv.Accepted(); n != 2 {
		t.Errorf("two sends opened %d connections, want 2", n)
	}
	if h := srv.Requests()[0].Header.Get("Connection"); h != "" {
		t.Errorf("request carried Connection: %q", h)
	}
}

// TestSendConcurrent shares one Sender's JWT cache across parallel sends to
// two audiences; -race checks the cache.
func TestSendConcurrent(t *testing.T) {
	srv := pushtest.NewServer(t)
	s := newSender(t, srv)
	fcm := pushtest.Subscription(srv)
	wns := fcm
	wns.Endpoint = "https://wns2-db5p.notify.windows.com/w/?token=pushtest"
	var wg sync.WaitGroup
	for i := range 32 {
		sub := fcm
		if i%2 == 1 {
			sub = wns
		}
		wg.Go(func() {
			if res, err := s.Send(t.Context(), sub, message); err != nil || res.Outcome != webpush.Accepted {
				t.Errorf("Send to %s = %+v, %v", sub.Endpoint, res, err)
			}
		})
	}
	wg.Wait()
	jwts := map[string]string{}
	for _, r := range srv.Requests() {
		if r.Err != nil {
			t.Errorf("server could not read a message: %v", r.Err)
		}
		jwts[r.Header.Get("Authorization")] = r.Claims.Aud
	}
	if len(jwts) != 2 {
		t.Errorf("server saw %d distinct JWTs, want 2 (one per audience): %v", len(jwts), jwts)
	}
}
