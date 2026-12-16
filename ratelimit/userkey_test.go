package ratelimit

import (
	"errors"
	"testing"
	"time"
)

// TestUserKeySurvivesARename: a caller keys a known user on its ID, so a
// rename that frees a name for a new user moves neither the old user's
// failures nor its trusted devices to the new one.
func TestUserKeySurvivesARename(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 100, Window: time.Hour}
	cfg.Account = Rate{Limit: 2, Window: time.Hour}
	cfg.Device = Rate{Limit: 1, Window: time.Hour}
	l, _ := newTest(t, cfg)
	old, renamed := UserKey(1), UserKey(2) // user 1 was "alice"; user 2 is given the freed name
	device := newDevice()
	admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: old}).Fail()
	admit(t, l, Attempt{IP: ipOf("192.0.2.2"), Account: old}).Fail()
	admit(t, l, Attempt{IP: ipOf("192.0.2.3"), Account: old, Device: device}).Fail()
	refuseIn(t, l, Attempt{IP: ipOf("192.0.2.4"), Account: old}, "account")
	refuseIn(t, l, Attempt{IP: ipOf("192.0.2.4"), Account: old, Device: device}, "device")
	admit(t, l, Attempt{IP: ipOf("192.0.2.5"), Account: renamed}).Fail()
	if r := admit(t, l, Attempt{IP: ipOf("192.0.2.6"), Account: renamed, Device: device}); !r.Trusted() {
		t.Error("the new user's attempt from the old user's device is untrusted, want the new user's own device bucket")
	}
}

// TestDeviceNeedsAUserKey: a device is trusted only for a user, so a Device
// sent with a name, raw name or identity key counts in that key's untrusted
// bucket.
func TestDeviceNeedsAUserKey(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 100, Window: time.Hour}
	cfg.Account = Rate{Limit: 1, Window: time.Hour}
	for name, acct := range map[string]Account{
		"name":     NameKey("alice"),
		"raw":      RawNameKey("alice "),
		"identity": IdentityKey("https://idp.example.com", "alice"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _ := newTest(t, cfg)
			device := newDevice()
			r := admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: acct, Device: device})
			if r.Trusted() {
				t.Errorf("Trusted() = true for a Device on a %s key, want false", name)
			}
			r.Fail()
			refuseIn(t, l, Attempt{IP: ipOf("192.0.2.2"), Account: acct, Device: device}, "account")
		})
	}
}

// TestCheckIP: CheckIP refuses on a full IP failure window and reserves
// nothing, so checking never spends an attempt.
func TestCheckIP(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1, Window: time.Hour}
	l, clk := newTest(t, cfg)
	src := ipOf("192.0.2.1")
	for range 3 {
		if err := l.CheckIP(src); err != nil {
			t.Fatalf("CheckIP on an empty window: %v", err)
		}
	}
	admit(t, l, Attempt{IP: src, Account: NameKey("alice")}).Fail()
	err := l.CheckIP(src)
	ref, ok := errors.AsType[*RefusedError](err)
	if !ok || ref.Dimension != "ip" || ref.RetryAfter != time.Hour {
		t.Fatalf("CheckIP on a full window = %v, want a *RefusedError for ip retrying after 1h", err)
	}
	if err := l.CheckIP(ipOf("192.0.2.2")); err != nil {
		t.Errorf("CheckIP for another IP key: %v", err)
	}
	clk.advance(time.Hour)
	if err := l.CheckIP(src); err != nil {
		t.Errorf("CheckIP after the failure aged out: %v", err)
	}
}
