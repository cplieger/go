package webpush_test

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/webpush"
	"github.com/cplieger/go/outbound/webpush/pushtest"
)

func proxiedSender(t *testing.T, srv *pushtest.Server, p *pushtest.Proxy) *webpush.Sender {
	t.Helper()
	return proxySender(t, srv, func(*http.Request) (*url.URL, error) { return p.URL(), nil })
}

func proxySender(t *testing.T, srv *pushtest.Server, proxy func(*http.Request) (*url.URL, error)) *webpush.Sender {
	t.Helper()
	return pushtest.NewSender(t, srv, webpush.Config{Key: p256Key(t), Contact: contact, Proxy: proxy})
}

// TestSendThroughProxyNamesHost checks the tunnel names the push host, for
// an exact entry and a label-suffix one.
func TestSendThroughProxyNamesHost(t *testing.T) {
	for _, endpoint := range []string{
		"https://fcm.googleapis.com/fcm/send/pushtest",
		"https://wns2-db5p.notify.windows.com/w/?token=pushtest",
	} {
		srv := pushtest.NewServer(t)
		p := pushtest.NewProxy(t, srv)
		sub := pushtest.Subscription(srv)
		sub.Endpoint = endpoint
		res, err := proxiedSender(t, srv, p).Send(t.Context(), sub, message)
		if err != nil || res.Outcome != webpush.Accepted {
			t.Fatalf("Send to %s = %+v, %v; want Accepted", endpoint, res, err)
		}
		host, _ := url.Parse(endpoint)
		want := "CONNECT " + host.Hostname() + ":443"
		if got := p.Connects(); len(got) != 1 || got[0] != want {
			t.Errorf("proxy saw %q, want [%q]", got, want)
		}
	}
}

func TestSendWithoutProxyDialsDirect(t *testing.T) {
	srv := pushtest.NewServer(t)
	p := pushtest.NewProxy(t, srv)
	if _, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message); err != nil {
		t.Fatal(err)
	}
	if n := p.Conns(); n != 0 {
		t.Errorf("proxy accepted %d connections, want 0", n)
	}
}

// TestSendIgnoresProxyEnvironment re-runs itself in a child process:
// net/http reads the proxy variables once per process, so only a fresh
// one proves they are never read.
func TestSendIgnoresProxyEnvironment(t *testing.T) {
	if os.Getenv("WEBPUSH_PROXYENV_CHILD") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSendIgnoresProxyEnvironment$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), "WEBPUSH_PROXYENV_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestSendIgnoresProxyEnvironment") {
			t.Fatalf("child: %v\n%s", err, out)
		}
		return
	}
	srv := pushtest.NewServer(t)
	p := pushtest.NewProxy(t, srv)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "ALL_PROXY"} {
		t.Setenv(k, p.URL().String())
	}
	t.Setenv("NO_PROXY", "")
	if _, err := newSender(t, srv).Send(t.Context(), pushtest.Subscription(srv), message); err != nil {
		t.Fatal(err)
	}
	if n := p.Conns(); n != 0 {
		t.Errorf("proxy accepted %d connections, want 0", n)
	}
}

// TestSendProxySettingRefused covers four of the five setting reasons; the
// fifth, a fixed host the address check refuses, cannot come from a
// caller, since the host list is a constant (TestCauseName covers it).
func TestSendProxySettingRefused(t *testing.T) {
	srv := pushtest.NewServer(t)
	p := pushtest.NewProxy(t, srv)
	at := func(u *url.URL) func(*http.Request) (*url.URL, error) {
		return func(*http.Request) (*url.URL, error) { return u, nil }
	}
	tests := []struct {
		proxy  func(*http.Request) (*url.URL, error)
		name   string
		cause  string
		status int
	}{
		{name: "func fails", cause: "func_failed", proxy: func(*http.Request) (*url.URL, error) { return nil, errors.New("no proxy") }},
		{name: "ftp scheme", cause: "scheme_refused", proxy: at(&url.URL{Scheme: "ftp", Host: p.URL().Host})},
		{name: "URL with a path", cause: "invalid_url", proxy: at(&url.URL{Scheme: "http", Host: p.URL().Host, Path: "/x"})},
		{name: "407", cause: "auth_required", status: http.StatusProxyAuthRequired, proxy: at(p.URL())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p.SetStatus(tt.status)
			_, err := proxySender(t, srv, tt.proxy).Send(t.Context(), pushtest.Subscription(srv), message)
			if e := sendError(t, err); e.Reason != webpush.ReasonProxy || e.Cause() != tt.cause {
				t.Errorf("Error = %v, want proxy: %s", err, tt.cause)
			}
		})
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("server received %d requests, want 0", n)
	}
}

// TestSendClassesDistinct gets an answer, a transport failure and a proxy
// setting failure, and each of the seven refusals: each has its own class,
// and only the two failures carry a cause.
func TestSendClassesDistinct(t *testing.T) {
	srv := pushtest.NewServer(t)
	s := newSender(t, srv)
	good := pushtest.Subscription(srv)
	with := func(f func(*webpush.Subscription)) webpush.Subscription {
		sub := good
		f(&sub)
		return sub
	}
	tests := []struct {
		send func() (webpush.Result, error)
		want string
	}{
		{want: "answer", send: func() (webpush.Result, error) { return s.Send(t.Context(), good, message) }},
		{want: string(webpush.ReasonTransport), send: func() (webpush.Result, error) {
			srv.SetMode(pushtest.ModeCloseBeforeAnswer)
			defer srv.SetMode(pushtest.ModeAnswer)
			return s.Send(t.Context(), good, message)
		}},
		{want: string(webpush.ReasonProxy), send: func() (webpush.Result, error) {
			fails := func(*http.Request) (*url.URL, error) { return nil, errors.New("no proxy") }
			return proxySender(t, srv, fails).Send(t.Context(), good, message)
		}},
		{want: string(webpush.ReasonEndpoint), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), with(func(x *webpush.Subscription) { x.Endpoint = "http://fcm.googleapis.com/x" }), message)
		}},
		{want: string(webpush.ReasonHost), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), with(func(x *webpush.Subscription) { x.Endpoint = "https://example.com/x" }), message)
		}},
		{want: string(webpush.ReasonKey), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), with(func(x *webpush.Subscription) { x.Auth = "" }), message)
		}},
		{want: string(webpush.ReasonPayload), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), good, webpush.Message{Payload: make([]byte, webpush.MaxPayload+1), TTL: time.Minute})
		}},
		{want: string(webpush.ReasonTTL), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), good, webpush.Message{})
		}},
		{want: string(webpush.ReasonTopic), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), good, webpush.Message{TTL: time.Minute, Topic: "a+b"})
		}},
		{want: string(webpush.ReasonUrgency), send: func() (webpush.Result, error) {
			return s.Send(t.Context(), good, webpush.Message{TTL: time.Minute, Urgency: "urgent"})
		}},
	}
	for _, tt := range tests {
		res, err := tt.send()
		got, cause := "answer", ""
		if err != nil {
			e := sendError(t, err)
			got, cause = string(e.Reason), e.Cause()
		} else if res.Outcome != webpush.Accepted {
			t.Errorf("answer = %+v, want Accepted", res)
		}
		if got != tt.want {
			t.Errorf("class %q, want %q", got, tt.want)
		}
		failure := got == string(webpush.ReasonTransport) || got == string(webpush.ReasonProxy)
		if failure != (cause != "") {
			t.Errorf("%s: Cause() = %q", got, cause)
		}
	}
}
