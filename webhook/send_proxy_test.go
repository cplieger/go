package webhook

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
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
	}{
		"http at home":              {"http://" + nameOfTheProxy + ":8123/x", Reach{Home: true}, 200, "POST " + nameOfTheProxy + ":8123", Accepted, ""},
		"https at home":             {"https://" + nameOfTheProxy + "/x", Reach{Home: true}, 502, "CONNECT " + nameOfTheProxy + ":443", Again, ReasonProxy},
		"a proxy wants a password":  {"https://" + nameOfTheProxy + "/x", Reach{Home: true}, 407, "CONNECT " + nameOfTheProxy + ":443", Never, ReasonProxy},
		"the same over http":        {"http://" + nameOfTheProxy + "/x", Reach{Home: true}, 407, "POST " + nameOfTheProxy, Never, ReasonProxy},
		"not at home":               {"https://" + nameOfTheProxy + "/x", Reach{}, 200, "", Again, ReasonUnreachable},
		"a server that is named":    {"https://" + nameOfTheProxy + "/x", Reach{Servers: []string{"https://" + nameOfTheProxy}}, 200, "", Again, ReasonUnreachable},
		"this machine":              {"http://localhost:8123/x", Reach{Home: true}, 200, "", Never, ReasonNotAllowed},
		"a cloud's keys":            {"http://169.254.169.254/x", Reach{Home: true}, 200, "", Never, ReasonNotAllowed},
		"a cloud's keys, disguised": {"http://2852039166/x", Reach{Home: true}, 200, "", Again, ReasonUnreachable},
	} {
		t.Run(name, func(t *testing.T) {
			s, asked := proxied(t, c.status)
			r := s.Send(t.Context(), x, set(values(x), "address", c.address), nasty(), c.reach)
			if r.Outcome != c.outcome || r.Reason != c.reason {
				t.Errorf("Send = %+v, want %v, %q", r, c.outcome, c.reason)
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
	if r.Reason != ReasonProxy || len(seen) == 0 {
		t.Errorf("Send = %+v after %q, want proxy", r, seen)
	}
	for _, s := range seen {
		if s != "https://"+nameOfTheProxy+"/" && s != nameOfTheProxy && s != nameOfTheProxy+":443" && s != "https://"+nameOfTheProxy+":443/" {
			t.Errorf("the function sees %q", s)
		}
	}
}
