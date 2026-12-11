package toast

import (
	"time"

	"github.com/cplieger/go/toast/internal/push"
)

// replyKind is the fleet's built-in kind: the page raises it from the
// answer to a press, so it has no server words, and its in-app switch is
// locked on.
const replyKind = "reply"

// The defaults a zero field takes.
const (
	defaultFoldWindow = 2 * time.Minute
	defaultShow       = 2
	defaultHold       = 10 * time.Minute
	digestTTL         = 8 * time.Hour
)

// defaultDigestAt is a digest's trigger when it declares none.
var defaultDigestAt = LocalTime{Hour: 9}

func (l Level) valid() bool { return l >= Critical && l <= Info }

// urgency answers the level's push Urgency. Every fold and digest pushes
// low, whatever its level.
func (l Level) urgency() push.Urgency {
	switch l {
	case Critical:
		return push.UrgencyHigh
	case Important:
		return push.UrgencyNormal
	default:
		return push.UrgencyLow
	}
}

// ttl answers the level's default TTL; the always-on set keeps a Critical
// push for 7 days.
func (l Level) ttl(lock Lock) time.Duration {
	switch {
	case l == Critical && lock == LockedBoth:
		return 7 * 24 * time.Hour
	case l == Critical:
		return 12 * time.Hour
	case l == Important:
		return 4 * time.Hour
	default:
		return time.Hour
	}
}

// requireInteraction is asked only for a Critical kind; the OS may ignore it.
func (l Level) requireInteraction() bool { return l == Critical }

// tone answers t, or the level's default for the zero Tone.
func (l Level) tone(t Tone) Tone {
	if t != ToneDefault {
		return t
	}
	switch l {
	case Critical:
		return ToneDanger
	case Important:
		return ToneWarning
	default:
		return ToneInfo
	}
}

// replyLevel follows a reply's tone: a failure (danger) is Important,
// because the person waits on it, and anything else Info.
func replyLevel(t Tone) Level {
	if t == ToneDanger {
		return Important
	}
	return Info
}

// kindTTL answers k's TTL: its own, else a digest's 8 h, a window fold's
// Window, or the level's.
func kindTTL(k *Kind) time.Duration {
	switch {
	case k.TTL > 0:
		return k.TTL
	case k.Digest != nil:
		return digestTTL
	case k.Fold != nil && k.Fold.Mode == FoldWindow:
		return foldWindow(k.Fold)
	default:
		return k.Level.ttl(k.Locked)
	}
}

func foldWindow(f *Fold) time.Duration {
	if f.Window == 0 {
		return defaultFoldWindow
	}
	return f.Window
}

func groupShow(g *Group) int {
	if g.Show == 0 {
		return defaultShow
	}
	return g.Show
}

func kindHold(k *Kind) time.Duration {
	if k.Hold == 0 {
		return defaultHold
	}
	return k.Hold
}

func digestAt(d *Digest) LocalTime {
	if d.At == (LocalTime{}) {
		return defaultDigestAt
	}
	return d.At
}
