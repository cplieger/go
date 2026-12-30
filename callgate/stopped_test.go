package callgate_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

// late sends one attempt whose own time is over before it comes to the gate.
func late(rt http.RoundTripper, method, fact string) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		time.Sleep(2 * time.Second)
		return sendAs(ctx, rt, method, "", fact, nil)
	}
}

// An attempt whose own time ended before the gate let it through met nothing of the
// service, so a call that ends on it teaches nothing. One that was sent still does.
func TestCall_anAttemptThatNeverLeftTeachesNothing(t *testing.T) {
	slowPool := func(c *callgate.Config) {
		c.PoolOf = func(*http.Request) string { time.Sleep(2 * time.Second); return "" }
	}
	silent := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	for name, c := range map[string]struct {
		mods  []func(*callgate.Config)
		fn    func(http.RoundTripper) func(context.Context) error
		cools bool
	}{
		"over before it came": {nil, func(rt http.RoundTripper) func(context.Context) error { return late(rt, http.MethodGet, "") }, false},
		"over while its pool was named": {[]func(*callgate.Config){slowPool}, func(rt http.RoundTripper) func(context.Context) error {
			return func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				return send(ctx, rt, http.MethodGet, "", nil)
			}
		}, false},
		"sent, and no answer in time": {nil, func(rt http.RoundTripper) func(context.Context) error {
			return func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				return send(ctx, rt, http.MethodGet, "", nil)
			}
		}, true},
		"sent without an answer, and then one that never left": {nil, func(rt http.RoundTripper) func(context.Context) error {
			return func(ctx context.Context) error {
				first, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				_ = send(first, rt, http.MethodGet, "", nil)
				return late(rt, http.MethodGet, "")(ctx)
			}
		}, true},
		"a broken answer, and then one that never left": {nil, func(rt http.RoundTripper) func(context.Context) error {
			return func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				first := send(ctx, rt, http.MethodGet, "", nil)
				_ = send(ctx, rt, http.MethodGet, "", nil) // its time is the first one's, and over
				return first
			}
		}, true},
		"never left, and the app tells of another fault": {nil, func(rt http.RoundTripper) func(context.Context) error {
			return func(ctx context.Context) error {
				_ = late(rt, http.MethodGet, "")(ctx)
				return transient(httpclient.CauseReset)
			}
		}, true},
	} {
		inBubble(t, name, func(t *testing.T) {
			g := newGate(t, newStore(), c.mods...)
			b := g.Bind(t.Context(), secret("key-a"))
			fn := c.fn(g.Wrap(silent))
			for range 5 {
				if err := b.Call(t.Context(), callgate.Person, fn); err == nil {
					t.Fatal("Call = nil, want fn's error")
				}
			}
			called, err := ran(t, b, callgate.Background)
			if called == c.cools {
				t.Errorf("after five of them a Background call ran: %v (%v), want %v", called, err, !c.cools)
			}
		})
	}
}

// An attempt whose hook tells nothing may have been sent, so its silence counts.
func TestCall_anAdmittedAttemptThatTellsNothing(t *testing.T) {
	inBubble(t, "five times", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				if _, err := g.Admit(ctx, callgate.Attempt{Known: true}); err != nil {
					t.Error(err)
				}
				<-ctx.Done()
				_, err := g.Admit(ctx, callgate.Attempt{Known: true})
				return err
			})
		}
		_, err := ran(t, b, callgate.Background)
		refusal(t, err, callgate.CodeCooling)
	})
}

// A read whose answer broke off in time is a failure of the service, also when another
// attempt beside it never left.
func TestCall_aBrokenAnswerBesideAnAttemptThatNeverLeft(t *testing.T) {
	inBubble(t, "in parallel", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: &hangingBody{r.Context()}, Request: r}, nil
		}))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				read := make(chan error)
				go func() {
					ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.test/", http.NoBody)
					if err != nil {
						t.Error(err)
					}
					resp, err := rt.RoundTrip(req)
					if err == nil {
						_, err = io.ReadAll(resp.Body)
						_ = resp.Body.Close()
					}
					read <- err
				}()
				_ = late(rt, http.MethodGet, "")(ctx)
				return <-read
			})
		}
		_, err := ran(t, b, callgate.Background)
		refusal(t, err, callgate.CodeCooling)
	})
}

// hangingBody gives nothing until its request's context ends.
type hangingBody struct{ ctx context.Context } //nolint:containedctx // it is the request's

func (b *hangingBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (*hangingBody) Close() error               { return nil }

// A limit that the service told is learned, also beside an attempt that never left.
func TestCall_aLimitBesideAnAttemptThatNeverLeft(t *testing.T) {
	inBubble(t, "both in one error", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(&upstream{})
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return errors.Join(late(rt, http.MethodGet, "")(ctx), limited(callgate.Answer{RetryAfter: time.Minute}))
		})
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, callgate.CodeHeld)
	})
}

// A write that never came through the gate did not run, whatever ended it. The answer of
// a write that did stays what decides, also when a later attempt never left.
func TestAct_anAttemptThatNeverLeft(t *testing.T) {
	inBubble(t, "the write", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		up := &upstream{}
		res := b.Act(t.Context(), callgate.Person, late(g.Wrap(up), http.MethodPost, "write"))
		if res.Outcome != callgate.OutcomeRefused || !errors.Is(res.Err, context.DeadlineExceeded) || res.Answer != (callgate.Answer{}) || len(up.sends()) != 0 {
			t.Errorf("Act = %+v after %d sends, want it not run, with nothing learned", res, len(up.sends()))
		}
	})
	for code, want := range map[int]callgate.Outcome{http.StatusConflict: callgate.OutcomeRefused, http.StatusOK: callgate.OutcomeUnknown} {
		inBubble(t, "a read after a write answered "+strconv.Itoa(code), func(t *testing.T) {
			g := newGate(t, newStore(), writesBy)
			b := g.Bind(t.Context(), secret("key-a"))
			rt := g.Wrap(status(code))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				if err := sendAs(ctx, rt, http.MethodPost, "", "write", nil); err != nil {
					return err
				}
				return late(rt, http.MethodGet, "read")(ctx)
			})
			if res.Outcome != want {
				t.Errorf("Act = %+v, want outcome %d", res, want)
			}
		})
	}
	inBubble(t, "a refused write its client is unsure of, and a read", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(status(http.StatusConflict))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := sendAs(ctx, rt, http.MethodPost, "", "write", nil); err != nil {
				return err
			}
			return errors.Join(answer(callgate.Answer{Kind: callgate.OK, Status: http.StatusConflict, Unsure: true}), late(rt, http.MethodGet, "read")(ctx))
		})
		if res.Outcome != callgate.OutcomeUnknown {
			t.Errorf("Act = %+v, want unknown, as the client says", res)
		}
	})
	inBubble(t, "a write that provably never left, and a read", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(dialsTooLong())
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := sendAs(ctx, rt, http.MethodPost, "", "write", nil); err == nil {
				t.Error("Setup: the write was sent")
			}
			return late(rt, http.MethodGet, "read")(ctx)
		})
		if res.Outcome != callgate.OutcomeRefused {
			t.Errorf("Act = %+v, want it not run", res)
		}
	})
	inBubble(t, "a read between a 303 and its redirect", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost {
				return &http.Response{StatusCode: http.StatusSeeOther, Header: http.Header{"Location": {"/done"}}, Body: http.NoBody, Request: r}, nil
			}
			return status(http.StatusNotFound)(r)
		}))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			client := &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error {
				return sendAs(ctx, rt, http.MethodGet, "", "read", nil)
			}}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/", http.NoBody)
			if err != nil {
				return err
			}
			req.Header.Set("X-Write", "write")
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		})
		if res.Outcome != callgate.OutcomeUnknown {
			t.Errorf("Act = %+v, want unknown: the write may have run", res)
		}
	})
}

// halfStore fails one of its two writes and lets the other through.
type halfStore struct {
	*store
	noPut, noDelete bool
}

func (s *halfStore) PutDisable(ctx context.Context, gate string, r callgate.Record) error {
	if s.noPut {
		return errBusy
	}
	return s.store.PutDisable(ctx, gate, r)
}

func (s *halfStore) DeleteDisable(ctx context.Context, gate, fp string) error {
	if s.noDelete {
		return errBusy
	}
	return s.store.DeleteDisable(ctx, gate, fp)
}

// At the limit of 64 records the new one is stored before the oldest goes, so a save
// that fails loses neither.
func TestDisable_atTheLimitLosesNoRecord(t *testing.T) {
	for name, c := range map[string]struct {
		st     halfStore
		oldest bool // the oldest is still there
		newest bool
	}{
		"both writes work":       {halfStore{}, false, true},
		"the new one fails":      {halfStore{noPut: true}, true, false},
		"the oldest will not go": {halfStore{noDelete: true}, true, true},
	} {
		inBubble(t, name, func(t *testing.T) {
			c.st.store = newStore()
			for i := range 64 {
				c.st.recs[service] = append(c.st.recs[service], callgate.Record{At: time.Now().Add(time.Duration(i-64) * time.Hour), Fingerprint: "fp:old-" + strconv.Itoa(i), Reason: callgate.DisableRefused})
			}
			g := newGate(t, c.st.store, func(cfg *callgate.Config) { cfg.Disables = &c.st })
			b := g.Bind(t.Context(), secret("key-a"))
			_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
			fps := c.st.fingerprints(service)
			if oldest, newest := slices.Contains(fps, "fp:old-0"), slices.Contains(fps, "fp:key-a"); oldest != c.oldest || newest != c.newest || !slices.Contains(fps, "fp:old-1") {
				t.Errorf("%d records, the oldest there: %v, want %v; the new one: %v, want %v", len(fps), oldest, c.oldest, newest, c.newest)
			}
			if s := g.State(); s.Health != callgate.HealthDisabled || strings.HasSuffix(s.Reason, "(not stored)") == c.newest {
				t.Errorf("State = %+v, want it off, and stored: %v", s, c.newest)
			}
		})
	}
}

// asking is a log handler that asks the gate for its state and forgets a key, which
// takes the lock of the records, for each line.
type asking struct {
	slog.Handler
	t *testing.T
	g *callgate.Gate
	n int
}

func (h *asking) Handle(ctx context.Context, r slog.Record) error {
	h.n++
	_ = h.g.State()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := h.g.Forget(ctx, secret("key-z")); errors.Is(err, context.DeadlineExceeded) {
		h.t.Errorf("the lock of the records is held while this line is logged: %s", r.Message)
	}
	return h.Handler.Handle(ctx, r)
}

// A line is logged with no lock held, so what reads it may ask the gate.
func TestLines_areLoggedWithoutALock(t *testing.T) {
	st := newStore()
	h := &asking{Handler: slog.NewTextHandler(io.Discard, nil), t: t}
	g := newGate(t, st, func(c *callgate.Config) { c.Logger = slog.New(h) })
	h.g = g
	b := g.Bind(t.Context(), secret("key-a"))
	st.fault(&st.putErr, errBusy)
	_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
	st.fault(&st.readErr, errBusy)
	_ = g.Bind(t.Context(), secret("key-b"))
	if h.n != 2 {
		t.Errorf("%d lines, want the failed save and the failed read", h.n)
	}
}

// A connection test that passes after its gate was removed leaves the records alone that
// the next gate of that key wrote.
func TestProbe_ofARemovedGateLeavesTheNextOnesRecord(t *testing.T) {
	inBubble(t, "removed and added again", func(t *testing.T) {
		st := newStore()
		var s callgate.Set
		old, _ := add(t, &s, st, "user:1", nil)
		cleared, err := old.Probe(t.Context(), secret("key-a"), func(ctx context.Context) error {
			s.Remove("user:1")
			next, _ := add(t, &s, st, "user:1", nil)
			_ = next.Bind(ctx, secret("key-a")).Call(ctx, callgate.Person, returns(attributedRefused()))
			return nil
		})
		if fps := st.fingerprints(service + "/user:1"); cleared || err != nil || len(fps) != 1 {
			t.Errorf("Probe = %v, %v and the records are %v, want nothing cleared and the next gate's record kept", cleared, err, fps)
		}
	})
}
