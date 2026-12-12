package toasttest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// newPushRig is a ready rig past the start's 30 s hold whose alice takes
// every kind on one device, with the FakeSender its pushes go through.
func newPushRig(t *testing.T, opts ...HarnessOption) (*rig, *FakeSender, toast.Created) {
	t.Helper()
	f := &FakeSender{}
	r := newGrantRig(t, append([]HarnessOption{WithSender(f)}, opts...)...)
	r.everything(alice)
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	r.h.Advance(time.Minute)
	return r, f, c
}

// notification answers a push's notification member.
func notification(t *testing.T, p Push) map[string]any {
	t.Helper()
	n, ok := p.Payload["notification"].(map[string]any)
	if !ok {
		t.Fatalf("push payload %v has no notification", p.Payload)
	}
	return n
}

// cp answers a push's data.cp member.
func cp(t *testing.T, p Push) map[string]any {
	t.Helper()
	data, _ := notification(t, p)["data"].(map[string]any)
	c, ok := data["cp"].(map[string]any)
	if !ok {
		t.Fatalf("push payload %v has no data.cp", p.Payload)
	}
	return c
}

// pushesOf answers the pushes of toast id.
func pushesOf(t *testing.T, f *FakeSender, id string) []Push {
	t.Helper()
	var out []Push
	for _, p := range f.Sent() {
		if cp(t, p)["id"] == id {
			out = append(out, p)
		}
	}
	return out
}

func TestHold(t *testing.T) {
	t.Run("a toast raised as the person goes away pushes 30 s after the last looking report", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		last := r.clock.Now()
		r.h.Look(alice, "page")
		r.h.Advance(10 * time.Second)
		r.h.Away(alice, "page")
		r.raise(itemFailed("item:1"))
		row, _ := r.open(alice, "item:1")
		if row.Push.State != toast.PushHeld || !row.Push.HoldUntil.Equal(last.Add(30*time.Second)) {
			t.Fatalf("push = %+v, want held until 30 s after the last looking report", row.Push)
		}
		r.h.Advance(19 * time.Second)
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes 29 s after the last look = %d, want 0", n)
		}
		r.h.Advance(time.Second)
		sent := f.Sent()
		if len(sent) != 1 || !sent[0].At.Equal(last.Add(30*time.Second)) {
			t.Errorf("pushes = %+v, want one at the hold's end", sent)
		}
	})
	t.Run("a looking beat ends no hold: only a return from away does", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		r.sync(testdata.KindItemStalled)
		r.h.Look(alice, "page")
		r.sync(testdata.KindItemStalled, itemStalled("item:1", "import"))
		r.h.Advance(15 * time.Second)
		r.h.Look(alice, "page")
		if row, _ := r.open(alice, "item:1"); row.Push.State != toast.PushHeld {
			t.Errorf("push after a beat = %+v, want the kind's Hold still held", row.Push)
		}
	})
	t.Run("a return inside the hold delivers in the app with no push", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.Look(alice, "page")
		r.h.Away(alice, "page")
		r.raise(itemFailed("item:1"))
		r.h.Advance(10 * time.Second)
		r.h.Look(alice, "page")
		r.h.Advance(time.Hour)
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes = %d, want 0", n)
		}
		if row, _ := r.open(alice, "item:1"); row.Push.State != toast.PushNone || row.State != toast.Open {
			t.Errorf("row = %+v, want open with no push", row)
		}
	})
}

func TestHoldEndsAtReturn(t *testing.T) {
	r, f, _ := newPushRig(t)
	r.subscribe(testdata.Session(bob), subscribeReq(newDevice(t, 2)))
	now := r.clock.Now()
	held := func(receiver, kind string, n int, until time.Time) []string {
		ids := make([]string, n)
		r.update(func(tx toast.Tx) error {
			for i := range ids {
				ids[i] = fmt.Sprintf("%s-%03d", receiver, i)
				err := tx.PutToast(toast.ToastRow{
					ID: ids[i], Receiver: receiver, Kind: kind, Subject: fmt.Sprintf("held:%03d", i), Route: "/held",
					RaisedAt: now, UpdatedAt: now, ExpiresAt: now.Add(4 * time.Hour), State: toast.Open,
					Push: toast.Push{State: toast.PushHeld, HoldUntil: until},
				})
				if err != nil {
					return err
				}
			}
			return nil
		})
		return ids
	}
	// Bob's held rows end before alice's and outnumber one read's limit, so
	// a pass reading the global hold index would stop short of alice's.
	bobs := held(bob, testdata.KindDiskFull, 257, now.Add(10*time.Second))
	alices := held(alice, testdata.KindItemFailed, 257, now.Add(20*time.Second))
	r.h.Look(alice, "page")
	for _, id := range alices {
		if got := r.toast(id).Push; got.State != toast.PushNone {
			t.Fatalf("alice's row %s = %+v after her return, want PushNone before its HoldUntil", id, got)
		}
	}
	for _, id := range bobs {
		if got := r.toast(id).Push; got.State != toast.PushHeld {
			t.Fatalf("bob's row %s = %+v after alice's return, want still held", id, got)
		}
	}
	r.h.Advance(10 * time.Second)
	if got := r.toast(bobs[0]).Push.State; got != toast.PushSent {
		t.Errorf("bob's row at its HoldUntil = %v, want sent", got)
	}
	r.h.Advance(20 * time.Second)
	for _, p := range f.Sent() {
		if id, _ := cp(t, p)["id"].(string); slices.Contains(alices, id) {
			t.Fatalf("alice's row %s pushed after her return", id)
		}
	}
	if n := len(f.Sent()); n != len(bobs) {
		t.Errorf("pushes = %d, want bob's %d", n, len(bobs))
	}
}

func TestHoldAfterRestart(t *testing.T) {
	f := &FakeSender{}
	r := newGrantRig(t, WithSender(f))
	r.everything(alice)
	r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	r.raise(itemFailed("item:1"), password("acc:1"))
	locked, _ := r.open(alice, "acc:1")
	if sent := f.Sent(); len(sent) != 1 || cp(t, sent[0])["id"] != locked.ID {
		t.Fatalf("pushes at start = %+v, want the locked toast alone", sent)
	}
	r.h.Advance(29 * time.Second)
	if n := len(f.Sent()); n != 1 {
		t.Errorf("pushes in the first 29 s = %d, want the locked one alone", n)
	}
	r.h.Advance(time.Second)
	if n := len(f.Sent()); n != 2 {
		t.Errorf("pushes at the 30 s mark = %d, want 2", n)
	}
}

func TestWake(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []string
	)
	record := func(receiver string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, receiver)
	}
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
	r := newRig(t, WithOnChange(record))
	r.raise(release(testdata.KindReleaseBetter, "release:1", "sonarr", "Show"))
	if c := got(); len(c) != 2 || !slices.Contains(c, alice) || !slices.Contains(c, bob) {
		t.Fatalf("OnChange calls = %v, want alice and bob once each", c)
	}
	r.h.Advance(time.Minute)
	if c := got(); len(c) != 2 {
		t.Errorf("OnChange calls after the loop's push decisions = %v, want none more", c)
	}
	r.commit(func(*toast.Service, toast.Txn) error { return nil })
	if c := got(); len(c) != 2 {
		t.Errorf("OnChange calls after a commit writing no toast = %v, want none more", c)
	}
}

func TestCap(t *testing.T) {
	r, f, _ := newPushRig(t)
	for i := range 21 {
		r.raise(itemFailed(fmt.Sprintf("item:%d", i)))
	}
	r.raise(toast.Toast{Kind: testdata.KindDiskFull, Subject: "disk:/a", To: toast.Role(admins), Facts: map[string]any{"volume": "/a"}})
	r.raise(password("acc:1"))
	if n := len(f.Sent()); n != 22 {
		t.Errorf("pushes = %d, want 20 under the cap, the Critical one and the locked one", n)
	}
	capped, _ := r.open(alice, "item:20")
	end := time.Date(2026, time.December, 17, 10, 0, 0, 0, time.UTC)
	if capped.Push.State != toast.PushCapped || !capped.Push.HoldUntil.Equal(end) {
		t.Errorf("the 21st = %+v, want capped until the hour's end", capped.Push)
	}
	if got := r.counter("toast_push_total", "capped"); got != 1 {
		t.Errorf("toast_push_total{capped} = %v, want 1", got)
	}
}

func TestSendChecks(t *testing.T) {
	t.Run("an error from Active or Muted holds the attempt and the next in the budget sends", func(t *testing.T) {
		for name, fail := range map[string]func(*toast.Config, *bool){
			"Active": func(cfg *toast.Config, failing *bool) {
				cfg.Active = func(context.Context, string) (bool, error) {
					if *failing {
						return false, errors.New("account store down")
					}
					return true, nil
				}
			},
			"Muted": func(cfg *toast.Config, failing *bool) {
				cfg.Muted = func(context.Context, string, string, string) (bool, error) {
					if *failing {
						return false, errors.New("mute store down")
					}
					return false, nil
				}
			},
		} {
			t.Run(name, func(t *testing.T) {
				failing := true
				r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) { fail(cfg, &failing) }))
				r.raise(itemFailed("item:1"))
				row, _ := r.open(alice, "item:1")
				ds := r.deliveries(row.ID)
				if len(f.Sent()) != 0 || len(ds) != 1 || ds[0].State != toast.DeliveryPending || ds[0].Attempts != 1 {
					t.Fatalf("after a failed check: pushes %d, deliveries %+v; want none sent and one held attempt", len(f.Sent()), ds)
				}
				failing = false
				r.h.Advance(2 * time.Second)
				if n := len(f.Sent()); n != 1 {
					t.Errorf("pushes after the check recovered = %d, want 1", n)
				}
			})
		}
	})
	t.Run("Muted is never called for a LockedBoth kind and a nil Muted mutes nothing", func(t *testing.T) {
		var kinds []string
		r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) {
			cfg.Muted = func(_ context.Context, _, kind, _ string) (bool, error) {
				kinds = append(kinds, kind)
				return true, nil
			}
		}))
		r.raise(password("acc:1"), itemFailed("item:1"))
		if slices.Contains(kinds, testdata.KindPassword) || !slices.Contains(kinds, testdata.KindItemFailed) {
			t.Errorf("Muted asked for %v, want item.failed and never the locked kind", kinds)
		}
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want the locked one alone, the muted one unsent", n)
		}
		r2, f2, _ := newPushRig(t)
		r2.raise(itemFailed("item:1"))
		if n := len(f2.Sent()); n != 1 {
			t.Errorf("pushes with a nil Muted = %d, want 1", n)
		}
	})
	t.Run("an inactive account's unlocked delivery expires unsent", func(t *testing.T) {
		r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) {
			cfg.Active = func(context.Context, string) (bool, error) { return false, nil }
		}))
		r.raise(itemFailed("item:1"), password("acc:1"))
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryExpired {
			t.Errorf("deliveries = %+v, want one expired", ds)
		}
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want the locked notice owed to the holder alone", n)
		}
	})
}

func TestDevicesAtSend(t *testing.T) {
	t.Run("AllDevices reads the grants live at the hold's end", func(t *testing.T) {
		f := &FakeSender{}
		r := newGrantRig(t, WithSender(f))
		r.everything(alice)
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		r.raise(itemFailed("item:1"))
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		r.h.Advance(30 * time.Second)
		if n := len(f.Sent()); n != 2 {
			t.Errorf("pushes at the hold's end = %d, want both devices", n)
		}
	})
	t.Run("a filter that matches nothing lists the toast with no delivery", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		in := itemFailed("item:1")
		in.Devices = toast.AtSeq(1) // before the device's grant was made, at head 5
		r.raise(in)
		row, _ := r.open(alice, "item:1")
		if row.Push.State != toast.PushNone || len(r.deliveries(row.ID)) != 0 || len(f.Sent()) != 0 {
			t.Errorf("row = %+v, want no delivery and no push", row.Push)
		}
		if page := r.list(testdata.Session(alice), toast.ListQuery{}); len(page.Toasts) != 1 {
			t.Errorf("listed %d, want the toast listed", len(page.Toasts))
		}
	})
}

func TestGrantAtSend(t *testing.T) {
	f := &FakeSender{}
	f.Answer(http.StatusServiceUnavailable, 0)
	r, _, _ := newPushRig(t, WithSender(f))
	r.raise(itemFailed("item:1"))
	r.endGrants(toast.End{Account: alice, Seq: 6, AccountWide: true})
	r.h.Advance(2 * time.Second)
	row, _ := r.open(alice, "item:1")
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryExpired || len(f.Sent()) != 1 {
		t.Errorf("deliveries = %+v after %d pushes; want the retry to the ended grant expired unsent", ds, len(f.Sent()))
	}
}

func TestSendAuthorization(t *testing.T) {
	t.Run("a demoted receiver's toast leaves the sender", func(t *testing.T) {
		rights := testdata.NewRights()
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f), WithConfig(func(cfg *toast.Config) { cfg.Authorize = rights.Authorize }))
		r.raise(itemFailed("item:1"))
		rights.Demote(alice)
		r.h.Advance(2 * time.Second)
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryExpired {
			t.Errorf("deliveries = %+v, want the retry expired", ds)
		}
		if got := r.counter("toast_push_total", "unauthorized"); got != 1 {
			t.Errorf("toast_push_total{unauthorized} = %v, want 1", got)
		}
		if row.State != toast.Open {
			t.Errorf("row = %v, want it kept", row.State)
		}
	})
	t.Run("a narrow key listing a toast it fails expires none of the holder's deliveries", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		if page := r.list(testdata.Key(alice, false), toast.ListQuery{}); len(page.Toasts) != 0 {
			t.Fatalf("the narrow key listed %d", len(page.Toasts))
		}
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryPending {
			t.Errorf("deliveries = %+v, want still pending", ds)
		}
		r.h.Advance(2 * time.Second)
		if n := len(f.Sent()); n != 2 {
			t.Errorf("pushes = %d, want the retry sent", n)
		}
	})
}

func TestSurface(t *testing.T) {
	t.Run("B-47i: a looking person whose only focused page is on another window gets the push", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		if err := r.svc.Report(t.Context(), testdata.Session(alice), "page", true, false); err != nil {
			t.Fatalf("Report: %v", err)
		}
		r.raise(itemFailed("item:1"))
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want 1", n)
		}
	})
	t.Run("B-47j: a kind with In the app off pops nowhere while the person looks", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {Browser: true}}, nil))
		r.h.Look(alice, "page")
		r.raise(itemFailed("item:1"))
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes = %d, want 0 while looking", n)
		}
		if page := r.list(testdata.Session(alice), toast.ListQuery{}); len(page.Toasts) != 1 {
			t.Errorf("listed %d, want it in For you", len(page.Toasts))
		}
	})
	t.Run("B-47k: turning off only In the browser cancels pending and held deliveries and keeps the row", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.h.Look(alice, "page")
		r.h.Away(alice, "page")
		r.raise(itemFailed("item:2"))
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {InApp: true}}, nil))
		pending, _ := r.open(alice, "item:1")
		held, _ := r.open(alice, "item:2")
		if ds := r.deliveries(pending.ID); len(ds) != 1 || ds[0].State != toast.DeliveryExpired {
			t.Errorf("pending deliveries = %+v, want expired", ds)
		}
		if held.Push.State != toast.PushNone || held.State != toast.Open || pending.State != toast.Open {
			t.Errorf("rows = %v/%v push %v, want both open and the held one unpushed", pending.State, held.State, held.Push.State)
		}
		r.h.Advance(time.Hour)
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want the first attempt alone", n)
		}
	})
}

func TestAlwaysOnSend(t *testing.T) {
	t.Run("B-47a: a LockedBoth toast raised while the holder looks reaches every subscription with no hold", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		r.h.Look(alice, "page")
		r.raise(password("acc:1"))
		if n := len(f.Sent()); n != 2 {
			t.Errorf("pushes = %d, want both devices at once", n)
		}
	})
	atSeq := func(t *testing.T, locked bool) (*rig, *FakeSender, toast.Created, toast.Created) {
		t.Helper()
		f := &FakeSender{}
		r := newRig(t, WithSender(f))
		r.svc.MarkReady()
		r.everything(alice)
		at := func(seq uint64) {
			r.h.SetHead(seq)
			r.update(func(tx toast.Tx) error { return tx.PutCursorAndCheckpoint(toast.Cursor{Seq: seq}) })
		}
		at(4)
		before := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
		at(6)
		after := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		r.h.Advance(time.Minute)
		in := itemFailed("acc:5")
		if locked {
			in = password("acc:5")
		}
		in.Devices = toast.AtSeq(5)
		r.commit(func(s *toast.Service, txn toast.Txn) error {
			return errors.Join(s.Raise(txn, in), s.EndGrants(txn, toast.End{Account: alice, Seq: 5, AccountWide: true}))
		})
		return r, f, before, after
	}
	t.Run("B-47b and B-47c: a grant the entry ended receives it, one enrolled after its Seq never does", func(t *testing.T) {
		_, f, before, _ := atSeq(t, true)
		if sent := f.Sent(); len(sent) != 1 || sent[0].SubscriptionID != before.ID {
			t.Errorf("pushes = %+v, want the grant made before Seq 5 alone", sent)
		}
	})
	t.Run("B-47d: an unlocked AtSeq row never targets an ended grant", func(t *testing.T) {
		_, f, _, _ := atSeq(t, false)
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes = %d, want none", n)
		}
	})
	t.Run("B-47h: a send while the checkpoint is below Head waits for the reader's commit", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.SetHead(7)
		r.raise(password("acc:1"))
		r.h.Advance(time.Minute)
		if n := len(f.Sent()); n != 0 {
			t.Fatalf("pushes behind the head = %d, want 0", n)
		}
		r.commit(func(s *toast.Service, txn toast.Txn) error { return s.Advance(txn, toast.Cursor{Seq: 7}) })
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes once the checkpoint reached the head = %d, want 1", n)
		}
	})
}

func TestBurstFoldCloses(t *testing.T) {
	r, f, _ := newPushRig(t)
	r.better(1, 3, "sonarr")
	members := r.ofKind(alice, testdata.KindReleaseBetter)
	if n := len(f.Sent()); n != 3 {
		t.Fatalf("pushes of the first 3 members = %d, want 3", n)
	}
	r.better(4, 1, "sonarr")
	fold, ok := r.open(alice, foldSubject("sonarr", r.clock.Now()))
	if !ok {
		t.Fatal("no fold formed at the 4th member")
	}
	pushes := pushesOf(t, f, fold.ID)
	if len(pushes) != 1 {
		t.Fatalf("fold pushes = %d, want 1", len(pushes))
	}
	closes, _ := cp(t, pushes[0])["closes"].([]any)
	var ids []string
	for _, c := range closes {
		pair, _ := c.([]any)
		if len(pair) == 2 {
			id, _ := pair[0].(string)
			ids = append(ids, id)
		}
	}
	for _, m := range members {
		if !slices.Contains(ids, m.ID) {
			t.Errorf("the fold's closes %v miss member %s", ids, m.ID)
		}
	}
	if len(ids) != 3 || pushes[0].Urgency != "low" {
		t.Errorf("closes = %v, urgency %q; want the 3 members and low", ids, pushes[0].Urgency)
	}
}

func TestLoopGauges(t *testing.T) {
	r := newGrantRig(t)
	r.raise(itemFailed("item:1"))
	gauge := func(name string) float64 {
		t.Helper()
		fams, err := r.reg.Gather(t.Context())
		if err != nil {
			t.Fatalf("Gather: %v", err)
		}
		f, ok := measure.Find(fams, "fixture_"+name)
		if !ok {
			t.Fatalf("%s not gathered", name)
		}
		s, _ := f.Sample()
		return s.Value
	}
	if got, want := gauge("toast_delivery_deadline_timestamp_seconds"), float64(serviceStart.Add(30*time.Second).Unix()); got != want {
		t.Errorf("deadline = %v, want the held row's hold end %v", got, want)
	}
	if got, want := gauge("toast_delivery_last_success_timestamp_seconds"), float64(serviceStart.Unix()); got != want {
		t.Errorf("last success = %v, want the pass's time %v", got, want)
	}
}
