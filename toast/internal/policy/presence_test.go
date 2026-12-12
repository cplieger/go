package policy

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)

func TestLooking(t *testing.T) {
	looking := func(at time.Time) Client { return Client{At: at, LastLooking: at, Looking: true} }
	cases := []struct {
		name    string
		clients []Client
		want    bool
	}{
		{name: "no page", want: false},
		{name: "a looking report 29 s old", clients: []Client{looking(t0.Add(-29 * time.Second))}, want: true},
		{name: "a looking report 30 s old", clients: []Client{looking(t0.Add(-LookWindow))}, want: false},
		{
			name:    "a hidden report after a looking one",
			clients: []Client{{At: t0.Add(-time.Second), LastLooking: t0.Add(-5 * time.Second)}},
			want:    false,
		},
		{
			name:    "one of two pages looking",
			clients: []Client{{At: t0.Add(-time.Second)}, looking(t0.Add(-10 * time.Second))},
			want:    true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Looking(c.clients, t0); got != c.want {
				t.Errorf("Looking() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestLastLooking(t *testing.T) {
	clients := []Client{
		{At: t0, LastLooking: t0.Add(-20 * time.Second)},
		{At: t0, LastLooking: t0.Add(-5 * time.Second)},
		{At: t0},
	}
	if got, want := LastLooking(clients), t0.Add(-5*time.Second); !got.Equal(want) {
		t.Errorf("LastLooking() = %v, want %v", got, want)
	}
	if got := LastLooking(nil); !got.IsZero() {
		t.Errorf("LastLooking(nil) = %v, want zero", got)
	}
}

func TestHoldEnd(t *testing.T) {
	longAgo := t0.Add(-time.Hour)
	cases := []struct {
		name                      string
		lastLooking, start, wantT time.Time
	}{
		{name: "30 s after the last looking report", lastLooking: t0.Add(-10 * time.Second), start: longAgo, wantT: t0.Add(20 * time.Second)},
		{name: "away for longer than the hold", lastLooking: t0.Add(-time.Minute), start: longAgo, wantT: t0.Add(-30 * time.Second)},
		{name: "never looked", start: longAgo, wantT: longAgo.Add(LookWindow)},
		{name: "after a restart", lastLooking: longAgo, start: t0.Add(-5 * time.Second), wantT: t0.Add(25 * time.Second)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HoldEnd(c.lastLooking, c.start); !got.Equal(c.wantT) {
				t.Errorf("HoldEnd() = %v, want %v", got, c.wantT)
			}
		})
	}
}

func TestHeldUntil(t *testing.T) {
	t.Run("a stored hold past the restart's", func(t *testing.T) {
		hold := t0.Add(time.Minute)
		if got := HeldUntil(hold, t0); !got.Equal(hold) {
			t.Errorf("HeldUntil() = %v, want %v", got, hold)
		}
	})
	t.Run("an overdue stored hold", func(t *testing.T) {
		if got, want := HeldUntil(t0.Add(-time.Hour), t0), t0.Add(LookWindow); !got.Equal(want) {
			t.Errorf("HeldUntil() = %v, want %v", got, want)
		}
	})
}
