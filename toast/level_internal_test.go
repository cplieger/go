package toast

import (
	"testing"
	"time"

	"github.com/cplieger/go/toast/internal/push"
)

func TestLevels(t *testing.T) {
	cases := []struct {
		name     string
		urgency  push.Urgency
		tone     Tone
		ttl      time.Duration
		lockedTT time.Duration
		level    Level
		require  bool
	}{
		{name: "critical", level: Critical, urgency: push.UrgencyHigh, ttl: 12 * time.Hour, lockedTT: 7 * 24 * time.Hour, tone: ToneDanger, require: true},
		{name: "important", level: Important, urgency: push.UrgencyNormal, ttl: 4 * time.Hour, lockedTT: 4 * time.Hour, tone: ToneWarning},
		{name: "info", level: Info, urgency: push.UrgencyLow, ttl: time.Hour, lockedTT: time.Hour, tone: ToneInfo},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.level.urgency(); got != c.urgency {
				t.Errorf("urgency = %q, want %q", got, c.urgency)
			}
			if got := c.level.ttl(Unlocked); got != c.ttl {
				t.Errorf("ttl = %s, want %s", got, c.ttl)
			}
			if got := c.level.ttl(LockedBoth); got != c.lockedTT {
				t.Errorf("ttl(LockedBoth) = %s, want %s", got, c.lockedTT)
			}
			if got := c.level.tone(ToneDefault); got != c.tone {
				t.Errorf("default tone = %d, want %d", got, c.tone)
			}
			if got := c.level.tone(ToneSuccess); got != ToneSuccess {
				t.Errorf("a declared tone = %d, want ToneSuccess", got)
			}
			if got := c.level.requireInteraction(); got != c.require {
				t.Errorf("requireInteraction = %t, want %t", got, c.require)
			}
		})
	}
}

func TestReplyLevel(t *testing.T) {
	if got := replyLevel(ToneDanger); got != Important {
		t.Errorf("a failure reply = %d, want Important", got)
	}
	for _, tone := range []Tone{ToneDefault, ToneInfo, ToneSuccess, ToneWarning} {
		if got := replyLevel(tone); got != Info {
			t.Errorf("reply with tone %d = %d, want Info", tone, got)
		}
	}
}

func TestDefaults(t *testing.T) {
	t.Run("a fold Window of 0 is 2 minutes", func(t *testing.T) {
		if got := foldWindow(&Fold{}); got != 2*time.Minute {
			t.Errorf("foldWindow = %s", got)
		}
	})
	t.Run("a Show of 0 is 2", func(t *testing.T) {
		if got := groupShow(&Group{}); got != 2 {
			t.Errorf("groupShow = %d", got)
		}
	})
	t.Run("a Hold of 0 is 10 minutes", func(t *testing.T) {
		if got := kindHold(&Kind{}); got != 10*time.Minute {
			t.Errorf("kindHold = %s", got)
		}
	})
	t.Run("a digest with no trigger is due at 09:00", func(t *testing.T) {
		if got := digestAt(&Digest{}); got != (LocalTime{Hour: 9}) {
			t.Errorf("digestAt = %+v", got)
		}
	})
	t.Run("TTLs", func(t *testing.T) {
		cases := []struct {
			kind Kind
			name string
			want time.Duration
		}{
			{name: "its own", kind: Kind{Level: Info, TTL: 3 * time.Minute}, want: 3 * time.Minute},
			{name: "a digest's", kind: Kind{Level: Critical, Digest: &Digest{}}, want: 8 * time.Hour},
			{name: "a window fold's is its Window", kind: Kind{Level: Info, Fold: &Fold{Mode: FoldWindow, Window: time.Hour}}, want: time.Hour},
			{name: "a burst fold's is its level's", kind: Kind{Level: Important, Fold: &Fold{Mode: FoldBurst, Window: time.Hour}}, want: 4 * time.Hour},
			{name: "the always-on set's", kind: Kind{Level: Critical, Locked: LockedBoth}, want: 7 * 24 * time.Hour},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				if got := kindTTL(&c.kind); got != c.want {
					t.Errorf("kindTTL = %s, want %s", got, c.want)
				}
			})
		}
	})
}
