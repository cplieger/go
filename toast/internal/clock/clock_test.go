package clock

import (
	"testing"
	"time"
)

var start = time.Date(2026, time.March, 29, 0, 0, 0, 0, time.UTC)

func fired(t Timer) bool {
	select {
	case <-t.C():
		return true
	default:
		return false
	}
}

func TestManual(t *testing.T) {
	t.Run("fires at its deadline and not before", func(t *testing.T) {
		m := NewManual(start)
		tm := m.NewTimer(time.Minute)
		m.Advance(59 * time.Second)
		if fired(tm) {
			t.Fatal("fired before its deadline")
		}
		m.Advance(time.Second)
		if !fired(tm) {
			t.Fatal("did not fire at its deadline")
		}
		if got := m.Now(); !got.Equal(start.Add(time.Minute)) {
			t.Errorf("Now = %v, want %v", got, start.Add(time.Minute))
		}
	})
	t.Run("a zero duration fires at once", func(t *testing.T) {
		m := NewManual(start)
		if !fired(m.NewTimer(0)) {
			t.Error("a zero timer did not fire")
		}
	})
	t.Run("stop drains and reports the timer was active", func(t *testing.T) {
		m := NewManual(start)
		tm := m.NewTimer(time.Second)
		if !tm.Stop() {
			t.Error("Stop on an armed timer answered false")
		}
		m.Advance(time.Hour)
		if fired(tm) {
			t.Error("a stopped timer fired")
		}
		if tm.Stop() {
			t.Error("a second Stop answered true")
		}
	})
	t.Run("reset leaves no stale value", func(t *testing.T) {
		m := NewManual(start)
		tm := m.NewTimer(time.Second)
		m.Advance(time.Second)
		if tm.Reset(time.Minute) {
			t.Error("Reset of a fired timer answered true")
		}
		if fired(tm) {
			t.Fatal("Reset kept the stale value")
		}
		m.Advance(time.Minute)
		if !fired(tm) {
			t.Error("the reset timer did not fire")
		}
	})
}

func TestWall(t *testing.T) {
	tm := Wall.NewTimer(0)
	select {
	case <-tm.C():
	case <-time.After(10 * time.Second):
		t.Fatal("a zero wall timer did not fire")
	}
	if Wall.Now().IsZero() {
		t.Error("Wall.Now is zero")
	}
}
