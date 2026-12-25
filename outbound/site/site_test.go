package site

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

// send sends one request that takes d and teaches a.
func send(t *testing.T, s *Site, d time.Duration, a Answer) {
	t.Helper()
	turn, err := s.Enter(t.Context())
	if err != nil {
		t.Fatalf("Enter = %v", err)
	}
	time.Sleep(d)
	turn.End(a)
}

// try is the code of a request that is held back and for how long, "" for one
// that may go.
func try(t *testing.T, s *Site) (string, time.Duration) {
	t.Helper()
	turn, err := s.Enter(t.Context())
	if err == nil {
		turn.End(Answer{})
		return "", 0
	}
	e, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("Enter = %v, want an *Error", err)
	}
	if e.Code == Stopped {
		return e.Code, 0
	}
	return e.Code, time.Until(e.Until)
}

func TestTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Config{Name: "x", Every: 2 * time.Second, AtOnce: 2, Log: quiet})
		send(t, s, 0, Answer{Kind: Good})
		time.Sleep(2 * time.Second)
		begin := time.Now()
		started := make(chan string, 6)
		enter := func(name string, ctx context.Context) {
			go func() {
				turn, err := s.Enter(ctx)
				if err != nil {
					t.Errorf("%s: %v", name, err)
					return
				}
				started <- name + " " + time.Since(begin).String()
				time.Sleep(5 * time.Second)
				turn.End(Answer{Kind: Good})
			}()
			synctest.Wait()
		}
		for _, name := range []string{"job1", "job2", "job3"} {
			enter(name, t.Context())
		}
		enter("person", First(t.Context()))
		time.Sleep(time.Minute)
		synctest.Wait()
		close(started)
		var got []string
		for one := range started {
			got = append(got, one)
		}
		// Two seconds apart, two at once for five seconds, the person first.
		if want := "job1 0s, person 2s, job2 5s, job3 7s"; strings.Join(got, ", ") != want {
			t.Errorf("started %q, want %q", strings.Join(got, ", "), want)
		}
	})
}

func TestCancelledInLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Config{Name: "x", AtOnce: 1, Log: quiet})
		turn, _ := s.Enter(t.Context())
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.Enter(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Enter = %v, want the end of its context", err)
		}
		turn.End(Answer{})
		turn.End(Answer{}) // counts once
		if s.running != 0 || len(s.waiting[1]) != 0 {
			t.Errorf("running %d, waiting %d; want none", s.running, len(s.waiting[1]))
		}
	})
}

func TestTooMany(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Config{Name: "x", Log: quiet})
		send(t, s, 0, Answer{Kind: Good})
		// Two requests on their way learn of the same trouble: one silence.
		one, _ := s.Enter(t.Context())
		two, _ := s.Enter(t.Context())
		one.End(Answer{Kind: TooMany})
		two.End(Answer{Kind: TooMany})
		begin := time.Now()
		var waits []time.Duration
		for range 5 {
			_, wait := try(t, s)
			if wait == 0 { // within its patience it waited and went
				wait = time.Since(begin)
			}
			waits = append(waits, wait)
			time.Sleep(wait)
			send(t, s, 0, Answer{Kind: TooMany})
			begin = time.Now()
		}
		for i, want := range []int{1, 2, 4, 8, 15} {
			if waits[i] != time.Duration(want)*time.Minute {
				t.Errorf("silences = %v, want 1, 2, 4, 8, 15 minutes", waits)
				break
			}
		}
		time.Sleep(15 * time.Minute)
		send(t, s, 0, Answer{Kind: Good})
		send(t, s, 0, Answer{Kind: TooMany})
		if got := time.Until(s.State().Until); got != time.Minute {
			t.Errorf("silence after a success = %v, want a minute again", got)
		}
	})
}

func TestToldToWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Config{Name: "x", AtOnce: 1, Patience: 10 * time.Second, Log: quiet})
		send(t, s, 0, Answer{Kind: Good, Wait: 10 * time.Second})
		begin := time.Now()
		send(t, s, 0, Answer{})
		if got := time.Since(begin); got != 10*time.Second {
			t.Errorf("waited %v, want the ten seconds the site asked for", got)
		}
		// Who is in line already hears of a long silence at once.
		turn, _ := s.Enter(t.Context())
		failed := make(chan error, 1)
		go func() {
			_, err := s.Enter(t.Context())
			failed <- err
		}()
		synctest.Wait()
		turn.End(Answer{Kind: TooMany, Wait: 1000 * time.Hour})
		if e, ok := errors.AsType[*Error](<-failed); !ok || e.Code != Waits || time.Until(e.Until) != 24*time.Hour {
			t.Errorf("in line: %v, want a silence of a day, no longer", e)
		}
		// A request with an earlier end of its own does not wait for nothing.
		s = New(Config{Name: "x", Log: quiet})
		send(t, s, 0, Answer{Kind: TooMany, Wait: 30 * time.Second})
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		begin = time.Now()
		if _, err := s.Enter(ctx); time.Since(begin) != 0 || err == nil || !strings.Contains(err.Error(), "x asked for silence until 2000-") {
			t.Errorf("Enter = %v after %v, want no wait", err, time.Since(begin))
		}
	})
}

func TestRefusedKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		saved := State{}
		c := Config{Name: "x", Refusals: 3, KeyID: "v1", Log: quiet, Save: func(st State) error { saved = st; return nil }}
		s := New(c)
		refused := func() { t.Helper(); send(t, s, 0, Answer{Kind: Refused}) }
		refused()
		refused()
		send(t, s, 0, Answer{Kind: Good})
		refused()
		refused()
		send(t, s, 0, Answer{Kind: Other})
		if saved.Refusals != 2 {
			t.Errorf("saved %+v, want both refusals", saved)
		}
		refused()
		if got, _ := try(t, s); got != Stopped || !saved.Stopped {
			t.Fatalf("after three in a row: %q, saved %+v; want it stopped", got, saved)
		}
		// Saved, it counts for the same key only.
		for _, tt := range []struct{ key, want string }{{"v1", Stopped}, {"v2", ""}, {"", ""}} {
			next := c
			next.KeyID, next.State, next.Save = tt.key, saved, nil
			if got, _ := try(t, New(next)); got != tt.want {
				t.Errorf("after a restart with key %q: %q, want %q", tt.key, got, tt.want)
			}
		}
		// A new key gets one chance until it was taken.
		s.Restart("v2")
		if got, _ := try(t, s); got != "" || saved.Stopped || saved.KeyID != "v2" {
			t.Errorf("new key: %q, saved %+v; want it to go on", got, saved)
		}
		refused()
		if got, _ := try(t, s); got != Stopped {
			t.Errorf("new key refused once: %q, want it stopped", got)
		}
	})
}

// However many ask at once, the site sees no refusal more than allowed.
func TestWrongKeyInACrowd(t *testing.T) {
	for _, limit := range []int{1, 3} {
		synctest.Test(t, func(t *testing.T) {
			s := New(Config{Name: "x", Refusals: limit, Log: quiet})
			var seen atomic.Int64
			for range 20 {
				go func() {
					turn, err := s.Enter(t.Context())
					if err != nil {
						return
					}
					seen.Add(1)
					time.Sleep(time.Second)
					turn.End(Answer{Kind: Refused})
				}()
			}
			time.Sleep(time.Minute)
			if seen.Load() != int64(limit) {
				t.Errorf("the site saw %d refused logins, want %d", seen.Load(), limit)
			}
		})
	}
}

// An answer to a request with the old key says nothing about the new one.
func TestLateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Config{Name: "x", KeyID: "v1", AtOnce: 2, Log: quiet})
		send(t, s, 0, Answer{Kind: Good})
		old, _ := s.Enter(t.Context())
		s.Restart("v2")
		old.End(Answer{Kind: Refused})
		if got, _ := try(t, s); got != "" {
			t.Errorf("after a refusal of the old key: %q, want the new one tried", got)
		}
	})
}

// A request that was counted yesterday and never sent takes nothing off
// today's count.
func TestGivenBackTomorrow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Config{Name: "x", Max: 5, Log: quiet})
		send(t, s, 0, Answer{Kind: Good})
		turn, _ := s.Enter(t.Context())
		time.Sleep(25 * time.Hour)
		send(t, s, 0, Answer{Kind: Good})
		turn.leave(false)
		if got := s.State().Used; got != 1 {
			t.Errorf("used today = %d, want 1", got)
		}
	})
}

func TestUsedUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var saves []State
		c := Config{Name: "x", Max: 3, Log: quiet, Save: func(st State) error { saves = append(saves, st); return nil }}
		s := New(c)
		for range 3 {
			send(t, s, time.Second, Answer{Kind: Good})
		}
		if got, wait := try(t, s); got != UsedUp || wait != 24*time.Hour-3*time.Second {
			t.Errorf("fourth: %q for %v, want %q for the rest of the day", got, wait, UsedUp)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(saves) != 1 || saves[0].Used != 3 {
			t.Fatalf("saves = %+v, want one with all three", saves)
		}
		b, _ := json.Marshal(saves[0])
		c.State = State{}
		if err := json.Unmarshal(b, &c.State); err != nil {
			t.Fatal(err)
		}
		if got, _ := try(t, New(c)); got != UsedUp {
			t.Errorf("after a restart: %q, want %q", got, UsedUp)
		}
		s.SetPace(Pace{Max: 4})
		if got, _ := try(t, s); got != "" {
			t.Errorf("with a higher number: %q, want it to go", got)
		}
		time.Sleep(24 * time.Hour)
		if got := s.State().Used; got != 0 {
			t.Errorf("used on the next day = %d, want 0", got)
		}
		// A clock that was wrong when the state was saved locks nobody out.
		c.State = State{Until: time.Now().AddDate(1, 0, 0), Since: time.Now().AddDate(1, 0, 0), Used: 3}
		if got, _ := try(t, New(c)); got != "" {
			t.Errorf("state from the future: %q, want it forgotten", got)
		}
	})
}

func TestSaveFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		s := New(Config{Name: "x", Log: slog.New(slog.NewTextHandler(&out, nil)), Save: func(State) error { return errors.New("disk full") }})
		send(t, s, 0, Answer{Kind: Refused})
		if got, _ := try(t, s); got != Stopped {
			t.Errorf("Enter = %q, want it stopped although nothing was saved", got)
		}
		if log := out.String(); !strings.Contains(log, "refused the key") || !strings.Contains(log, "disk full") {
			t.Errorf("log = %q, want both told", log)
		}
	})
}
