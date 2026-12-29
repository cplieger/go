package callgate_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpclient/v2"
)

// TestWrapRefusesLeftBinding holds Wrap to refusing every attempt of a call
// whose binding was released, or whose gate left its Set, while fn runs:
// nothing is sent, fn sees the code with its sentinel, the action's outcome
// is OutcomeRefused and the gate's state is unchanged.
func TestWrapRefusesLeftBinding(t *testing.T) {
	type leave struct {
		name string
		code errcode.Code
		err  error
		do   func(s *callgate.Set, b *callgate.Binding)
	}
	for _, l := range []leave{
		{"released", "binding_released", callgate.ErrReleased, func(_ *callgate.Set, b *callgate.Binding) { b.Release() }},
		{"removed", "gate_removed", callgate.ErrRemoved, func(s *callgate.Set, _ *callgate.Binding) { s.Remove("user:1") }},
		{"closed", "gate_removed", callgate.ErrClosed, func(s *callgate.Set, _ *callgate.Binding) { s.Close() }},
	} {
		for _, act := range []bool{false, true} {
			name := l.name + "_call"
			if act {
				name = l.name + "_act"
			}
			inBubble(t, name, func(t *testing.T) {
				var s callgate.Set
				g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy})
				up := &upstream{}
				rt := g.Wrap(up)
				before := g.State()
				fn := func(ctx context.Context) error {
					l.do(&s, b)
					return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
				}
				var err error
				if act {
					res := b.Act(t.Context(), callgate.Person, fn)
					if res.Outcome != callgate.OutcomeRefused {
						t.Errorf("Act outcome = %v, want OutcomeRefused", res.Outcome)
					}
					err = res.Err
				} else {
					err = b.Call(t.Context(), callgate.Person, fn)
				}
				refusal(t, err, l.code)
				if !errors.Is(err, l.err) {
					t.Errorf("err = %v, want it to match %v", err, l.err)
				}
				if n := len(up.sends()); n != 0 {
					t.Errorf("the upstream was sent %d attempts, want 0", n)
				}
				if after := g.State(); !sameState(after, before) {
					t.Errorf("State after the refusal = %+v, want %+v", after, before)
				}
			})
		}
	}
}

// TestWrapRequestRulesBeforeAdmit holds Wrap to its rules that read the
// request running before Admit's: a released binding's attempt outside
// Destinations is refused destination_refused, sent nowhere.
func TestWrapRequestRulesBeforeAdmit(t *testing.T) {
	inBubble(t, "released_outside", func(t *testing.T) {
		var s callgate.Set
		g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, prefixed})
		up := &redirector{}
		client := &http.Client{Transport: g.Wrap(up)}
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			b.Release()
			return to(ctx, client, http.MethodGet, "http://other.test/api/v3/x", "read")
		})
		refusal(t, err, "destination_refused")
		if n := len(up.sends()); n != 0 {
			t.Errorf("the upstream was sent %v, want nothing", up.sends())
		}
	})
}

// TestAdmissionRefusesLeftBinding holds Call's admission to answering a
// released binding or a gate that left its Set with the same refusal Wrap
// gives, fn never run.
func TestAdmissionRefusesLeftBinding(t *testing.T) {
	inBubble(t, "released", func(t *testing.T) {
		var s callgate.Set
		_, b := add(t, &s, newStore(), "user:1", nil)
		b.Release()
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("fn ran on a released binding")
		}
		refusal(t, err, "binding_released")
		if !errors.Is(err, callgate.ErrReleased) {
			t.Errorf("err = %v, want it to match ErrReleased", err)
		}
	})
	inBubble(t, "removed", func(t *testing.T) {
		var s callgate.Set
		g, b := add(t, &s, newStore(), "user:1", nil)
		s.Remove("user:1")
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("fn ran on a removed gate")
		}
		refusal(t, err, "gate_removed")
		if !errors.Is(err, callgate.ErrRemoved) {
			t.Errorf("err = %v, want it to match ErrRemoved", err)
		}
		_, err = g.Probe(t.Context(), secret("key-user:1"), func(context.Context) error { return nil })
		refusal(t, err, "gate_removed")
	})
	inBubble(t, "closed", func(t *testing.T) {
		var s callgate.Set
		_, b := add(t, &s, newStore(), "user:1", nil)
		s.Close()
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "gate_removed")
		if !errors.Is(err, callgate.ErrClosed) {
			t.Errorf("err = %v, want it to match ErrClosed", err)
		}
	})
}

// redirector answers status with Location loc, "/moved" when empty, to the
// first attempt, at path from, "/" when empty, and then, 200 when zero, to the rest,
// recording each attempt's method, host and path, and its path and body.
// With bare its responses name no Request, as a fake transport's may.
type redirector struct {
	loc    string
	from   string
	sent   []string
	bodies []string
	status int
	then   int
	mu     sync.Mutex
	bare   bool
}

func (u *redirector) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	u.mu.Lock()
	u.sent = append(u.sent, r.Method+" "+r.URL.Host+r.URL.Path)
	if len(body) > 0 {
		u.bodies = append(u.bodies, r.URL.Path+" "+string(body))
	}
	u.mu.Unlock()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}
	if !u.bare {
		resp.Request = r
	}
	switch {
	case r.URL.Path == cmp.Or(u.from, "/"):
		resp.StatusCode = u.status
		resp.Header.Set("Location", cmp.Or(u.loc, "/moved"))
	case u.then != 0:
		resp.StatusCode = u.then
	}
	return resp, nil
}

func (u *redirector) sends() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.sent)
}

func (u *redirector) received() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.bodies)
}

// TestWrapFollowsSameOriginWriteRedirect holds Wrap to following a 307 or
// 308 on the same origin whatever the attempt's write fact, under Call, under
// Act and outside any call: the body net/http rewinds reaches the Location's
// path once, and the write cap counts each write attempt sent. A body without
// GetBody is not followed, and fn sees the 307 or 308.
func TestWrapFollowsSameOriginWriteRedirect(t *testing.T) {
	// Act refuses an unknown fact write_unclassified before the first send.
	facts := []struct {
		name  string
		fact  string
		mods  []func(*callgate.Config)
		under []string
		units int
	}{
		{"write", "write", []func(*callgate.Config){writesBy}, []string{"call", "act", "bare"}, 2},
		{"unknown", "unknown", []func(*callgate.Config){writesBy}, []string{"call", "bare"}, 2},
		{"no_writeof", "write", nil, []string{"call", "bare"}, 2},
		{"read", "read", []func(*callgate.Config){writesBy}, []string{"call", "act", "bare"}, 0},
	}
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, f := range facts {
			for _, under := range f.under {
				inBubble(t, fmt.Sprintf("%d_%s_%s", status, f.name, under), func(t *testing.T) {
					var s callgate.Set
					ws := &writeStore{}
					g, b := add(t, &s, newStore(), "user:1", append(slices.Clone(f.mods), func(c *callgate.Config) {
						c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}}
					}))
					up := &redirector{status: status}
					client := &http.Client{Transport: g.Wrap(up)}
					fn := func(ctx context.Context) error { return post(ctx, client, f.fact) }
					var err error
					switch under {
					case "call":
						err = b.Call(t.Context(), callgate.Person, fn)
					case "act":
						res := b.Act(t.Context(), callgate.Person, fn)
						if res.Outcome != callgate.OutcomeOK {
							t.Errorf("Act outcome = %v, want OutcomeOK", res.Outcome)
						}
						err = res.Err
					default:
						err = fn(t.Context())
					}
					if err != nil {
						t.Fatalf("a write redirected on its origin: %v", err)
					}
					if got, want := up.sends(), []string{"POST upstream.test/", "POST upstream.test/moved"}; !slices.Equal(got, want) {
						t.Errorf("the upstream was sent %v, want %v", got, want)
					}
					if got, want := up.received(), []string{"/ body", "/moved body"}; !slices.Equal(got, want) {
						t.Errorf("the upstream received the bodies %v, want %v", got, want)
					}
					if n := len(ws.writes()); n != f.units {
						t.Errorf("the write cap holds %d writes, want %d", n, f.units)
					}
				})
			}
		}
		inBubble(t, fmt.Sprintf("%d_stream_not_followed", status), func(t *testing.T) {
			var s callgate.Set
			g, _ := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy})
			up := &redirector{status: status}
			client := &http.Client{Transport: g.Wrap(up)}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://upstream.test/", io.NopCloser(strings.NewReader("body")))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Write", "write")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("a redirected stream: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != status {
				t.Errorf("status = %d, want the %d itself", resp.StatusCode, status)
			}
			if got, want := up.sends(), []string{"POST upstream.test/"}; !slices.Equal(got, want) {
				t.Errorf("the upstream was sent %v, want %v", got, want)
			}
		})
	}
}

// TestWrapRefusesMethodChangedWrite holds Wrap to refusing the GET net/http
// sends after a 301, 302 or 303 answers an attempt that may write, under
// Call, under Act and outside any call: it is sent nowhere and refused
// write_redirect, and the write may have run, so Act and OutcomeOf answer
// OutcomeUnknown. A redirected read is followed.
func TestWrapRefusesMethodChangedWrite(t *testing.T) {
	// Act refuses an unknown fact write_unclassified before the first send.
	facts := []struct {
		name  string
		fact  string
		mods  []func(*callgate.Config)
		under []string
	}{
		{"write", "write", []func(*callgate.Config){writesBy}, []string{"call", "act", "bare"}},
		{"unknown", "unknown", []func(*callgate.Config){writesBy}, []string{"call", "bare"}},
		{"no_writeof", "write", nil, []string{"call", "bare"}},
	}
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther} {
		for _, f := range facts {
			for _, under := range f.under {
				inBubble(t, fmt.Sprintf("%d_%s_%s", status, f.name, under), func(t *testing.T) {
					var s callgate.Set
					ws := &writeStore{}
					g, b := add(t, &s, newStore(), "user:1", append(slices.Clone(f.mods), func(c *callgate.Config) {
						c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}}
					}))
					up := &redirector{status: status}
					client := &http.Client{Transport: g.Wrap(up)}
					before := g.State()
					fn := func(ctx context.Context) error { return post(ctx, client, f.fact) }
					var err error
					switch under {
					case "call":
						err = b.Call(t.Context(), callgate.Person, fn)
					case "act":
						res := b.Act(t.Context(), callgate.Person, fn)
						if res.Outcome != callgate.OutcomeUnknown {
							t.Errorf("Act outcome = %v, want OutcomeUnknown", res.Outcome)
						}
						err = res.Err
					default:
						err = fn(t.Context())
					}
					refusal(t, err, "write_redirect")
					if !errors.Is(err, callgate.ErrWriteRedirect) {
						t.Errorf("err = %v, want it to match ErrWriteRedirect", err)
					}
					if o := callgate.OutcomeOf(err, callgate.Answer{}); o != callgate.OutcomeUnknown {
						t.Errorf("OutcomeOf the refusal = %v, want OutcomeUnknown", o)
					}
					if got, want := up.sends(), []string{"POST upstream.test/"}; !slices.Equal(got, want) {
						t.Errorf("the upstream was sent %v, want %v", got, want)
					}
					if n := len(ws.writes()); n != 1 {
						t.Errorf("the write cap holds %d writes, want 1", n)
					}
					if after := g.State(); !sameState(after, before) {
						t.Errorf("State after the refusal = %+v, want %+v", after, before)
					}
				})
			}
		}
		inBubble(t, fmt.Sprintf("%d_read_followed", status), func(t *testing.T) {
			var s callgate.Set
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy})
			up := &redirector{status: status}
			client := &http.Client{Transport: g.Wrap(up)}
			if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return post(ctx, client, "read") }); err != nil {
				t.Fatalf("a redirected read: %v", err)
			}
			if got, want := up.sends(), []string{"POST upstream.test/", "GET upstream.test/moved"}; !slices.Equal(got, want) {
				t.Errorf("the upstream was sent %v, want %v", got, want)
			}
		})
	}
}

// TestWrapRefusesOtherOriginRedirect holds Wrap to refusing any attempt
// net/http follows to an origin, by host, scheme or port, other than
// Destination's, under Call, under Act and outside any call, with the second
// origin sent nothing, so a key in the client's own header never leaves its
// host; a redirect on the same origin, its default port written out or its
// host in capitals, is followed. A transport whose response names no Request
// changes neither.
func TestWrapRefusesOtherOriginRedirect(t *testing.T) {
	statuses := []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect}
	for _, loc := range []string{"http://other.test/moved", "https://upstream.test/moved", "http://upstream.test:8080/moved"} {
		for _, status := range statuses {
			for _, under := range []string{"call", "act", "bare"} {
				for _, bare := range []bool{false, true} {
					inBubble(t, fmt.Sprintf("%s_%d_%s_bare_%t", loc, status, under, bare), func(t *testing.T) {
						var s callgate.Set
						g, b := add(t, &s, newStore(), "user:1", nil)
						up := &redirector{status: status, loc: loc, bare: bare}
						client := &http.Client{Transport: g.Wrap(up)}
						before := g.State()
						fn := func(ctx context.Context) error { return keyedGet(ctx, client) }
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
						if got, want := up.sends(), []string{"GET upstream.test/"}; !slices.Equal(got, want) {
							t.Errorf("the upstream was sent %v, want %v", got, want)
						}
						if after := g.State(); !sameState(after, before) {
							t.Errorf("State after the refusal = %+v, want %+v", after, before)
						}
					})
				}
			}
		}
	}
	for _, same := range []struct{ loc, host string }{
		{"/moved", "upstream.test"},
		{"http://upstream.test:80/moved", "upstream.test:80"},
		{"http://UPSTREAM.test/moved", "UPSTREAM.test"},
	} {
		for _, bare := range []bool{false, true} {
			inBubble(t, fmt.Sprintf("same_%s_bare_%t", same.loc, bare), func(t *testing.T) {
				var s callgate.Set
				g, b := add(t, &s, newStore(), "user:1", nil)
				up := &redirector{status: http.StatusMovedPermanently, loc: same.loc, bare: bare}
				client := &http.Client{Transport: g.Wrap(up)}
				if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return keyedGet(ctx, client) }); err != nil {
					t.Fatalf("a redirect on the same origin: %v", err)
				}
				if got, want := up.sends(), []string{"GET upstream.test/", "GET " + same.host + "/moved"}; !slices.Equal(got, want) {
					t.Errorf("the upstream was sent %v, want %v", got, want)
				}
			})
		}
	}
}

// TestActOtherOriginRedirectedWrite holds Act to a write's own redirect to
// another origin, its follow-up refused: after a 303 the write may have run,
// so the refusal is write_redirect and OutcomeUnknown, by Act and OutcomeOf
// alike, and after a 307 it did not, so destination_refused and
// OutcomeRefused; neither commits a second write-cap unit.
func TestActOtherOriginRedirectedWrite(t *testing.T) {
	for _, c := range []struct {
		code   errcode.Code
		status int
		want   callgate.Outcome
	}{
		{"write_redirect", http.StatusSeeOther, callgate.OutcomeUnknown},
		{"destination_refused", http.StatusTemporaryRedirect, callgate.OutcomeRefused},
	} {
		inBubble(t, strconv.Itoa(c.status), func(t *testing.T) {
			var s callgate.Set
			ws := &writeStore{}
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, func(cfg *callgate.Config) {
				cfg.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}}
			}})
			up := &redirector{status: c.status, loc: "http://other.test/moved"}
			client := &http.Client{Transport: g.Wrap(up)}
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error { return post(ctx, client, "write") })
			if res.Outcome != c.want {
				t.Errorf("Act outcome = %v, want %v", res.Outcome, c.want)
			}
			if o := callgate.OutcomeOf(res.Err, callgate.Answer{}); o != c.want {
				t.Errorf("OutcomeOf the refusal = %v, want %v", o, c.want)
			}
			refusal(t, res.Err, c.code)
			if got, want := up.sends(), []string{"POST upstream.test/"}; !slices.Equal(got, want) {
				t.Errorf("the upstream was sent %v, want %v", got, want)
			}
			if n := len(ws.writes()); n != 1 {
				t.Errorf("the write cap holds %d writes, want 1", n)
			}
		})
	}
}

// keyedGet sends a GET carrying a key in a header of the client's own, which
// net/http keeps on a redirect to any host, through client.
func keyedGet(ctx context.Context, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.test/", http.NoBody)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", "key")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return httpclient.CheckStatus(resp)
}

// TestActRedirectedWriteUnknown holds Act to OutcomeUnknown for a write
// answered 301, 302 or 303 by a client that stops at the redirect: fn gets
// the status, and the app's classifier marks it Unsure, since a 303 is the
// usual answer to a write that ran.
func TestActRedirectedWriteUnknown(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther} {
		inBubble(t, strconv.Itoa(status), func(t *testing.T) {
			var s callgate.Set
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy, func(c *callgate.Config) { c.Classify = redirectUnsure }})
			up := &redirector{status: status, then: http.StatusNotFound}
			client := &http.Client{Transport: g.Wrap(up)}
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error { return post(ctx, client, "write") })
			if res.Outcome != callgate.OutcomeUnknown {
				t.Errorf("Act outcome = %v (err %v), want OutcomeUnknown", res.Outcome, res.Err)
			}
			if got, want := up.sends(), []string{"POST upstream.test/"}; !slices.Equal(got, want) {
				t.Errorf("the upstream was sent %v, want %v", got, want)
			}
		})
	}
}

// redirectUnsure is a classifier marking a 3xx a write may have run under,
// and reading any other error as OK.
func redirectUnsure(err error) callgate.Answer {
	if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code >= 300 && se.Code < 400 {
		return callgate.Answer{Kind: callgate.OK, Status: se.Code, Unsure: true}
	}
	return callgate.Answer{Kind: callgate.OK}
}

// post sends a POST of a []byte body, which net/http can rewind, whose
// write fact is fact through client, which follows redirects, and answers
// the client's error or the final status's.
func post(ctx context.Context, client *http.Client, fact string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/", bytes.NewReader([]byte("body")))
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
