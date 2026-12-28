package policy

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)

func TestCoalesceAt(t *testing.T) {
	t.Run("a replacement within 2 minutes waits", func(t *testing.T) {
		if got, want := CoalesceAt(t0.Add(-30*time.Second), t0), t0.Add(90*time.Second); !got.Equal(want) {
			t.Errorf("CoalesceAt() = %v, want %v", got, want)
		}
	})
	t.Run("a replacement after 2 minutes goes now", func(t *testing.T) {
		if got := CoalesceAt(t0.Add(-3*time.Minute), t0); !got.Equal(t0) {
			t.Errorf("CoalesceAt() = %v, want %v", got, t0)
		}
	})
	t.Run("a first push goes now", func(t *testing.T) {
		if got := CoalesceAt(time.Time{}, t0); !got.Equal(t0) {
			t.Errorf("CoalesceAt() = %v, want %v", got, t0)
		}
	})
}

func TestRemainingTTL(t *testing.T) {
	cases := []struct {
		name string
		left time.Duration
		want time.Duration
		ok   bool
	}{
		{name: "whole seconds, rounded down", left: 3*time.Hour + 2900*time.Millisecond, want: 3*time.Hour + 2*time.Second, ok: true},
		{name: "one second left", left: time.Second, want: time.Second, ok: true},
		{name: "under one second", left: 900 * time.Millisecond, ok: false},
		{name: "past its end", left: -time.Minute, ok: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := RemainingTTL(t0.Add(c.left), t0)
			if ok != c.ok || (ok && got != c.want) {
				t.Errorf("RemainingTTL(%v left) = %v, %v; want %v, %v", c.left, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestNextAttempt(t *testing.T) {
	week := t0.Add(7 * 24 * time.Hour)
	cases := []struct {
		name  string
		retry Retry
		want  time.Time
		ok    bool
	}{
		{name: "unlocked, after the first", retry: Retry{First: t0, Now: t0, Attempts: 1}, want: t0.Add(2 * time.Second), ok: true},
		{
			name:  "unlocked, after the second",
			retry: Retry{First: t0, Now: t0.Add(2 * time.Second), Attempts: 2}, want: t0.Add(10 * time.Second), ok: true,
		},
		{name: "unlocked, after the third", retry: Retry{First: t0, Now: t0.Add(10 * time.Second), Attempts: 3}, ok: false},
		{
			name:  "unlocked, a Retry-After within the budget",
			retry: Retry{First: t0, Now: t0, Attempts: 1, RetryAfter: 30 * time.Second}, want: t0.Add(30 * time.Second), ok: true,
		},
		{
			name:  "unlocked, a Retry-After past the budget",
			retry: Retry{First: t0, Now: t0, Attempts: 1, RetryAfter: 61 * time.Second}, ok: false,
		},
		{
			name:  "unlocked, a wait ending at the budget",
			retry: Retry{First: t0, Now: t0.Add(52 * time.Second), Attempts: 2}, want: t0.Add(60 * time.Second), ok: true,
		},
		{
			name:  "locked, after the third",
			retry: Retry{First: t0, Now: t0, Attempts: 3, Locked: true, Expires: week}, want: t0.Add(time.Minute), ok: true,
		},
		{
			name:  "locked, after the fourth",
			retry: Retry{First: t0, Now: t0, Attempts: 4, Locked: true, Expires: week}, want: t0.Add(5 * time.Minute), ok: true,
		},
		{
			name:  "locked, after the fifth",
			retry: Retry{First: t0, Now: t0, Attempts: 5, Locked: true, Expires: week}, want: t0.Add(30 * time.Minute), ok: true,
		},
		{
			name:  "locked, hourly after that",
			retry: Retry{First: t0, Now: t0, Attempts: 6, Locked: true, Expires: week}, want: t0.Add(time.Hour), ok: true,
		},
		{
			name:  "locked, still trying on day 6",
			retry: Retry{First: t0, Now: t0.Add(6 * 24 * time.Hour), Attempts: 150, Locked: true, Expires: week},
			want:  t0.Add(6*24*time.Hour + time.Hour), ok: true,
		},
		{
			name:  "locked, no attempt past its TTL",
			retry: Retry{First: t0, Now: week.Add(-time.Minute), Attempts: 170, Locked: true, Expires: week}, ok: false,
		},
		{
			name:  "locked, a Retry-After past the hourly wait",
			retry: Retry{First: t0, Now: t0, Attempts: 6, Locked: true, Expires: week, RetryAfter: 2 * time.Hour},
			want:  t0.Add(2 * time.Hour), ok: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := NextAttempt(&c.retry)
			if ok != c.ok || (ok && !got.Equal(c.want)) {
				t.Errorf("NextAttempt() = %v, %v; want %v, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestInBudget(t *testing.T) {
	t0 := time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)
	week := t0.Add(7 * 24 * time.Hour)
	for _, c := range []struct {
		name   string
		next   time.Time
		locked bool
		want   bool
	}{
		{name: "unlocked, 60 s after the first attempt", next: t0.Add(60 * time.Second), want: true},
		{name: "unlocked, past 60 s", next: t0.Add(61 * time.Second)},
		{name: "locked, before its TTL ends", next: week.Add(-time.Second), locked: true, want: true},
		{name: "locked, at its TTL's end", next: week, locked: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := InBudget(t0, c.next, week, c.locked); got != c.want {
				t.Errorf("InBudget = %v, want %v", got, c.want)
			}
		})
	}
}
