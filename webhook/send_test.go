package webhook

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
)

func sender() *Sender { return NewSender(Config{UserAgent: "test"}) }

// named allows srv, which is on this machine.
func named(srv *httptest.Server) Reach { return Reach{Servers: []string{srv.URL}} }

func TestSend_carriesTheRequest(t *testing.T) {
	sent := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent <- r.Method + " " + r.URL.String() + " " + r.Header.Get("Content-Type") + " " + r.Header.Get("User-Agent") + "\n" + string(b)
	}))
	defer srv.Close()
	x := get(t, "discord")
	v := set(values(x), "address", srv.URL+"/hook?thread_id=5&%77ait=false")
	r := sender().Send(t.Context(), x, v, nasty(), named(srv))
	if r.Outcome != Accepted || r.Err != nil || r.Status != 200 || r.Reason != "" {
		t.Fatalf("Send = %+v", r)
	}
	// The file's value replaces the one of the same name, the person's own stays.
	const want = "POST /hook?thread_id=5&wait=true application/json test\n{\"content\":"
	if got := <-sent; !strings.HasPrefix(got, want) {
		t.Errorf("sent %q, want it to begin with %q", got, want)
	}
}

func TestSend_answers(t *testing.T) {
	for _, c := range []struct {
		status  int
		outcome Outcome
		reason  SendReason
		unsure  bool
	}{
		{200, Accepted, "", false},
		{204, Accepted, "", false},
		{302, Never, ReasonRedirected, false},
		{400, Never, ReasonRejected, false},
		{413, Never, ReasonRejected, false},
		{424, Never, ReasonRejected, false},
		{401, Never, ReasonForbidden, false},
		{403, Never, ReasonForbidden, false},
		{404, Never, ReasonNotFound, false},
		{410, Never, ReasonNotFound, false},
		{408, Again, ReasonBusy, false},
		{425, Again, ReasonBusy, false},
		{429, Again, ReasonBusy, false},
		{500, Again, ReasonBusy, true},
		{503, Again, ReasonBusy, true},
	} {
		t.Run(http.StatusText(c.status), func(t *testing.T) {
			var tries atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				tries.Add(1)
				w.Header().Set("Location", "/elsewhere")
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(c.status)
			}))
			defer srv.Close()
			x := get(t, "home-assistant")
			r := sender().Send(t.Context(), x, set(values(x), "address", srv.URL+"/x"), nasty(), named(srv))
			if r.Outcome != c.outcome || r.Reason != c.reason || r.Unsure != c.unsure || r.Status != c.status {
				t.Errorf("Send = %+v, want %v %q unsure %v", r, c.outcome, c.reason, c.unsure)
			}
			if wait := r.After; (c.outcome == Again) != (wait == 7*time.Second) {
				t.Errorf("After = %v", wait)
			}
			if tries.Load() != 1 {
				t.Errorf("%d tries, want 1", tries.Load())
			}
		})
	}
}

// TestSend_redirect holds that no redirect is followed, and that one that leads
// nowhere is a redirect too.
func TestSend_redirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the redirect was followed")
	}))
	defer other.Close()
	for _, to := range []string{other.URL, "http://[broken", ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", to)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}))
		x := get(t, "home-assistant")
		r := sender().Send(t.Context(), x, set(values(x), "address", srv.URL+"/x"), nasty(), named(srv))
		if r.Outcome != Never || r.Reason != ReasonRedirected {
			t.Errorf("Location %q: Send = %+v, want never, redirected", to, r)
		}
		srv.Close()
	}
}

// TestSenderCheck_connectsToNothing holds that a check is no visit, and that a
// name nobody can look up now is no fault.
func TestSenderCheck_connectsToNothing(t *testing.T) {
	var visits atomic.Int32
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			visits.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	x := get(t, "home-assistant")
	for address, r := range map[string]Reach{srv.URL + "/x": named(srv), "http://" + nameOfTheProxy + "/x": {Home: true}} {
		if err := sender().Check(t.Context(), x, set(values(x), "address", address), r); err != nil {
			t.Errorf("%s: Check = %v, want nil", address, err)
		}
	}
	// Connections are taken in their order, so an earlier one is counted by now.
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if n := visits.Load(); n != 1 {
		t.Errorf("the server saw %d connections, want only the test's own", n)
	}
	if err := sender().Check(t.Context(), x, set(values(x), "address", "not one"), Reach{Home: true}); codeAt(err, "values.address") != errcode.FieldMalformed {
		t.Errorf("Check = %v, want malformed", err)
	}
}

type names map[string][]netip.Addr

func (n names) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := n[host]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Name: host, IsNotFound: true}
}

// TestSenderCheck_whereANameLeads holds that a name is judged by its address, unless
// a proxy gets the name.
func TestSenderCheck_whereANameLeads(t *testing.T) {
	x := get(t, "home-assistant")
	for name, c := range map[string]struct {
		address string
		reach   Reach
		proxied string
		refused bool
	}{
		"a public server without https":           {"http://push.example.com/x", Reach{Home: true}, "", true},
		"a public server with https":              {"https://push.example.com/x", Reach{Home: true}, "", false},
		"a server at home without https":          {"http://ha.example.com/x", Reach{Home: true}, "", false},
		"home behind a public name, not an admin": {"https://ha.example.com/x", Reach{}, "", true},
		"one address of two is public":            {"http://both.example.com/x", Reach{Home: true}, "", true},
		"a name the proxy gets":                   {"http://push.example.com/x", Reach{Home: true}, "http://127.0.0.1:1", false},
		"a name a proxy without a use would get":  {"http://push.example.com/x", Reach{Home: true}, "ftp://127.0.0.1:1", false},
		"a name, and no proxy for it":             {"http://push.example.com/x", Reach{Home: true}, "none", true},
		"a name, and the function fails":          {"http://push.example.com/x", Reach{Home: true}, "fails", false},
		"a name the proxy does not get":           {"https://ha.example.com/x", Reach{}, "http://127.0.0.1:1", true},
	} {
		s := sender()
		public, home := netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("192.168.1.9")
		s.names = names{"push.example.com": {public}, "ha.example.com": {home}, "both.example.com": {home, public}}
		if c.proxied != "" {
			s.cfg.Proxy = func(*http.Request) (*url.URL, error) {
				switch c.proxied {
				case "none":
					return nil, nil
				case "fails":
					return nil, http.ErrUseLastResponse
				}
				return url.Parse(c.proxied)
			}
		}
		err := s.Check(t.Context(), x, set(values(x), "address", c.address), c.reach)
		if got := codeAt(err, "values.address") == CodeNotAllowed; got != c.refused || !got && err != nil {
			t.Errorf("%s: Check = %v, refused %v, want %v", name, err, got, c.refused)
		}
	}
}

// TestNewSender_timeout holds the time that docs/results.md states and callers plan with.
func TestNewSender_timeout(t *testing.T) {
	for name, d := range map[string]time.Duration{"SendTimeout": SendTimeout, "a sender's": NewSender(Config{}).tryTime} {
		if d != 10*time.Second {
			t.Errorf("%s = %v, want 10s", name, d)
		}
	}
}

func TestSend_takesNoLongerThanATry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()
	s := sender()
	s.tryTime = 50 * time.Millisecond
	x := get(t, "home-assistant")
	r := s.Send(t.Context(), x, set(values(x), "address", srv.URL+"/x"), nasty(), named(srv))
	if r.Outcome != Again || r.Reason != ReasonUnreachable || !r.Unsure {
		t.Errorf("Send = %+v, want again, unreachable, unsure", r)
	}
}

func TestSend_unsureAfterACut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = c.Close()
		}
	}))
	defer srv.Close()
	x := get(t, "home-assistant")
	r := sender().Send(t.Context(), x, set(values(x), "address", srv.URL+"/x"), nasty(), named(srv))
	if r.Outcome != Again || r.Reason != ReasonUnreachable || !r.Unsure {
		t.Errorf("Send = %+v, want again, unreachable, unsure", r)
	}
}

func TestSend_nobodyThere(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	addr := c.LocalAddr().String() // held by the connection, and nothing listens there
	x := get(t, "home-assistant")
	r := sender().Send(t.Context(), x, set(values(x), "address", "http://"+addr+"/x"), nasty(), Reach{Servers: []string{"http://" + addr}})
	if r.Outcome != Again || r.Reason != ReasonUnreachable || r.Unsure {
		t.Errorf("Send = %+v, want again, unreachable, sure", r)
	}
}

func TestSend_canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server sees the client go only after the body
		cancel()
		<-r.Context().Done()
	}))
	defer srv.Close()
	x := get(t, "home-assistant")
	r := sender().Send(ctx, x, set(values(x), "address", srv.URL+"/x"), nasty(), named(srv))
	if r.Outcome != Again || r.Reason != ReasonCanceled || !r.Unsure {
		t.Errorf("Send = %+v, want again, canceled, unsure", r)
	}
}

func TestSend_certificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	x := get(t, "home-assistant")
	v := set(values(x), "address", srv.URL+"/x")
	r := sender().Send(t.Context(), x, v, nasty(), named(srv))
	if r.Outcome != Never || r.Reason != ReasonCertificate || r.Unsure {
		t.Errorf("unknown certificate: Send = %+v, want never, certificate", r)
	}
	s := sender()
	s.cfg.RootCAs = x509.NewCertPool()
	s.cfg.RootCAs.AddCert(srv.Certificate())
	if r := s.Send(t.Context(), x, v, nasty(), named(srv)); r.Outcome != Accepted {
		t.Errorf("known certificate: Send = %+v, want accepted", r)
	}
}

// TestSend_reach holds where a webhook gets to. Nothing listens at these
// addresses; what counts is that a refused one is never dialed.
func TestSend_reach(t *testing.T) {
	servers := []string{"http://10.0.0.9:8123/api/webhook/"}
	for _, c := range []struct {
		name, address string
		reach         Reach
		refused       bool
	}{
		{"this machine", "https://127.0.0.1/x", Reach{}, true},
		{"this machine, for an admin", "http://127.0.0.1/x", Reach{Home: true}, true},
		{"this machine by name", "https://localhost/x", Reach{Home: true}, true},
		{"the cloud's keys", "http://169.254.169.254/latest", Reach{Home: true}, true},
		{"the cloud's keys in IPv6 clothes", "http://[::ffff:169.254.169.254]/latest", Reach{Home: true}, true},
		{"the cloud's keys, named", "http://169.254.169.254/latest", Reach{Servers: []string{"http://169.254.169.254/"}}, true},
		{"the cloud's keys in IPv6 clothes, named", "http://[::ffff:169.254.169.254]/latest", Reach{Servers: []string{"http://[::ffff:169.254.169.254]/"}}, true},
		{"another cloud's keys, named", "http://[fd00:ec2::254]/latest", Reach{Servers: []string{"http://[fd00:ec2::254]/"}}, true},
		{"this machine in IPv6", "http://[::1]:1/x", Reach{Home: true}, true},
		{"this machine in IPv6, named", "http://[::1]:1/x", Reach{Servers: []string{"http://[::1]:1/"}}, false},
		{"this machine by another number", "http://127.0.0.2:1/x", Reach{Home: true}, true},
		{"this machine by another number, named", "http://127.0.0.2:1/x", Reach{Servers: []string{"http://127.0.0.2:1"}}, false},
		{"home", "https://10.0.0.9/x", Reach{}, true},
		{"home without https", "http://10.0.0.9/x", Reach{}, true},
		{"public without https, for an admin", "http://93.184.215.14/x", Reach{Home: true}, true},
		{"another cloud's keys", "http://[fd00:ec2::254]/latest", Reach{Home: true}, true},
		{"a third cloud's keys", "http://100.100.100.200/latest", Reach{Home: true}, true},
		{"public without https, not an admin", "http://93.184.215.14/x", Reach{}, true},
		{"beside the allowed port", "http://10.0.0.9:8124/api/webhook/x", Reach{Servers: servers}, true},
		{"beside the allowed path", "http://10.0.0.9:8123/api/services/x", Reach{Servers: servers}, true},
		{"beside the allowed name", "http://10.0.0.9:8123/api/webhookx", Reach{Servers: servers}, true},
		{"by another scheme", "https://10.0.0.9:8123/api/webhook/x", Reach{Servers: servers}, true},
		{"a slash turned and hidden", "http://10.0.0.9:8123/api/webhook/a%5cb", Reach{Servers: servers}, true},
		{"up with a parameter, escaped twice", "http://10.0.0.9:8123/api/webhook/..%253b/config", Reach{Servers: servers}, true},
		{"up, escaped twice", "http://10.0.0.9:8123/api/webhook/%252e%252e/config", Reach{Servers: servers}, true},
		{"out of the allowed path", "http://10.0.0.9:8123/api/webhook/a%2f..b", Reach{Servers: servers}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := get(t, "home-assistant")
			s, v := NewSender(Config{}), set(values(x), "address", c.address)
			r := s.Send(t.Context(), x, v, nasty(), c.reach)
			if got := r.Reason == ReasonNotAllowed && r.Outcome == Never; got != c.refused {
				t.Errorf("Send = %+v, refused %v, want %v", r, got, c.refused)
			}
			err := s.Check(t.Context(), x, v, c.reach)
			if got := codeAt(err, "values.address") == CodeNotAllowed; got != c.refused {
				t.Errorf("Check = %v, refused %v, want %v", err, got, c.refused)
			}
		})
	}
}

// TestSend_itself holds that this machine is reached only when it is named.
func TestSend_itself(t *testing.T) {
	own, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	x := get(t, "home-assistant")
	for _, a := range own {
		p, err := netip.ParsePrefix(a.String())
		if err != nil || !p.Addr().Is4() || p.Addr().IsLinkLocalUnicast() {
			continue
		}
		at := "http://" + p.Addr().String() + ":1/"
		for _, c := range []struct {
			reach Reach
			want  SendReason
		}{
			{Reach{Home: true}, ReasonNotAllowed},
			{Reach{Home: true, Servers: []string{"http://" + p.Addr().String() + ":2/"}}, ReasonNotAllowed},
			{Reach{Servers: []string{at}}, ReasonUnreachable},
		} {
			got := sender().Send(t.Context(), x, set(values(x), "address", at), nasty(), c.reach)
			if got.Reason != c.want {
				t.Errorf("%s with %+v: Send = %+v, want %s", at, c.reach, got, c.want)
			}
		}
	}
}

func TestSend_allowedServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	x := get(t, "home-assistant")
	for _, c := range []struct {
		path string
		want Outcome
	}{{"/api/webhook/abc", Accepted}, {"/api/webhook/", Accepted}, {"/api/webhook", Never}, {"/api/config", Never}} {
		v := set(values(x), "address", srv.URL+c.path)
		r := sender().Send(t.Context(), x, v, nasty(), Reach{Servers: []string{srv.URL + "/api/webhook/"}})
		if r.Outcome != c.want {
			t.Errorf("%s: Send = %+v, want %v", c.path, r, c.want)
		}
	}
}

// TestSend_errorsHoldNothing holds that no way of printing a result shows what
// a person typed or a service wrote.
func TestSend_errorsHoldNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "WROTE")
	}))
	defer srv.Close()
	x := get(t, "generic")
	keyed := set(values(x), partHeaders, "Authorization: Bearer {{my.key}}")
	for _, address := range []string{srv.URL + "/PATHSECRET?q=QSECRET", "http://127.0.0.1:1/PATHSECRET?q=QSECRET"} {
		r := sender().Send(t.Context(), x, set(keyed, "address", address), nasty(), Reach{Servers: []string{srv.URL, "http://127.0.0.1:1"}})
		if r.Err == nil {
			t.Fatalf("Send = %+v, want an error", r)
		}
		for _, s := range []string{r.Err.Error(), sprintAll(r)} {
			for _, secret := range []string{"PATHSECRET", "QSECRET", "KEY/1", "WROTE"} {
				if strings.Contains(s, secret) {
					t.Errorf("%q shows %q", s, secret)
				}
			}
		}
	}
}

func TestSend_zeroTemplate(t *testing.T) {
	r := NewSender(Config{}).Send(t.Context(), &Template{}, nil, nasty(), Reach{})
	if r.Outcome != Never || r.Reason != ReasonSetup {
		t.Errorf("Send = %+v, want never, setup", r)
	}
	var x Template
	if err := x.Check(nil, Reach{}); err == nil {
		t.Error("Check took a template that is none")
	}
	if _, err := x.Preview(nil, nasty()); err == nil {
		t.Error("Preview took a template that is none")
	}
	if y := x.Opened(); len(y.Fields()) > 0 || len(x.Shown(nil)) > 0 {
		t.Error("a template that is none has fields")
	}
}

func TestSend_throughAProxy(t *testing.T) {
	var asked atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSender(Config{Proxy: http.ProxyURL(u)})
	x := get(t, "home-assistant")
	r := s.Send(t.Context(), x, set(values(x), "address", "https://93.184.215.14/x"), nasty(), Reach{})
	if r.Outcome != Never || r.Reason != ReasonProxy {
		t.Errorf("a proxy that wants a key: Send = %+v, want never, proxy", r)
	}
	r = s.Send(t.Context(), x, set(values(x), "address", "https://10.0.0.9/x"), nasty(), Reach{})
	if r.Reason != ReasonNotAllowed || asked.Load() != 1 {
		t.Errorf("home through the proxy: Send = %+v after %d calls of the proxy, want not_allowed and 1", r, asked.Load())
	}
}

func TestIsHome(t *testing.T) {
	for s, want := range map[string]bool{
		"10.1.2.3": true, "172.20.0.1": true, "192.168.1.1": true, "100.80.1.1": true, "fd00::1": true,
		"fd00:ec2::254": false, "fd00:ec2::23": false, "100.100.100.200": false, "127.0.0.1": false, "::1": false, "169.254.169.254": false, "fe80::1": false, "0.0.0.0": false,
		"224.0.0.1": false, "8.8.8.8": false,
	} {
		if got := isHome(netip.MustParseAddr(s)); got != want {
			t.Errorf("isHome(%s) = %v, want %v", s, got, want)
		}
	}
}
