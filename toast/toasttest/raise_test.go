package toasttest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func TestRaise(t *testing.T) {
	t.Run("one row per receiver of a role, each open and undecided", func(t *testing.T) {
		r := newRig(t)
		r.raise(release(testdata.KindReleaseBetter, "release:1", "sonarr", "Show"))
		for _, who := range []string{alice, bob} {
			row, ok := r.open(who, "release:1")
			if !ok {
				t.Fatalf("no open row for %s", who)
			}
			if row.Push.State != toast.PushNew || row.Route != "/arrs/sonarr/releases" || row.Facts["series"] != "Show" {
				t.Errorf("%s's row = %+v", who, row)
			}
			if want := serviceStart.Add(time.Hour); !row.ExpiresAt.Equal(want) {
				t.Errorf("ExpiresAt = %v, want the Info level's 1 h, %v", row.ExpiresAt, want)
			}
		}
		if got := r.counter("toast_raised_total", "info"); got != 2 {
			t.Errorf("toast_raised_total{info} = %v, want 2", got)
		}
	})
	t.Run("a fact over its cap is clipped and an int stored as int64", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.raise(toast.Toast{Kind: testdata.KindImport, Subject: "import:1", To: toast.Starter(alice), Facts: map[string]any{
			"job": "job-0123456789", "series": "S\nx", "finished": serviceStart,
		}})
		row, _ := r.open(alice, "import:1")
		if row.Facts["job"] != "job-0123456…" || row.Facts["series"] != "S x" {
			t.Errorf("facts = %v, want job clipped at 12 runes and series sanitized", row.Facts)
		}
		if row.Route != "/jobs/job-0123456789" {
			t.Errorf("Route = %q, want the template over the fact as given", row.Route)
		}
	})
	t.Run("Toast.Route replaces the template and a route off the root drops", func(t *testing.T) {
		r := newRig(t)
		in := itemFailed("item:1")
		in.Route = "/elsewhere"
		r.raise(in)
		if row, _ := r.open(alice, "item:1"); row.Route != "/elsewhere" {
			t.Errorf("Route = %q, want /elsewhere", row.Route)
		}
		in = itemFailed("item:2")
		in.Route = "//evil.example"
		r.raise(in)
		if _, ok := r.open(alice, "item:2"); ok {
			t.Error("a protocol-relative route was written")
		}
		if got := r.counter("toast_dropped_total", "route"); got != 1 {
			t.Errorf("toast_dropped_total{route} = %v, want 1", got)
		}
	})
}

func TestRaiseDrops(t *testing.T) {
	long := strings.Repeat("s", 129)
	cases := []struct {
		name   string
		reason string
		in     toast.Toast
	}{
		{name: "an unknown kind", reason: "unknown_kind", in: toast.Toast{Kind: "no.such", Subject: "x", To: toast.Starter(alice)}},
		{name: "a fold kind", reason: "unknown_kind", in: toast.Toast{Kind: testdata.KindReleaseFold, Subject: "x", To: toast.Role(admins)}},
		{name: "a digest kind", reason: "unknown_kind", in: toast.Toast{Kind: testdata.KindPickDigest, Subject: "x", To: toast.Person(alice)}},
		{name: "the reply kind", reason: "unknown_kind", in: toast.Toast{Kind: "reply", Subject: "x", To: toast.Person(alice)}},
		{name: "an empty subject", reason: "subject", in: itemFailed("")},
		{name: "a subject over 128 bytes", reason: "subject", in: itemFailed(long)},
		{name: "a missing fact", reason: "fact_missing", in: toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", To: toast.Starter(alice)}},
		{name: "a fact of the wrong type", reason: "fact_missing", in: toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", To: toast.Starter(alice), Facts: map[string]any{"item": 1.5}}},
		{name: "a time for a text fact", reason: "fact_missing", in: toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", To: toast.Starter(alice), Facts: map[string]any{"item": serviceStart}}},
		{name: "a bool filter fact", reason: "filter_value", in: pushFailed("x", alice, true)},
		{name: "a filter value off its pattern", reason: "filter_value", in: pushFailed("x", alice, "al ice")},
		{name: "a To of another rule", reason: "receiver_rule", in: toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", To: toast.Person(alice), Facts: map[string]any{"item": "x"}}},
		{name: "no To", reason: "receiver_rule", in: toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", Facts: map[string]any{"item": "x"}}},
		{name: "an empty account", reason: "receiver_rule", in: toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", To: toast.Starter(""), Facts: map[string]any{"item": "x"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.raise(c.in, c.in)
			if rows := r.rows(alice); len(rows) != 0 {
				t.Errorf("rows = %+v, want none", rows)
			}
			if got := r.counter("toast_dropped_total", c.reason); got != 2 {
				t.Errorf("toast_dropped_total{%s} = %v, want 2", c.reason, got)
			}
			if lines := r.log.named("toast.kind.dropped"); len(lines) != 1 || lines[0].attrs["code"] != c.reason {
				t.Errorf("toast.kind.dropped lines = %+v, want one with code %s", lines, c.reason)
			}
		})
	}
	t.Run("Accounts meets any receiver rule", func(t *testing.T) {
		r := newRig(t)
		r.raise(toast.Toast{Kind: testdata.KindItemFailed, Subject: "x", To: toast.Accounts(alice, bob, alice), Facts: map[string]any{"item": "x"}})
		if len(r.rows(alice)) != 1 || len(r.rows(bob)) != 1 {
			t.Errorf("rows: alice %d, bob %d, want 1 each", len(r.rows(alice)), len(r.rows(bob)))
		}
	})
}

func pushFailed(subject, owner string, value any) toast.Toast {
	return toast.Toast{Kind: testdata.KindPushFailed, Subject: subject, To: toast.Person(owner), Facts: map[string]any{"owner": value, "repo": "repo"}}
}

func TestRaiseMembersError(t *testing.T) {
	errMembers := errors.New("members unreadable")
	r := newRig(t, WithConfig(func(cfg *toast.Config) {
		cfg.Members = func(context.Context, string) ([]string, error) { return nil, errMembers }
	}))
	err := r.store.Update(t.Context(), func(tx toast.Tx) error {
		return r.svc.Raise(toast.WrapTxn(tx), release(testdata.KindReleaseBetter, "release:1", "sonarr", "Show"))
	})
	if !errors.Is(err, errMembers) {
		t.Errorf("Raise = %v, want the Members error", err)
	}
}

func TestBound(t *testing.T) {
	r := newRigOn(t, testdata.Table(), 2)
	r.raise(itemFailed("item:1"), itemFailed("item:2"), itemFailed("item:3"))
	if rows := r.rows(alice); len(rows) != 2 {
		t.Errorf("rows = %d, want the bound's 2", len(rows))
	}
	if got := r.counter("toast_dropped_total", "bound"); got != 1 {
		t.Errorf("toast_dropped_total{bound} = %v, want 1", got)
	}
	r.raise(itemFailed("item:1"))
	if got := r.counter("toast_dropped_total", "bound"); got != 1 {
		t.Errorf("a replace at the bound counted a drop: %v", got)
	}
	r.raise(password("acc:9"))
	if _, ok := r.open(alice, "acc:9"); !ok {
		t.Error("a locked raise at the bound wrote no row")
	}
}

func TestFilterValues(t *testing.T) {
	r := newRig(t)
	r.prefs(toast.PreferencesRow{Account: alice, Preset: "custom", Filters: map[string][]string{testdata.FilterOwner: {"bob"}}})
	r.prefs(toast.PreferencesRow{Account: carol, Preset: testdata.PresetStandard, Filters: map[string][]string{testdata.FilterOwner: {"bob"}}})
	r.raise(pushFailed("push:1", alice, "bob"), pushFailed("push:2", alice, "carol"), pushFailed("push:3", bob, "bob"), pushFailed("push:4", carol, "bob"))
	if _, ok := r.open(alice, "push:1"); ok {
		t.Error("a value alice cleared under Custom gave her a row")
	}
	if _, ok := r.open(alice, "push:2"); !ok {
		t.Error("a value the app added later is off for alice")
	}
	if _, ok := r.open(bob, "push:3"); !ok {
		t.Error("bob, who cleared nothing, has no row")
	}
	if _, ok := r.open(carol, "push:4"); !ok {
		t.Error("a preset ignores stored cleared values, yet carol has no row")
	}
	r.raise(pushFailed("push:5", bob, int64(42)))
	if row, ok := r.open(bob, "push:5"); !ok || row.Facts["owner"] != int64(42) {
		t.Errorf("an integer filter value = %+v (open %v)", row.Facts, ok)
	}
}

func TestCrossKindReplace(t *testing.T) {
	t.Run("a raise of B keeps A's id under B with a higher rev", func(t *testing.T) {
		r := newRig(t)
		r.sync(testdata.KindItemStalled)
		r.sync(testdata.KindItemStalled, itemStalled("item:1", "copy"))
		a, _ := r.open(alice, "item:1")
		r.pushed(a.ID)
		r.raise(itemFailed("item:1"))
		b, ok := r.open(alice, "item:1")
		if !ok || b.ID != a.ID || b.Kind != testdata.KindItemFailed || b.Rev <= a.Rev {
			t.Fatalf("after B = %+v, want A's id %s under %s with a rev above %d", b, a.ID, testdata.KindItemFailed, a.Rev)
		}
		if b.Push.State != toast.PushNew {
			t.Errorf("Push = %v, want PushNew for the replacement push", b.Push.State)
		}
		if want := serviceStart.Add(4 * time.Hour); !b.ExpiresAt.Equal(want) {
			t.Errorf("ExpiresAt = %v, want B's Important TTL, %v", b.ExpiresAt, want)
		}
		r.sync(testdata.KindItemStalled, itemStalled("item:1", "verify"))
		if got := r.toast(a.ID); got.Kind != testdata.KindItemFailed || got.Rev != b.Rev {
			t.Errorf("A's material change touched B's row: %+v", got)
		}
		r.sync(testdata.KindItemStalled)
		if got := r.toast(a.ID); got.State != toast.Open {
			t.Errorf("A's absence closed B's row: %+v", got)
		}
	})
	t.Run("a receiver whose preferences leave B out has A closed Resolved", func(t *testing.T) {
		r := newRig(t)
		r.prefs(toast.PreferencesRow{Account: alice, Preset: "custom", Custom: map[string]toast.Switches{
			testdata.KindItemStalled: {InApp: true, Browser: true},
			testdata.KindItemFailed:  {},
		}})
		r.sync(testdata.KindItemStalled)
		r.sync(testdata.KindItemStalled, itemStalled("item:1", "copy"))
		a, _ := r.open(alice, "item:1")
		r.raise(itemFailed("item:1"))
		if got := r.toast(a.ID); got.State != toast.Closed || got.Cause != toast.CauseResolved || got.Kind != testdata.KindItemStalled {
			t.Errorf("A = %+v, want closed Resolved", got)
		}
		if _, ok := r.open(alice, "item:1"); ok {
			t.Error("B was written for a receiver whose preferences leave it out")
		}
	})
	t.Run("an event after a close is a new row that pops", func(t *testing.T) {
		r := newRig(t)
		r.raise(itemFailed("item:1"))
		first, _ := r.open(alice, "item:1")
		r.closeSubject("item:1", toast.Resolved)
		r.advance(3 * time.Minute)
		r.raise(itemFailed("item:1"))
		again, ok := r.open(alice, "item:1")
		if !ok || again.ID == first.ID || again.Push.State != toast.PushNew {
			t.Errorf("after the close = %+v, want a new undecided row", again)
		}
	})
}

func TestAlwaysOnRaise(t *testing.T) {
	t.Run("B-47g: an informational raise never overwrites an open locked row", func(t *testing.T) {
		r := newRig(t)
		r.raise(password("acc:7"))
		locked, _ := r.open(alice, "acc:7")
		r.raise(toast.Toast{Kind: testdata.KindItemFailed, Subject: "acc:7", To: toast.Starter(alice), Facts: map[string]any{"item": "x"}})
		if got := r.toast(locked.ID); got.Kind != testdata.KindPassword || got.Rev != locked.Rev {
			t.Errorf("the locked row changed: %+v", got)
		}
	})
	t.Run("B-47g: a locked raise over an open informational one closes it and pops", func(t *testing.T) {
		r := newRig(t)
		r.raise(toast.Toast{Kind: testdata.KindItemFailed, Subject: "acc:8", To: toast.Starter(alice), Facts: map[string]any{"item": "x"}})
		info, _ := r.open(alice, "acc:8")
		r.raise(password("acc:8"))
		if got := r.toast(info.ID); got.State != toast.Closed || got.Cause != toast.CauseSuperseded {
			t.Errorf("the informational row = %+v, want closed superseded", got)
		}
		locked, ok := r.open(alice, "acc:8")
		if !ok || locked.ID == info.ID || locked.Kind != testdata.KindPassword || !locked.Locked {
			t.Errorf("the locked row = %+v, want a new locked row", locked)
		}
	})
	t.Run("B-47e: never held, and a mute leaves it open", func(t *testing.T) {
		r := newRig(t)
		r.raise(password("acc:1"), itemFailed("a:1"))
		row, _ := r.open(alice, "acc:1")
		if row.Push.State == toast.PushHeld || row.Push.State == toast.PushCapped || row.Fold != "" {
			t.Errorf("locked row push = %+v, fold %q", row.Push, row.Fold)
		}
		r.closeSubject("acc:1", toast.Muted)
		r.closePrefix("a", toast.Muted)
		r.closePrefix("a", toast.Muted)
		if _, ok := r.open(alice, "acc:1"); !ok {
			t.Error("a mute closed the locked row")
		}
		if _, ok := r.open(alice, "a:1"); ok {
			t.Error("ClosePrefix left the unlocked row under a open")
		}
		lines := r.log.named("toast.call.refused")
		if len(lines) != 2 || lines[0].attrs["call"] != "close" || lines[1].attrs["call"] != "close_prefix" {
			t.Errorf("toast.call.refused = %+v, want one close and one close_prefix", lines)
		}
		for _, l := range lines {
			if l.attrs["code"] != "locked" {
				t.Errorf("code = %q, want locked", l.attrs["code"])
			}
		}
		r.closeSubject("acc:1", toast.Resolved)
		if _, ok := r.open(alice, "acc:1"); ok {
			t.Error("a Resolved close left the locked row open")
		}
	})
}

func TestDevices(t *testing.T) {
	subs := func(r *rig) {
		r.update(func(tx toast.Tx) error {
			return errors.Join(
				tx.PutSubscription(toast.SubscriptionRow{ID: "s-before", Account: alice, Endpoint: "https://e/1", CreatedSeq: 4}),
				tx.PutSubscription(toast.SubscriptionRow{ID: "s-after", Account: alice, Endpoint: "https://e/2", CreatedSeq: 5}),
				tx.PutSubscription(toast.SubscriptionRow{ID: "s-ended-here", Account: alice, Endpoint: "https://e/3", CreatedSeq: 1, EndSeq: 5}),
				tx.PutSubscription(toast.SubscriptionRow{ID: "s-ended-later", Account: alice, Endpoint: "https://e/4", CreatedSeq: 1, EndSeq: 6}),
				tx.PutSubscription(toast.SubscriptionRow{ID: "s-ended-before", Account: alice, Endpoint: "https://e/5", CreatedSeq: 1, EndSeq: 3}),
			)
		})
	}
	ids := func(ds []toast.DeliveryRow) []string {
		out := make([]string, len(ds))
		for i := range ds {
			out[i] = ds[i].SubscriptionID
		}
		return out
	}
	t.Run("a locked AtSeq raise writes its deliveries in the raise", func(t *testing.T) {
		r := newRig(t)
		subs(r)
		in := password("acc:5")
		in.Devices = toast.AtSeq(5)
		r.raise(in)
		row, _ := r.open(alice, "acc:5")
		ds := r.deliveries(row.ID)
		if got, want := strings.Join(ids(ds), ","), "s-before,s-ended-here,s-ended-later"; got != want {
			t.Errorf("deliveries = %s, want %s", got, want)
		}
		for _, d := range ds {
			if d.State != toast.DeliveryPending || !d.Locked || !d.NextAt.Equal(serviceStart) {
				t.Errorf("delivery = %+v, want pending, locked, due now", d)
			}
		}
		if row.Push.State != toast.PushSent || row.Devices != toast.DevicesAtSeq || row.Seq != 5 {
			t.Errorf("row = %+v", row)
		}
	})
	t.Run("an unlocked raise writes no delivery", func(t *testing.T) {
		r := newRig(t)
		subs(r)
		in := itemFailed("item:1")
		in.Devices = toast.AtSeq(5)
		r.raise(in)
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 0 || row.Push.State != toast.PushNew {
			t.Errorf("deliveries = %+v, push %v; the loop decides an unlocked row", ds, row.Push.State)
		}
	})
	t.Run("CurrentGrants records the live grants at the raise", func(t *testing.T) {
		r := newRig(t)
		subs(r)
		in := itemFailed("item:1")
		in.Devices = toast.CurrentGrants
		r.raise(in)
		row, _ := r.open(alice, "item:1")
		if got, want := strings.Join(row.Grants, ","), "s-after,s-before"; got != want || row.Devices != toast.DevicesCurrent {
			t.Errorf("Grants = %s (devices %v), want %s", got, row.Devices, want)
		}
	})
	t.Run("a locked raise with no eligible subscription pushes nothing", func(t *testing.T) {
		r := newRig(t)
		r.raise(password("acc:1"))
		if row, _ := r.open(alice, "acc:1"); row.Push.State != toast.PushNone {
			t.Errorf("Push = %v, want PushNone", row.Push.State)
		}
	})
}
