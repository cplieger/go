package webhook

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"
)

// A name that nobody can look up here, since .invalid never exists (RFC 6761).
const nameOfTheProxy = "chat.invalid"

func TestSend_handsANameToTheProxy(t *testing.T) {
	proxied := func(t *testing.T, status int) (s *Sender, asked chan string) {
		t.Helper()
		asked = make(chan string, 4)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked <- r.Method + " " + r.Host
			w.WriteHeader(status)
		}))
		t.Cleanup(proxy.Close)
		u, err := url.Parse(proxy.URL)
		if err != nil {
			t.Fatal(err)
		}
		return NewSender(Config{Proxy: http.ProxyURL(u)}), asked
	}
	x := get(t, "home-assistant")
	for name, c := range map[string]struct {
		address string
		reach   Reach
		status  int
		asked   string // "" for nothing
		outcome Outcome
		reason  SendReason
		unsure  bool
	}{
		"http at home":                 {"http://" + nameOfTheProxy + ":8123/x", Reach{Home: true}, 200, "POST " + nameOfTheProxy + ":8123", Accepted, "", false},
		"https at home":                {"https://" + nameOfTheProxy + "/x", Reach{Home: true}, 502, "CONNECT " + nameOfTheProxy + ":443", Again, ReasonProxy, false},
		"http, and the server is down": {"http://" + nameOfTheProxy + "/x", Reach{Home: true}, 502, "POST " + nameOfTheProxy, Again, ReasonBusy, true},
		"a proxy wants a password":     {"https://" + nameOfTheProxy + "/x", Reach{Home: true}, 407, "CONNECT " + nameOfTheProxy + ":443", Never, ReasonProxy, false},
		"the same over http":           {"http://" + nameOfTheProxy + "/x", Reach{Home: true}, 407, "POST " + nameOfTheProxy, Never, ReasonProxy, false},
		"not at home":                  {"https://" + nameOfTheProxy + "/x", Reach{}, 200, "", Again, ReasonUnreachable, false},
		"a server that is named":       {"https://" + nameOfTheProxy + "/x", Reach{Servers: []string{"https://" + nameOfTheProxy}}, 200, "", Again, ReasonUnreachable, false},
		"this machine":                 {"http://localhost:8123/x", Reach{Home: true}, 200, "", Never, ReasonNotAllowed, false},
		"a cloud's keys":               {"http://169.254.169.254/x", Reach{Home: true}, 200, "", Never, ReasonNotAllowed, false},
		"a cloud's keys, disguised":    {"http://2852039166/x", Reach{Home: true}, 200, "", Again, ReasonUnreachable, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, asked := proxied(t, c.status)
			v := set(values(x), "address", c.address)
			if got := codeAt(s.Check(t.Context(), x, v, c.reach), "values.address") == CodeNotAllowed; got != (c.reason == ReasonNotAllowed) {
				t.Errorf("Check refuses: %v, and Send ends with %q", got, c.reason)
			}
			r := s.Send(t.Context(), x, v, nasty(), c.reach)
			if r.Outcome != c.outcome || r.Reason != c.reason || r.Unsure != c.unsure {
				t.Errorf("Send = %+v, want %v, %q, unsure %v", r, c.outcome, c.reason, c.unsure)
			}
			got := ""
			select {
			case got = <-asked:
			default:
			}
			if got != c.asked {
				t.Errorf("the proxy was asked for %q, want %q", got, c.asked)
			}
		})
	}
}

func TestSend_theProxyFunctionSeesNoKey(t *testing.T) {
	var seen []string
	s := NewSender(Config{Proxy: func(r *http.Request) (*url.URL, error) {
		seen = append(seen, r.URL.String(), r.Host)
		if len(r.Header) > 0 || r.Body != nil {
			t.Errorf("the function sees the headers %v and the body %v", r.Header, r.Body)
		}
		return nil, http.ErrUseLastResponse
	}})
	x := get(t, "home-assistant")
	r := s.Send(t.Context(), x, set(values(x), "address", "https://"+nameOfTheProxy+"/KEY?k=KEY"), nasty(), Reach{Home: true})
	if r.Reason != ReasonProxy || r.Outcome != Again || r.Unsure {
		t.Errorf("Send = %+v, want again, proxy", r)
	}
	if want := []string{"https://" + nameOfTheProxy + "/", nameOfTheProxy}; !slices.Equal(seen, want) {
		t.Errorf("the function sees %q, want %q and once", seen, want)
	}
}

func TestSend_aSilentProxy(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s := NewSender(Config{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: l.Addr().String()})})
	s.tryTime = 200 * time.Millisecond
	x := get(t, "home-assistant")
	r := s.Send(t.Context(), x, set(values(x), "address", "https://"+nameOfTheProxy+"/x"), nasty(), Reach{Home: true})
	if r.Outcome != Again || r.Reason != ReasonProxy || r.Unsure {
		t.Errorf("Send = %+v, want again, proxy, sure", r)
	}
}
