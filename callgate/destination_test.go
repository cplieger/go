package callgate_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

// TestNewRefusesBadDestination holds New, Set.Add and Reconfigure to
// refusing an entry, first or not, that is not an absolute http or https
// URL, or that carries userinfo, a query, a fragment or a dot segment,
// naming the field and never its value.
func TestNewRefusesBadDestination(t *testing.T) {
	var sets [][]string
	for _, dest := range []string{
		"",
		"/api/v3",
		"upstream.test/api",
		"ftp://upstream.test/",
		"http:opaque",
		"http:///api",
		"http://user:hunter2@upstream.test/",
		"http://upstream.test/?hunter2",
		"http://upstream.test/?",
		"http://upstream.test/#hunter2",
		"http://upstream.test/api/../hunter2",
		"http://upstream.test/api/./v3",
		"http://upstream.test/api/%2e%2e/hunter2",
		"http://upstream.test/%zz",
	} {
		sets = append(sets, []string{dest}, []string{"http://upstream.test/", dest})
	}
	for _, dests := range sets {
		t.Run(strings.NewReplacer("/", "_").Replace(fmt.Sprint(len(dests), dests)), func(t *testing.T) {
			bad := func(c *callgate.Config) { c.Destinations = dests }
			check := func(op string, err error) {
				t.Helper()
				if err == nil {
					t.Fatalf("%s accepted Destinations %q", op, dests)
				}
				if !strings.Contains(err.Error(), "Config.Destinations") {
					t.Errorf("%s: %v, want it to name Config.Destinations", op, err)
				}
				if strings.Contains(err.Error(), "hunter2") {
					t.Errorf("%s: %v, want the value kept out", op, err)
				}
			}
			_, err := callgate.New(config(newStore(), bad))
			check("New", err)
			var s callgate.Set
			_, err = s.Add("user:1", config(newStore(), bad))
			check("Add", err)
			st := newStore()
			g := newGate(t, st)
			check("Reconfigure", g.Reconfigure(config(st, bad)))
		})
	}
	for _, dest := range []string{"http://upstream.test", "https://api.github.com/", "https://GHE.example:8443/api/v3/", "https://ghe.example/api/graphql"} {
		t.Run("good_"+strings.NewReplacer("/", "_").Replace(dest), func(t *testing.T) {
			if _, err := callgate.New(config(newStore(), func(c *callgate.Config) { c.Destinations = []string{dest} })); err != nil {
				t.Errorf("New refused Destinations %q: %v", dest, err)
			}
		})
	}
}

// prefixed is a Config edit setting Destinations to the subtree
// http://upstream.test/api/v3/.
func prefixed(c *callgate.Config) { c.Destinations = []string{"http://upstream.test/api/v3/"} }

// forge is a Config edit setting Destinations as a forge's: the REST subtree
// /api/v3/, the exact GraphQL endpoint /api/graphql, and the subtree /files/
// on a second host.
func forge(c *callgate.Config) {
	c.Destinations = []string{"http://upstream.test/api/v3/", "http://upstream.test/api/graphql", "https://dl.test/files/"}
}

// TestWrapRefusesFirstSendOutsideDestination holds Wrap to refusing an
// attempt whose own URL is outside Destination, by origin, by path or at a
// segment boundary, under Call, under Act and outside any call, sent nowhere
// and refused destination_refused; an attempt inside is sent.
func TestWrapRefusesFirstSendOutsideDestination(t *testing.T) {
	for _, u := range []string{
		"http://upstream.test/api/v3x",
		"http://upstream.test/api",
		"http://upstream.test/",
		"http://upstream.test/other/api/v3",
		"http://upstream.test/api/v3/../x",
		"http://upstream.test/api/v3/%2e%2e/x",
		"http://upstream.test/api/v3%2Fx",
		"http://other.test/api/v3/x",
		"https://upstream.test/api/v3/x",
		"http://upstream.test:8080/api/v3/x",
	} {
		for _, under := range []string{"call", "act", "bare"} {
			inBubble(t, fmt.Sprintf("%s_%s", strings.NewReplacer("/", "_").Replace(u), under), func(t *testing.T) {
				var s callgate.Set
				g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, prefixed})
				up := &redirector{}
				client := &http.Client{Transport: g.Wrap(up)}
				before := g.State()
				fn := func(ctx context.Context) error { return to(ctx, client, http.MethodGet, u, "read") }
				var err error
				switch under {
				case "call":
					err = b.Call(t.Context(), callgate.Person, fn)
				case "act":
					res := b.Act(t.Context(), callgate.Person, fn)
					if res.Outcome != callgate.OutcomeRefused {
						t.Errorf("Act outcome = %v, want OutcomeRefused", res.Outcome)
					}
					err = res.Err
				default:
					err = fn(t.Context())
				}
				refusal(t, err, "destination_refused")
				if !errors.Is(err, callgate.ErrDestinationRefused) {
					t.Errorf("err = %v, want it to match ErrDestinationRefused", err)
				}
				if n := len(up.sends()); n != 0 {
					t.Errorf("the upstream was sent %v, want nothing", up.sends())
				}
				if after := g.State(); !sameState(after, before) {
					t.Errorf("State after the refusal = %+v, want %+v", after, before)
				}
			})
		}
	}
	for _, u := range []string{"http://upstream.test/api/v3", "http://upstream.test/api/v3/", "http://UPSTREAM.test:80/api/v3/repos/x"} {
		inBubble(t, "inside_"+strings.NewReplacer("/", "_").Replace(u), func(t *testing.T) {
			var s callgate.Set
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){prefixed})
			up := &redirector{from: "/never"}
			client := &http.Client{Transport: g.Wrap(up)}
			if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return to(ctx, client, http.MethodGet, u, "read") }); err != nil {
				t.Fatalf("an attempt inside Destination: %v", err)
			}
			if n := len(up.sends()); n != 1 {
				t.Errorf("the upstream was sent %v, want one attempt", up.sends())
			}
		})
	}
}

// TestWrapRefusesRedirectOutsideDestination holds Wrap to refusing a
// redirect net/http would follow on the same origin to a path outside
// Destination's prefix, a GET's and a same-method write's alike, with the
// second path sent nothing, and to following one that stays inside, a
// write's 307 or 308 with its body.
func TestWrapRefusesRedirectOutsideDestination(t *testing.T) {
	type hop struct {
		method string
		status int
		loc    string
	}
	for _, h := range []hop{
		{http.MethodGet, http.StatusFound, "/elsewhere"},
		{http.MethodGet, http.StatusMovedPermanently, "/api/v3x/y"},
		{http.MethodGet, http.StatusFound, "/api"},
		{http.MethodPost, http.StatusTemporaryRedirect, "/elsewhere"},
		{http.MethodPost, http.StatusPermanentRedirect, "/api/v3x/y"},
	} {
		for _, under := range []string{"call", "act", "bare"} {
			inBubble(t, fmt.Sprintf("%s_%d_%s_%s", h.method, h.status, strings.NewReplacer("/", "_").Replace(h.loc), under), func(t *testing.T) {
				var s callgate.Set
				ws := &writeStore{}
				g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, prefixed, withWriteCap(ws)})
				up := &redirector{from: "/api/v3/repos/old", status: h.status, loc: h.loc}
				client := &http.Client{Transport: g.Wrap(up)}
				fn := func(ctx context.Context) error {
					return to(ctx, client, h.method, "http://upstream.test/api/v3/repos/old", "write")
				}
				var err error
				switch under {
				case "call":
					err = b.Call(t.Context(), callgate.Person, fn)
				case "act":
					res := b.Act(t.Context(), callgate.Person, fn)
					if res.Outcome != callgate.OutcomeRefused {
						t.Errorf("Act outcome = %v, want OutcomeRefused", res.Outcome)
					}
					err = res.Err
				default:
					err = fn(t.Context())
				}
				refusal(t, err, "destination_refused")
				if got, want := up.sends(), []string{h.method + " upstream.test/api/v3/repos/old"}; !slices.Equal(got, want) {
					t.Errorf("the upstream was sent %v, want %v", got, want)
				}
			})
		}
	}
	for _, h := range []hop{
		{http.MethodGet, http.StatusMovedPermanently, "/api/v3/repos/new"},
		{http.MethodGet, http.StatusFound, "http://upstream.test/api/v3"},
		{http.MethodPost, http.StatusTemporaryRedirect, "/api/v3/repos/new"},
		{http.MethodPost, http.StatusPermanentRedirect, "new"},
	} {
		inBubble(t, fmt.Sprintf("inside_%s_%d_%s", h.method, h.status, strings.NewReplacer("/", "_").Replace(h.loc)), func(t *testing.T) {
			var s callgate.Set
			ws := &writeStore{}
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, prefixed, withWriteCap(ws)})
			up := &redirector{from: "/api/v3/repos/old", status: h.status, loc: h.loc}
			client := &http.Client{Transport: g.Wrap(up)}
			if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				return to(ctx, client, h.method, "http://upstream.test/api/v3/repos/old", "write")
			}); err != nil {
				t.Fatalf("a redirect inside Destination: %v", err)
			}
			sent := up.sends()
			if len(sent) != 2 || sent[0] != h.method+" upstream.test/api/v3/repos/old" || !strings.HasPrefix(sent[1], h.method+" upstream.test/api/v3") {
				t.Errorf("the upstream was sent %v, want the old path then a %s inside /api/v3", sent, h.method)
			}
			if h.method == http.MethodPost {
				if got := up.received(); len(got) != 2 {
					t.Errorf("the upstream received the bodies %v, want the body at both paths", got)
				}
			}
		})
	}
}

// withWriteCap is a Config edit counting writes into ws, ten an hour.
func withWriteCap(ws *writeStore) func(*callgate.Config) {
	return func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 10, Window: 3600e9}}}
	}
}

// to sends method to u, a []byte body for any method but GET, with write
// fact fact through client, and answers the client's error or the final
// status's.
func to(ctx context.Context, client *http.Client, method, u, fact string) error {
	var body io.Reader = http.NoBody
	if method != http.MethodGet {
		body = bytes.NewReader([]byte("body"))
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Write", fact)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return httpclient.CheckStatus(resp)
}

// TestWrapDestinationEntries holds Wrap to an entry's two forms: one ending
// in "/" admits its own path and every path below it at a segment boundary,
// any other admits that exact path alone; an attempt inside any entry is
// sent, a first send or a redirect across entries alike.
func TestWrapDestinationEntries(t *testing.T) {
	for _, c := range []struct {
		u    string
		sent bool
	}{
		{"http://upstream.test/api/v3", true},
		{"http://upstream.test/api/v3/", true},
		{"http://upstream.test/api/v3/repos/x", true},
		{"http://upstream.test/api/v3x", false},
		{"http://upstream.test/api/graphql", true},
		{"http://upstream.test/api/graphql/", false},
		{"http://upstream.test/api/graphql/x", false},
		{"http://upstream.test/api/graphqlx", false},
		{"http://upstream.test/api/", false},
		{"https://dl.test/files/a.zip", true},
		{"https://dl.test/files", true},
		{"https://dl.test/other", false},
		{"http://dl.test/files/a.zip", false},
	} {
		inBubble(t, strings.NewReplacer("/", "_").Replace(c.u), func(t *testing.T) {
			var s callgate.Set
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, forge})
			up := &redirector{from: "/never"}
			client := &http.Client{Transport: g.Wrap(up)}
			err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return to(ctx, client, http.MethodGet, c.u, "read") })
			if c.sent {
				if err != nil {
					t.Fatalf("an attempt inside an entry: %v", err)
				}
				if n := len(up.sends()); n != 1 {
					t.Errorf("the upstream was sent %v, want one attempt", up.sends())
				}
				return
			}
			refusal(t, err, "destination_refused")
			if n := len(up.sends()); n != 0 {
				t.Errorf("the upstream was sent %v, want nothing", up.sends())
			}
		})
	}
	for _, u := range []string{"http://upstream.test/api/graphql/x", "http://upstream.test/api/graphql/"} {
		inBubble(t, "exact_alone_"+strings.NewReplacer("/", "_").Replace(u), func(t *testing.T) {
			var s callgate.Set
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){func(c *callgate.Config) {
				c.Destinations = []string{"http://upstream.test/api/graphql"}
			}})
			up := &redirector{from: "/never"}
			client := &http.Client{Transport: g.Wrap(up)}
			refusal(t, b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return to(ctx, client, http.MethodGet, u, "read") }), "destination_refused")
			if n := len(up.sends()); n != 0 {
				t.Errorf("the upstream was sent %v, want nothing", up.sends())
			}
		})
	}
	inBubble(t, "redirect_across_entries", func(t *testing.T) {
		var s callgate.Set
		g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, forge})
		up := &redirector{from: "/api/v3/download", status: http.StatusFound, loc: "https://dl.test/files/a.zip"}
		client := &http.Client{Transport: g.Wrap(up)}
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return to(ctx, client, http.MethodGet, "http://upstream.test/api/v3/download", "read")
		}); err != nil {
			t.Fatalf("a redirect into another entry: %v", err)
		}
		if got, want := up.sends(), []string{"GET upstream.test/api/v3/download", "GET dl.test/files/a.zip"}; !slices.Equal(got, want) {
			t.Errorf("the upstream was sent %v, want %v", got, want)
		}
	})
}

// TestDestinationsReconfigured holds a call to the Destinations of the
// Config it was admitted under: a Reconfigure that drops its host while fn
// runs leaves the call's later attempts sent, and the next call, and an
// attempt outside any call, refused destination_refused.
func TestDestinationsReconfigured(t *testing.T) {
	inBubble(t, "admitted_set_kept", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(t.Context(), secret("key"))
		up := &redirector{from: "/never"}
		client := &http.Client{Transport: g.Wrap(up)}
		moved := func(c *callgate.Config) { c.Destinations = []string{"http://moved.test/"} }
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := to(ctx, client, http.MethodGet, "http://upstream.test/a", "read"); err != nil {
				return err
			}
			if err := g.Reconfigure(config(st, moved)); err != nil {
				t.Fatalf("Reconfigure: %v", err)
			}
			return to(ctx, client, http.MethodGet, "http://upstream.test/b", "read")
		})
		if err != nil {
			t.Fatalf("the call admitted under the old Destinations: %v", err)
		}
		if got, want := up.sends(), []string{"GET upstream.test/a", "GET upstream.test/b"}; !slices.Equal(got, want) {
			t.Errorf("the upstream was sent %v, want %v", got, want)
		}
		err = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return to(ctx, client, http.MethodGet, "http://upstream.test/c", "read")
		})
		refusal(t, err, "destination_refused")
		refusal(t, to(t.Context(), client, http.MethodGet, "http://upstream.test/d", "read"), "destination_refused")
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return to(ctx, client, http.MethodGet, "http://moved.test/e", "read") }); err != nil {
			t.Errorf("a call inside the new Destinations: %v", err)
		}
	})
}

// TestNoDestinations holds a gate fed only through a client library's
// attempt hook to building with no Destinations, through New, Set.Add and
// Reconfigure, and to calling with no Wrap, while Wrap over such a gate
// refuses every attempt destination_refused and sends nothing.
func TestNoDestinations(t *testing.T) {
	none := func(c *callgate.Config) { c.Destinations = nil }
	t.Run("hook_fed_gate_builds", func(t *testing.T) {
		g, err := callgate.New(config(newStore(), none))
		if err != nil {
			t.Fatalf("New with no Destinations: %v", err)
		}
		var s callgate.Set
		if _, err := s.Add("user:1", config(newStore(), none)); err != nil {
			t.Fatalf("Add with no Destinations: %v", err)
		}
		st := newStore()
		if err := newGate(t, st).Reconfigure(config(st, none)); err != nil {
			t.Fatalf("Reconfigure to no Destinations: %v", err)
		}
		if err := g.Bind(t.Context(), secret("key-a")).Call(context.Background(), callgate.Person, returns(nil)); err != nil {
			t.Fatalf("Call on a hook-fed gate: %v", err)
		}
	})
	t.Run("wrap_refuses_every_attempt", func(t *testing.T) {
		g, err := callgate.New(config(newStore(), none))
		if err != nil {
			t.Fatalf("New with no Destinations: %v", err)
		}
		up := &upstream{}
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			refusal(t, send(context.Background(), g.Wrap(up), m, "", nil), "destination_refused")
		}
		if len(up.sends()) != 0 {
			t.Errorf("upstream saw %d attempts, want 0", len(up.sends()))
		}
	})
	t.Run("wrap_with_destinations_sends", func(t *testing.T) {
		up := &upstream{}
		if err := send(context.Background(), newGate(t, newStore()).Wrap(up), http.MethodGet, "", nil); err != nil {
			t.Fatalf("a GET inside Destinations: %v", err)
		}
		if len(up.sends()) != 1 {
			t.Errorf("upstream saw %d attempts, want 1", len(up.sends()))
		}
	})
}
