package callgate_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient"
)

// githubWrites is forge-scout's write cap: 400 an hour and 60 a minute.
func githubWrites(ws *writeStore) func(*callgate.Config) {
	return func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}, {Limit: 60, Window: time.Minute}}}
	}
}

// capped is a gate over ws with windows, the binding and the wrapped
// transport.
func capped(t *testing.T, ws *writeStore, windows ...callgate.WriteWindow) (*callgate.Gate, *callgate.Binding, http.RoundTripper, *upstream) {
	t.Helper()
	u := &upstream{}
	g := newGate(t, newStore(), func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: ws, Windows: windows}
	})
	return g, g.Bind(secret("key-a")), g.Wrap(u), u
}

// write reserves one unit and sends one POST through rt under it.
func write(t *testing.T, g *callgate.Gate, b *callgate.Binding, rt http.RoundTripper) error {
	t.Helper()
	r, err := g.Reserve(t.Context(), 1)
	if err != nil {
		return err
	}
	defer r.Release()
	return b.Call(callgate.WithReservation(t.Context(), r), callgate.Person, func(ctx context.Context) error {
		return send(ctx, rt, http.MethodPost, "", nil)
	})
}

func TestWriteCapCommitsBeforeSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		var counted []int
		probe := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			counted = append(counted, len(ws.writes()))
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		})
		g := newGate(t, newStore(), githubWrites(ws))
		b := g.Bind(secret("key-a"))
		rt := g.Wrap(probe)
		for range 3 {
			if err := write(t, g, b, rt); err != nil {
				t.Fatalf("a write under the cap: %v", err)
			}
		}
		if want := []int{1, 2, 3}; len(counted) != 3 || counted[0] != want[0] || counted[1] != want[1] || counted[2] != want[2] {
			t.Errorf("writes counted when each request was sent = %v, want %v", counted, want)
		}
	})
}

func TestWriteCapFailingCommitSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{addErr: errBusy}
		g, b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 400, Window: time.Hour})
		refusal(t, write(t, g, b, rt), "store_unavailable")
		if got := u.sends(); len(got) != 0 {
			t.Errorf("a write whose commit failed was sent %d times", len(got))
		}
	})
}

func TestWriteUnreserved(t *testing.T) {
	inBubble(t, "no_reservation", func(t *testing.T) {
		ws := &writeStore{}
		_, b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 400, Window: time.Hour})
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, rt, http.MethodPost, "", nil)
		})
		refusal(t, err, "write_unreserved")
		if len(u.sends()) != 0 || len(ws.writes()) != 0 {
			t.Errorf("an unreserved write: sent %d, counted %d; want neither", len(u.sends()), len(ws.writes()))
		}
	})
	inBubble(t, "read_needs_none", func(t *testing.T) {
		_, b, rt, u := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 400, Window: time.Hour})
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace} {
			if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return send(ctx, rt, m, "", nil) }); err != nil {
				t.Errorf("a %s with no reservation: %v; want it sent", m, err)
			}
		}
		if len(u.sends()) != 4 {
			t.Errorf("sent %d reads, want 4", len(u.sends()))
		}
	})
	inBubble(t, "mutates_decides", func(t *testing.T) {
		ws := &writeStore{}
		u := &upstream{}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}}, Mutates: func(r *http.Request) bool { return r.Header.Get("X-Pool") == "write" }}
		})
		rt := g.Wrap(u)
		b := g.Bind(secret("key-a"))
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return send(ctx, rt, http.MethodPost, "read", nil) }); err != nil {
			t.Errorf("a POST Mutates does not mark: %v; want it sent uncounted", err)
		}
		refusal(t, b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return send(ctx, rt, http.MethodGet, "write", nil) }), "write_unreserved")
		if len(ws.writes()) != 0 {
			t.Errorf("counted %d writes, want 0", len(ws.writes()))
		}
	})
}

func TestSpentReservationRefusesExtraWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		var sent atomic.Int32
		first := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		})
		g := newGate(t, newStore(), githubWrites(ws))
		retry := httpclient.NewRetryRoundTripper(g.Wrap(first), httpclient.TransportConfig{MaxAttempts: 3, BaseDelay: time.Second})
		b := g.Bind(secret("key-a"))
		r, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		err = b.Call(callgate.WithReservation(t.Context(), r), callgate.Person, func(ctx context.Context) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/", http.NoBody)
			if err != nil {
				return err
			}
			req.Header.Set("Idempotency-Key", "k1")
			resp, err := retry.RoundTrip(req)
			if err != nil {
				return err
			}
			return resp.Body.Close()
		})
		refusal(t, err, "write_unreserved")
		if n := sent.Load(); n != 1 {
			t.Errorf("the keyed write was sent %d times on one reserved unit, want 1", n)
		}
		if n := len(ws.writes()); n != 1 {
			t.Errorf("counted %d writes, want 1", n)
		}
	})
}

func TestWriteCapNeverOverReserves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), githubWrites(ws))
		b := g.Bind(secret("key-a"))
		rt := g.Wrap(&upstream{})
		var ok, capped atomic.Int32
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				err := write(t, g, b, rt)
				switch re, isRefusal := errors.AsType[*callgate.RefusedError](err); {
				case err == nil:
					ok.Add(1)
				case isRefusal && re.Code == "write_cap_reached":
					capped.Add(1)
				default:
					t.Errorf("a write answered %v", err)
				}
			})
		}
		wg.Wait()
		if ok.Load() != 60 || capped.Load() != 4 {
			t.Errorf("64 writes at once: %d sent, %d refused; want 60 and 4 (the minute window)", ok.Load(), capped.Load())
		}
		if n := len(ws.writes()); n != 60 {
			t.Errorf("counted %d writes, want 60", n)
		}
	})
}

func TestWriteCapHeldUnitsCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, _, _, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 3, Window: time.Hour})
		held, err := g.Reserve(t.Context(), 2)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.Reserve(t.Context(), 2); err == nil {
			t.Error("a reservation past the units already held was taken")
		}
		if r, err := g.Reserve(t.Context(), 1); err != nil {
			t.Errorf("the one unit left: %v", err)
		} else {
			r.Release()
		}
		held.Release()
		if r, err := g.Reserve(t.Context(), 3); err != nil {
			t.Errorf("after Release the whole window: %v", err)
		} else {
			r.Release()
		}
	})
}

func TestWriteCapMinuteWindow(t *testing.T) {
	inBubble(t, "fits_hour_not_minute", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), githubWrites(ws))
		b := g.Bind(secret("key-a"))
		rt := g.Wrap(&upstream{})
		start := time.Now()
		for i := range 60 {
			if i > 0 {
				time.Sleep(time.Second)
			}
			if err := write(t, g, b, rt); err != nil {
				t.Fatalf("write %d: %v", i+1, err)
			}
		}
		_, err := g.Reserve(t.Context(), 1)
		refusedUntil(t, err, "write_cap_reached", start.Add(time.Minute))
	})
	inBubble(t, "fits_neither", func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 3, Window: time.Hour}, callgate.WriteWindow{Limit: 2, Window: time.Minute})
		start := time.Now()
		for _, at := range []time.Duration{0, 59*time.Minute + 10*time.Second, 59*time.Minute + 20*time.Second} {
			time.Sleep(time.Until(start.Add(at)))
			if err := write(t, g, b, rt); err != nil {
				t.Fatalf("write at %v: %v", at, err)
			}
		}
		time.Sleep(10 * time.Second)
		// The hour window fits again at 1h, when the first write leaves it,
		// and the minute window at 1h0m10s: the later of the two.
		_, err := g.Reserve(t.Context(), 1)
		refusedUntil(t, err, "write_cap_reached", start.Add(time.Hour+10*time.Second))
	})
	inBubble(t, "reservation_deadline_sooner", func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		start := time.Now()
		if err := write(t, g, b, rt); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithDeadline(t.Context(), start.Add(10*time.Minute))
		defer cancel()
		if _, err := g.Reserve(ctx, 1); err != nil {
			t.Fatal(err)
		}
		_, err := g.Reserve(t.Context(), 1)
		refusedUntil(t, err, "write_cap_reached", start.Add(10*time.Minute))
		time.Sleep(10 * time.Minute)
		if r, err := g.Reserve(t.Context(), 1); err != nil {
			t.Errorf("after the held reservation's deadline: %v; want its unit back", err)
		} else {
			r.Release()
		}
	})
}

func TestWriteCapSurvivesReopen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		for range 2 {
			if err := write(t, g, b, rt); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(30 * time.Minute)
		again, _, _, _ := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		if _, err := again.Reserve(t.Context(), 1); err == nil {
			t.Error("a gate over the same store inside the hour forgot the count")
		}
	})
}

func TestReleaseWritesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g, _, _, _ := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		r, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		r.Release()
		r.Release()
		if n := len(ws.writes()); n != 0 {
			t.Errorf("Release counted %d writes", n)
		}
		if r, err := g.Reserve(t.Context(), 1); err != nil {
			t.Errorf("after Release: %v", err)
		} else {
			r.Release()
		}
	})
}

func TestPruneKeepsLongestWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 400, Window: time.Hour}, callgate.WriteWindow{Limit: 60, Window: time.Minute})
		start := time.Now()
		for _, at := range []time.Duration{0, 30 * time.Minute, 90 * time.Minute} {
			time.Sleep(time.Until(start.Add(at)))
			if err := write(t, g, b, rt); err != nil {
				t.Fatal(err)
			}
		}
		r, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		r.Release()
		got := ws.writes()
		if len(got) != 2 || !got[0].Equal(start.Add(30*time.Minute)) || !got[1].Equal(start.Add(90*time.Minute)) {
			t.Errorf("writes kept = %v, want those at 30m and 90m (inside the hour)", got)
		}
	})
}

func TestReserveRefusesWithoutWriteCap(t *testing.T) {
	g := newGate(t, newStore())
	if r, err := g.Reserve(t.Context(), 1); err == nil || r != nil {
		t.Errorf("Reserve on a gate with no write cap = %v, %v; want an error", r, err)
	}
	capped := newGateCapped(t)
	if r, err := capped.Reserve(t.Context(), 0); err == nil || r != nil {
		t.Errorf("Reserve(0) = %v, %v; want an error", r, err)
	}
	r, err := capped.Reserve(t.Context(), 1)
	if err != nil || r == nil {
		t.Fatalf("Reserve(1) under the cap = %v, %v; want a reservation", r, err)
	}
	r.Release()
}

func newGateCapped(t *testing.T) *callgate.Gate {
	t.Helper()
	return newGate(t, newStore(), githubWrites(&writeStore{}))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// writeUnder sends one POST through rt under r.
func writeUnder(t *testing.T, b *callgate.Binding, rt http.RoundTripper, r *callgate.Reservation) error {
	t.Helper()
	return b.Call(callgate.WithReservation(t.Context(), r), callgate.Person, func(ctx context.Context) error {
		return send(ctx, rt, http.MethodPost, "", nil)
	})
}

func TestWriteCapUntilWhenSeveralMustLeave(t *testing.T) {
	inBubble(t, "second_oldest", func(t *testing.T) {
		g, b, rt, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 3, Window: time.Hour})
		start := time.Now()
		for _, at := range []time.Duration{0, 10 * time.Minute, 20 * time.Minute} {
			time.Sleep(time.Until(start.Add(at)))
			if err := write(t, g, b, rt); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(10 * time.Minute)
		// Two units fit once the writes at 0 and 10m have left the hour.
		_, err := g.Reserve(t.Context(), 2)
		refusedUntil(t, err, "write_cap_reached", start.Add(time.Hour+10*time.Minute))
	})
	inBubble(t, "same_instant", func(t *testing.T) {
		g, b, rt, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 3, Window: time.Hour})
		start := time.Now()
		for range 2 {
			if err := write(t, g, b, rt); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(10 * time.Minute)
		if err := write(t, g, b, rt); err != nil {
			t.Fatal(err)
		}
		_, err := g.Reserve(t.Context(), 2)
		refusedUntil(t, err, "write_cap_reached", start.Add(time.Hour))
	})
	inBubble(t, "write_then_deadline", func(t *testing.T) {
		g, b, rt, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		start := time.Now()
		if err := write(t, g, b, rt); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithDeadline(t.Context(), start.Add(2*time.Hour))
		defer cancel()
		if _, err := g.Reserve(ctx, 1); err != nil {
			t.Fatal(err)
		}
		// The write leaves at 1h and the held unit comes back at 2h: two
		// units fit only then.
		_, err := g.Reserve(t.Context(), 2)
		refusedUntil(t, err, "write_cap_reached", start.Add(2*time.Hour))
	})
	inBubble(t, "held_without_deadline", func(t *testing.T) {
		g, _, _, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		if _, err := g.Reserve(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
		_, err := g.Reserve(t.Context(), 1)
		if re := refusal(t, err, "write_cap_reached"); !re.Until.IsZero() {
			t.Errorf("Until = %v, want zero: only a reservation with no deadline holds the room", re.Until)
		}
	})
	inBubble(t, "one_window_unknown", func(t *testing.T) {
		g, b, rt, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 2, Window: time.Hour}, callgate.WriteWindow{Limit: 1, Window: time.Minute})
		if err := write(t, g, b, rt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		if _, err := g.Reserve(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		// The hour fits again at 1h, but the minute window stays full for as
		// long as the held unit with no deadline runs.
		_, err := g.Reserve(t.Context(), 1)
		if re := refusal(t, err, "write_cap_reached"); !re.Until.IsZero() {
			t.Errorf("Until = %v, want zero: one refusing window has no known moment", re.Until)
		}
	})
}

func TestReserveErrors(t *testing.T) {
	inBubble(t, "above_a_limit", func(t *testing.T) {
		g := newGateCapped(t)
		r, err := g.Reserve(t.Context(), 61)
		if r != nil || err == nil {
			t.Fatalf("Reserve(61) under a minute window of 60 = %v, %v; want an error", r, err)
		}
		if _, ok := errors.AsType[*callgate.RefusedError](err); ok {
			t.Errorf("Reserve(61) = %v; want an error, not a refusal it could wait out", err)
		}
	})
	inBubble(t, "context_ended", func(t *testing.T) {
		g := newGateCapped(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if r, err := g.Reserve(ctx, 1); r != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("Reserve on an ended context = %v, %v; want context.Canceled", r, err)
		}
	})
	inBubble(t, "store_unreadable", func(t *testing.T) {
		ws := &writeStore{}
		g, _, _, _ := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		ws.fail(nil, errBusy, nil)
		_, err := g.Reserve(t.Context(), 1)
		refusal(t, err, "store_unavailable")
		if !errors.Is(err, errBusy) {
			t.Errorf("err = %v, want it to wrap the store's error", err)
		}
		ws.fail(nil, nil, nil)
		if r, err := g.Reserve(t.Context(), 1); err != nil {
			t.Errorf("after the store recovered: %v; want the refused reservation to hold nothing", err)
		} else {
			r.Release()
		}
	})
	inBubble(t, "prune_failure_logged", func(t *testing.T) {
		ws := &writeStore{}
		logs, buf := logTo()
		g := newGate(t, newStore(), logs, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
		})
		ws.fail(nil, nil, errBusy)
		r, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatalf("Reserve with a failing prune: %v; want the reservation", err)
		}
		r.Release()
		if !strings.Contains(buf.String(), "level=ERROR") || !strings.Contains(buf.String(), errBusy.Error()) {
			t.Errorf("logs = %q, want the prune failure at ERROR", buf.String())
		}
	})
}

func TestWriteUnreservedReservationGone(t *testing.T) {
	inBubble(t, "released", func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		r, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		r.Release()
		refusal(t, writeUnder(t, b, rt, r), "write_unreserved")
		if len(u.sends()) != 0 || len(ws.writes()) != 0 {
			t.Errorf("a write under a released reservation: sent %d, counted %d; want neither", len(u.sends()), len(ws.writes()))
		}
	})
	inBubble(t, "context_ended", func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		ctx, cancel := context.WithCancel(t.Context())
		r, err := g.Reserve(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		refusal(t, writeUnder(t, b, rt, r), "write_unreserved")
		if len(u.sends()) != 0 {
			t.Errorf("a write under an ended reservation was sent %d times", len(u.sends()))
		}
		if again, err := g.Reserve(t.Context(), 1); err != nil {
			t.Errorf("after the reservation's context ended: %v; want its unit back", err)
		} else {
			again.Release()
		}
	})
	inBubble(t, "another_gate", func(t *testing.T) {
		ws := &writeStore{}
		_, b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		other, _, _, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		r, err := other.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Release()
		refusal(t, writeUnder(t, b, rt, r), "write_unreserved")
		if len(u.sends()) != 0 || len(ws.writes()) != 0 {
			t.Errorf("a write under another gate's reservation: sent %d, counted %d; want neither", len(u.sends()), len(ws.writes()))
		}
	})
}

func TestWriteCapFailingCommitKeepsUnit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g, b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		r, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Release()
		ws.fail(errBusy, nil, nil)
		err = writeUnder(t, b, rt, r)
		refusal(t, err, "store_unavailable")
		if !errors.Is(err, errBusy) {
			t.Errorf("err = %v, want it to wrap the store's error", err)
		}
		ws.fail(nil, nil, nil)
		if err := writeUnder(t, b, rt, r); err != nil {
			t.Errorf("the reservation's unit after a failed commit: %v; want the write sent", err)
		}
		if len(u.sends()) != 1 || len(ws.writes()) != 1 {
			t.Errorf("sent %d, counted %d; want 1 and 1", len(u.sends()), len(ws.writes()))
		}
	})
}

func TestReleaseKeepsOtherReservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, _, _, _ := capped(t, &writeStore{}, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		first, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		second, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer second.Release()
		first.Release()
		third, err := g.Reserve(t.Context(), 1)
		if err != nil {
			t.Fatalf("the unit Release gave back: %v", err)
		}
		defer third.Release()
		if _, err := g.Reserve(t.Context(), 1); err == nil {
			t.Error("a unit was taken while two reservations hold the window's 2: Release dropped another reservation")
		}
	})
}

// sentThenRefused is a gate whose keyed write is answered by first once and
// whose retry finds its one reserved unit spent, with the action's fn.
func sentThenRefused(t *testing.T, first roundTripFunc) (*callgate.Binding, *callgate.Reservation, func(context.Context) error) {
	t.Helper()
	g := newGate(t, newStore(), writesBy, githubWrites(&writeStore{}))
	retry := httpclient.NewRetryRoundTripper(g.Wrap(first), httpclient.TransportConfig{MaxAttempts: 3, BaseDelay: time.Second})
	r, err := g.Reserve(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	fn := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/", http.NoBody)
		if err != nil {
			return err
		}
		req.Header.Set("X-Write", "write")
		req.Header.Set("Idempotency-Key", "k1")
		resp, err := retry.RoundTrip(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	return g.Bind(secret("key-a")), r, fn
}

// cut is an attempt the connection reset before any answer.
func cut(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
}

// status is an attempt answered code.
func status(code int) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
}

// TestRefusedRetryAfterSentWrite: a write sent once and then refused on its
// retry may have run. The gate learns the sent attempt from its own answer,
// or as Transient when it got none, never from its own refusal.
func TestRefusedRetryAfterSentWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  roundTripFunc
		cooled bool
	}{
		{"cut", cut, true},
		{"answered_503", status(http.StatusServiceUnavailable), true},
	} {
		inBubble(t, tc.name+"/act_is_unknown", func(t *testing.T) {
			b, r, fn := sentThenRefused(t, tc.first)
			res := b.Act(callgate.WithReservation(t.Context(), r), callgate.Person, fn)
			if res.Outcome != callgate.OutcomeUnknown {
				t.Errorf("Act = %+v, want OutcomeUnknown for a write sent before its retry was refused", res)
			}
			refusal(t, res.Err, "write_unreserved")
		})
		inBubble(t, tc.name+"/call_learns", func(t *testing.T) {
			b, r, fn := sentThenRefused(t, tc.first)
			for range 4 {
				_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
			}
			_ = b.Call(callgate.WithReservation(t.Context(), r), callgate.Person, fn)
			if called, err := ran(t, b, callgate.Background); called == tc.cooled {
				t.Errorf("Background after four transients and a sent write refused on retry: ran %v, err %v; want cooled %v", called, err, tc.cooled)
			}
		})
	}
}

// TestRefusedRetryAfterRateLimit: a 429 on one pool, learned when the gate
// refuses its retry, holds that pool alone for its own Retry-After.
func TestRefusedRetryAfterRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.PoolOf = poolOf
			c.TimeCap = &callgate.TimeCap{Window: time.Hour, PoolCap: map[string]time.Duration{"download": time.Second}}
		})
		b := g.Bind(secret("key-a"))
		rt := httpclient.NewRetryRoundTripper(g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if poolOf(r) != "download" {
				return status(http.StatusOK)(r)
			}
			time.Sleep(time.Second)
			resp, err := status(http.StatusTooManyRequests)(r)
			resp.Header.Set("Retry-After", "30")
			return resp, err
		})), httpclient.TransportConfig{MaxAttempts: 3, BaseDelay: time.Second})
		refusal(t, b.Call(t.Context(), callgate.Background, attempt(rt, "download", nil)), "upstream_paced")
		want := time.Now().Add(30 * time.Second)
		if err := b.Call(t.Context(), callgate.Person, attempt(rt, "search", nil)); err != nil {
			t.Errorf("a search during the download pool's Retry-After: %v; want it sent", err)
		}
		refusedUntil(t, b.Call(t.Context(), callgate.Person, attempt(rt, "download", nil)), "upstream_held", want)
	})
}

// TestWriteCapCountsByWriteOf: with no Mutates the cap counts an attempt by
// the same write fact Act reads, so the two never disagree; a set Mutates
// stays the cap's own counter.
func TestWriteCapCountsByWriteOf(t *testing.T) {
	window := []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}
	readThenWrite := func(rt http.RoundTripper) func(context.Context) error {
		return func(ctx context.Context) error {
			if err := sendAs(ctx, rt, http.MethodPost, "graphql", "read", nil); err != nil {
				return err
			}
			return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
		}
	}
	for _, by := range []string{"act", "call"} {
		inBubble(t, by+"_read_post_uncounted", func(t *testing.T) {
			ws := &writeStore{}
			g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window}
			})
			b := g.Bind(secret("key-a"))
			u := &upstream{}
			rt := g.Wrap(u)
			r, err := g.Reserve(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Release()
			ctx := callgate.WithReservation(t.Context(), r)
			if by == "act" {
				res := b.Act(ctx, callgate.Person, readThenWrite(rt))
				err = res.Err
			} else {
				err = b.Call(ctx, callgate.Person, readThenWrite(rt))
			}
			if err != nil || len(u.sends()) != 2 || len(ws.writes()) != 1 {
				t.Errorf("err %v, sent %d, counted %d; want both sent and the one write counted", err, len(u.sends()), len(ws.writes()))
			}
		})
	}
	inBubble(t, "safe_method_uncounted", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteOf = func(*http.Request) (bool, bool) { return true, true }
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window}
		})
		u := &upstream{}
		err := g.Bind(secret("key-a")).Call(t.Context(), callgate.Person, attempt(g.Wrap(u), "", nil))
		if err != nil || len(ws.writes()) != 0 {
			t.Errorf("err %v, counted %d; want a GET sent and never counted", err, len(ws.writes()))
		}
	})
	inBubble(t, "unknown_counts_by_method", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: &writeStore{}, Windows: window}
		})
		err := g.Bind(secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, g.Wrap(&upstream{}), http.MethodPost, "", nil)
		})
		refusal(t, err, "write_unreserved")
	})
	inBubble(t, "mutates_set_counts", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window, Mutates: func(*http.Request) bool { return false }}
		})
		u := &upstream{}
		rt := g.Wrap(u)
		res := g.Bind(secret("key-a")).Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
		})
		if res.Outcome != callgate.OutcomeOK || len(u.sends()) != 1 || len(ws.writes()) != 0 {
			t.Errorf("Act = %+v, sent %d, counted %d; want the write sent and Mutates counting none", res, len(u.sends()), len(ws.writes()))
		}
	})
}

// secondStore counts writes the way a store keeping Unix seconds does: a
// write in since's second is counted whatever its nanoseconds. It fails a
// call past the second, so a search that keeps asking ends the test.
type secondStore struct {
	*writeStore
	calls int
}

func (s *secondStore) CountSince(_ context.Context, since time.Time) (int, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls > 2 {
		return 0, time.Time{}, errors.New("CountSince called again on its own answer")
	}
	n, oldest := 0, time.Time{}
	for _, at := range s.at {
		if at.Unix() < since.Unix() {
			continue
		}
		if n == 0 || at.Before(oldest) {
			oldest = at
		}
		n++
	}
	return n, oldest, nil
}

func TestWriteCapCoarseStoreRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ss := &secondStore{writeStore: &writeStore{at: []time.Time{time.Now()}}}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ss, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
		})
		_, err := g.Reserve(t.Context(), 1)
		if re := refusal(t, err, "write_cap_reached"); !re.Until.IsZero() {
			t.Errorf("Until = %v, want zero: a store that still counts the oldest write gives no known moment", re.Until)
		}
		if ss.calls != 2 {
			t.Errorf("CountSince called %d times, want 2: the window, then once past its oldest write", ss.calls)
		}
	})
}

// sharedStore is a store another gate writes to between this gate's two
// counts: its second CountSince first takes a sibling's write made now.
type sharedStore struct {
	*writeStore
	calls int
}

func (s *sharedStore) CountSince(ctx context.Context, since time.Time) (int, time.Time, error) {
	s.calls++
	if s.calls == 2 {
		if err := s.AddWrite(ctx, time.Now()); err != nil {
			return 0, time.Time{}, err
		}
	}
	return s.writeStore.CountSince(ctx, since)
}

func TestWriteCapSharedStoreUntil(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		ss := &sharedStore{writeStore: &writeStore{at: []time.Time{now.Add(-50 * time.Minute), now.Add(-40 * time.Minute)}}}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ss, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
		})
		// The write at now-50m leaves at now+10m, but the sibling's write
		// keeps the count level; the one at now-40m leaves at now+20m.
		_, err := g.Reserve(t.Context(), 1)
		refusedUntil(t, err, "write_cap_reached", now.Add(20*time.Minute))
	})
}
