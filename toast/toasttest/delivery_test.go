package toasttest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// newPushRig is a ready rig past the start's 10 seconds whose alice takes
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
	r.commit(func(context.Context, *toast.Service, *sqlitestore.Tx) error { return nil })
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
				cfg.Active = func(context.Context, *sqlitestore.Tx, string) (bool, error) {
					if *failing {
						return false, errors.New("account store down")
					}
					return true, nil
				}
			},
			"Muted": func(cfg *toast.Config, failing *bool) {
				cfg.Muted = func(context.Context, *sqlitestore.Tx, string, string, string) (bool, error) {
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
				if len(f.Sent()) != 0 || len(ds) != 1 || ds[0].State != store.DeliveryPending || ds[0].Attempts != 1 {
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
			cfg.Muted = func(_ context.Context, _ *sqlitestore.Tx, _, kind, _ string) (bool, error) {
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
			cfg.Active = func(context.Context, *sqlitestore.Tx, string) (bool, error) { return false, nil }
		}))
		r.raise(itemFailed("item:1"), password("acc:1"))
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryExpired {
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
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryExpired || len(f.Sent()) != 1 {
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
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryExpired {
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
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryPending {
			t.Errorf("deliveries = %+v, want still pending", ds)
		}
		r.h.Advance(2 * time.Second)
		if n := len(f.Sent()); n != 2 {
			t.Errorf("pushes = %d, want the retry sent", n)
		}
	})
}

func TestSurface(t *testing.T) {
	t.Run("a kind with In the app off, which no page shows, goes to the browser after the offer", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {Browser: true}}))
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		r.h.Advance(10 * time.Second)
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want 1", n)
		}
		if page := r.list(testdata.Session(alice), toast.ListQuery{}); len(page.Toasts) != 1 {
			t.Errorf("listed %d, want it in For you", len(page.Toasts))
		}
	})
	t.Run("turning off only In the browser cancels pending and offered deliveries and keeps the row", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:2"))
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {InApp: true}}))
		pending, _ := r.open(alice, "item:1")
		offered, _ := r.open(alice, "item:2")
		if ds := r.deliveries(pending.ID); len(ds) != 1 || ds[0].State != store.DeliveryExpired {
			t.Errorf("pending deliveries = %+v, want expired", ds)
		}
		if offered.Push.State != toast.PushNone || offered.State != toast.Open || pending.State != toast.Open {
			t.Errorf("rows = %v/%v push %v, want both open and the offered one unpushed", pending.State, offered.State, offered.Push.State)
		}
		r.h.Advance(time.Hour)
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want the first attempt alone", n)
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

// gauge answers the value of the rig's unlabeled gauge name.
func (r *rig) gauge(name string) float64 {
	r.t.Helper()
	fams, err := r.reg.Gather(r.t.Context())
	if err != nil {
		r.t.Fatalf("Gather: %v", err)
	}
	f, ok := measure.Find(fams, "fixture_"+name)
	if !ok {
		r.t.Fatalf("%s not gathered", name)
	}
	s, _ := f.Sample()
	return s.Value
}

func TestLoopGauges(t *testing.T) {
	const deadline, last = "toast_delivery_deadline_timestamp_seconds", "toast_delivery_last_success_timestamp_seconds"
	t.Run("the deadline is the end of the offered row's offer", func(t *testing.T) {
		r := newGrantRig(t)
		r.raise(itemFailed("item:1"))
		if got, want := r.gauge(deadline), float64(serviceStart.Add(10*time.Second).Unix()); got != want {
			t.Errorf("deadline = %v, want the end of the offer %v", got, want)
		}
		if got, want := r.gauge(last), float64(serviceStart.Unix()); got != want {
			t.Errorf("last success = %v, want the pass's time %v", got, want)
		}
	})
	t.Run("an idle loop's deadline stays ahead and a pass runs at it", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		row := offeredTo(r)
		r.h.Advance(10 * time.Second)
		if n := len(pushesOf(t, f, row.ID)); n != 1 {
			t.Fatalf("pushes at the offer's end = %d, want 1", n)
		}
		sent := r.clock.Now()
		if got, want := r.gauge(deadline), float64(sent.Add(time.Minute).Unix()); got != want {
			t.Errorf("deadline after the send = %v, want a minute ahead %v", got, want)
		}
		r.h.Advance(time.Minute)
		if got, want := r.gauge(last), float64(sent.Add(time.Minute).Unix()); got != want {
			t.Errorf("last success = %v, want the idle pass at the deadline %v", got, want)
		}
		if got, want := r.gauge(deadline), float64(sent.Add(2*time.Minute).Unix()); got != want {
			t.Errorf("deadline after the idle pass = %v, want %v", got, want)
		}
	})
}

// restartOn starts a new process on r's file, sending through f and ready at head 5, with a registry of its own metrics.
func (r *rig) restartOn(f *FakeSender, opts ...HarnessOption) *rig {
	r.t.Helper()
	h := NewHarness(r.t, testdata.Table(), r.clock, r.db, append(opts, WithSender(f), withLogger(r.log))...)
	h.SetHead(5)
	h.Service().MarkReady()
	reg := measure.NewRegistry("fixture", measure.WithLogger(slog.New(slog.DiscardHandler)))
	for _, m := range h.Service().Metrics() {
		if err := reg.Register(m); err != nil {
			r.t.Fatalf("Register: %v", err)
		}
	}
	return &rig{t: r.t, h: h, db: r.db, clock: r.clock, log: r.log, reg: reg, svc: h.Service()}
}

// TestHarnessFailsAFailedPushLookup re-runs itself, since the Harness
// fails the *testing.T it holds: the child's push lookup cannot read the
// store, and the child must fail naming it.
func TestHarnessFailsAFailedPushLookup(t *testing.T) {
	if os.Getenv("TOAST_LOOKUP_CHILD") == "1" {
		r, _, _ := newPushRig(t)
		f := &FakeSender{}
		f.sending = func() { storetest.FailReads(t, r.db, errReadDown) }
		r2 := r.restartOn(f)
		r2.raise(password("acc:1"))
		if n := len(f.Sent()); n != 1 {
			t.Fatalf("pushes = %d, want 1", n)
		}
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHarnessFailsAFailedPushLookup$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TOAST_LOOKUP_CHILD=1")
	out, err := cmd.CombinedOutput()
	if want := "Harness: read the subscription of a push: " + errReadDown.Error(); err == nil || !strings.Contains(string(out), want) {
		t.Errorf("child = %v, want it failed with %q:\n%s", err, want, out)
	}
}

func TestSendRetriesAfterAStoreError(t *testing.T) {
	r, _, _ := newPushRig(t)
	f := &FakeSender{}
	r2 := r.restartOn(f)
	mend := breaks(t, r.db, "update on toast_sends when new.state <> 1")
	r2.raise(password("acc:1"))
	mend()
	if n := len(f.Sent()); n != 1 {
		t.Fatalf("pushes = %d, want the 1 whose record failed", n)
	}
	row, _ := r.open(alice, "acc:1")
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryPending {
		t.Fatalf("deliveries = %+v, want one still pending", ds)
	}
	if got := r2.counter("toast_push_total", "accepted"); got != 0 {
		t.Errorf("toast_push_total{accepted} after the failed record = %v, want 0", got)
	}
	r2.h.Advance(999 * time.Millisecond)
	if n := len(f.Sent()); n != 1 {
		t.Errorf("pushes before the backoff = %d, want 1", n)
	}
	r2.h.Advance(time.Millisecond)
	if n := len(f.Sent()); n != 2 {
		t.Errorf("pushes at the backoff = %d, want the retry", n)
	}
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryAccepted {
		t.Errorf("deliveries = %+v, want accepted", ds)
	}
	if got := r2.counter("toast_push_total", "accepted"); got != 1 {
		t.Errorf("toast_push_total{accepted} = %v, want 1", got)
	}
}

func TestRolledBackPassSpendsNoCap(t *testing.T) {
	r, _, _ := newPushRig(t)
	f := &FakeSender{}
	r2 := r.restartOn(f)
	r2.h.Advance(30 * time.Second)
	var first []toast.Toast
	for i := range 19 {
		first = append(first, itemFailed(fmt.Sprintf("item:%d", i)))
	}
	r2.raise(first...)
	mend := breaks(t, r.db, "update of push on toast_messages when new.push = 4")
	r2.raise(itemFailed("item:last"))
	mend()
	r2.h.Advance(time.Second)
	if row, _ := r.open(alice, "item:last"); row.Push.State != toast.PushSent {
		t.Errorf("the 20th toast after a rolled-back pass = %+v, want sent", row.Push)
	}
	if got := r2.counter("toast_push_total", "capped"); got != 0 {
		t.Errorf("toast_push_total{capped} = %v, want 0", got)
	}
	mend = breaks(t, r.db, "update of push on toast_messages when new.push = 5")
	r2.raise(itemFailed("item:over"))
	mend()
	r2.h.Advance(time.Second)
	if row, _ := r.open(alice, "item:over"); row.Push.State != toast.PushCapped {
		t.Errorf("the 21st toast = %+v, want capped", row.Push)
	}
	if got := r2.counter("toast_push_total", "capped"); got != 1 {
		t.Errorf("toast_push_total{capped} after a rolled-back pass capped it once = %v, want 1", got)
	}
}

// whileReading answers an option under which one save, given to between, lands
// while a send reads the rows it is built from: the read stays on the file as
// it was, and the save that sends finds it changed.
func (r *rig) whileReading() (between func(fn func(*store.Tx) error) (landed func()), during HarnessOption) {
	var armed atomic.Pointer[func(*store.Tx) error]
	during = WithConfig(func(cfg *toast.Config) {
		authorize := cfg.Authorize
		cfg.Authorize = func(ctx context.Context, tx *sqlitestore.Tx, p toast.Principal, kind, subject string) bool {
			if fn := armed.Swap(nil); fn != nil {
				saved := make(chan error, 1)
				go func() { saved <- save(r.t.Context(), r.db, r.clock, 0, *fn) }()
				if err := <-saved; err != nil {
					r.t.Errorf("the save beside the read: %v", err)
				}
			}
			return authorize(ctx, tx, p, kind, subject)
		}
	})
	return func(fn func(*store.Tx) error) func() {
		armed.Store(&fn)
		return func() {
			if armed.Load() != nil {
				r.t.Fatal("no save landed while the send read its rows")
			}
		}
	}, during
}

func TestSendBuiltFromOlderRowsWaits(t *testing.T) {
	r, _, _ := newPushRig(t)
	f := &FakeSender{}
	between, during := r.whileReading()
	r2 := r.restartOn(f, during)
	r2.h.Advance(30 * time.Second)
	done := between(func(tx *store.Tx) error {
		row, _, err := tx.OpenToast(alice, "item:1")
		if err != nil {
			return err
		}
		row.Facts = map[string]any{"item": "renamed"}
		return tx.PutToast(&row)
	})
	r2.raise(itemFailed("item:1"))
	done()
	pushes := f.Sent()
	if len(pushes) != 1 {
		t.Fatalf("pushes = %d, want 1", len(pushes))
	}
	if title := notification(t, pushes[0])["title"]; title != "renamed failed" {
		t.Errorf("title = %q, want the words of the row as the Update read it", title)
	}
}

func TestSendBuiltFromAnOlderSubscriptionWaits(t *testing.T) {
	const apple = "https://web.push.apple.com/device-1"
	cases := []struct {
		name   string
		apple  bool // the subscription is on Apple's host before the raise
		change func(*store.Tx, *store.Subscription, *store.Delivery) error
		pushed func(t *testing.T, p Push) bool
	}{
		{
			name: "binding",
			change: func(tx *store.Tx, s *store.Subscription, _ *store.Delivery) error {
				s.Binding = "rebound"
				return tx.PutSubscription(s)
			},
			pushed: func(t *testing.T, p Push) bool { return cp(t, p)["binding"] == "rebound" },
		},
		{
			name: "endpoint",
			change: func(tx *store.Tx, s *store.Subscription, _ *store.Delivery) error {
				keys, err := s.Open(testdata.Sealer())
				if err != nil {
					return err
				}
				keys.Endpoint, s.Binding = apple, "moved"
				return errors.Join(s.Seal(testdata.Sealer(), keys), tx.PutSubscription(s))
			},
			pushed: func(_ *testing.T, p Push) bool { return p.Payload["web_push"] != nil },
		},
		{
			name: "language",
			change: func(tx *store.Tx, s *store.Subscription, _ *store.Delivery) error {
				s.Lang = "ja"
				return tx.PutSubscription(s)
			},
			pushed: func(t *testing.T, p Push) bool { return notification(t, p)["lang"] == "ja" },
		},
		{
			name:  "origin",
			apple: true,
			change: func(tx *store.Tx, s *store.Subscription, _ *store.Delivery) error {
				s.Origin = "https://moved.example.com"
				return tx.PutSubscription(s)
			},
			pushed: func(t *testing.T, p Push) bool {
				return strings.HasPrefix(fmt.Sprint(notification(t, p)["navigate"]), "https://moved.example.com/")
			},
		},
		{
			name: "private flag",
			change: func(tx *store.Tx, s *store.Subscription, _ *store.Delivery) error {
				s.Private = !s.Private
				return tx.PutSubscription(s)
			},
			pushed: func(t *testing.T, p Push) bool { return cp(t, p)["private"] == false },
		},
		{
			name: "replace",
			change: func(tx *store.Tx, _ *store.Subscription, d *store.Delivery) error {
				d.HasAt = serviceStart
				return tx.PutDelivery(d)
			},
			pushed: func(t *testing.T, p Push) bool { return notification(t, p)["silent"] == true },
		},
	}
	for _, c := range cases {
		t.Run("a changed "+c.name+" sends the rebuilt message", func(t *testing.T) {
			r, _, created := newPushRig(t)
			if c.apple {
				r.moveSub(created.ID, func(k *store.Keys) { k.Endpoint = apple })
			}
			f := &FakeSender{}
			between, during := r.whileReading()
			r2 := r.restartOn(f, during)
			r2.h.Advance(30 * time.Second)
			done := between(func(tx *store.Tx) error {
				row, _, err := tx.OpenToast(alice, "item:1")
				if err != nil {
					return err
				}
				ds, err := tx.DeliveriesOf(row.ID)
				if err != nil || len(ds) != 1 {
					return errors.Join(err, errors.New("want one delivery to change"))
				}
				sub, _, err := tx.Subscription(ds[0].SubscriptionID)
				if err != nil {
					return err
				}
				return c.change(tx, &sub, &ds[0])
			})
			r2.raise(itemFailed("item:1"))
			done()
			pushes := f.Sent()
			if len(pushes) != 1 {
				t.Fatalf("pushes = %d, want 1", len(pushes))
			}
			if !c.pushed(t, pushes[0]) {
				t.Errorf("push = %v, want the message built from the changed rows", pushes[0].Payload)
			}
		})
	}
}

func TestSendRetriesAfterAHeadError(t *testing.T) {
	r, f, _ := newPushRig(t)
	var down atomic.Bool
	h := NewHarness(t, testdata.Table(), r.clock, r.db, WithSender(f), WithConfig(func(cfg *toast.Config) {
		cfg.Head = func(context.Context, *sqlitestore.Tx) (uint64, error) {
			if down.Load() {
				return 0, errors.New("log down")
			}
			return 5, nil
		}
	}))
	h.Service().MarkReady()
	before := len(f.Sent())
	down.Store(true)
	h.Commit(func(ctx context.Context, tx *sqlitestore.Tx) error {
		return h.Service().Raise(ctx, tx, password("acc:1"))
	})
	if n := len(f.Sent()) - before; n != 0 {
		t.Fatalf("pushes while the head is unread = %d, want 0", n)
	}
	down.Store(false)
	h.Advance(time.Second)
	if n := len(f.Sent()) - before; n != 1 {
		t.Errorf("pushes at the backoff = %d, want 1", n)
	}
}

// TestMoreThanOnePassTakes goes on at once with what one save left over.
func TestMoreThanOnePassTakes(t *testing.T) {
	r := newRig(t)
	r.everything(alice)
	r.h.Advance(time.Minute)
	many := make([]toast.Toast, 300)
	for i := range many {
		many[i] = itemFailed(fmt.Sprintf("item:%d", i))
	}
	r.raise(many...)
	r.h.Advance(0)
	r.h.Advance(0)
	if err := r.look(func(tx *store.Tx) error {
		left, err := tx.Undecided(10)
		if len(left) != 0 {
			t.Errorf("toasts nobody decided on = %d and more, want none without the clock moving", len(left))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSendChecksTheLog reads the log right before each send: an entry that
// came after the pass holds it back.
func TestSendChecksTheLog(t *testing.T) {
	var reads, armed atomic.Int64
	r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) {
		head := cfg.Head
		cfg.Head = func(ctx context.Context, tx *sqlitestore.Tx) (uint64, error) {
			if armed.Load() == 1 && reads.Add(1) > 1 { // the pass reads it first
				return 6, nil
			}
			return head(ctx, tx)
		}
	}))
	r.raiseNow(password("acc:1"))
	armed.Store(1)
	r.h.Advance(0)
	if n := len(f.Sent()); n != 0 {
		t.Fatalf("pushes with an entry not read = %d, want 0", n)
	}
	armed.Store(0)
	r.h.SetHead(6)
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.Advance(ctx, tx, toast.Cursor{Seq: 6})
	})
	if n := len(f.Sent()); n != 1 {
		t.Errorf("pushes once it is read = %d, want 1", n)
	}
}

// TestAFailingQuestionHoldsNobodyElse lets the app's own query fail for one
// kind: its push is tried within its budget, and the others go out.
func TestAFailingQuestionHoldsNobodyElse(t *testing.T) {
	r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) {
		cfg.Muted = func(ctx context.Context, tx *sqlitestore.Tx, _, kind, _ string) (bool, error) {
			if kind != testdata.KindItemFailed {
				return false, nil
			}
			_, err := tx.ExecContext(ctx, "select no_such_column from toast_choices")
			return false, err
		}
	}))
	r.h.Advance(30 * time.Second)
	r.raise(itemFailed("item:1"))
	r.raise(password("acc:1"))
	if n := len(f.Sent()); n != 1 {
		t.Errorf("pushes beside the one whose question fails = %d, want the notice at once", n)
	}
	row, _ := r.open(alice, "item:1")
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].Attempts != 1 || ds[0].State != store.DeliveryPending {
		t.Errorf("deliveries = %+v, want one attempt counted and another to come", ds)
	}
	r.h.Advance(5 * time.Minute)
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryFailed {
		t.Errorf("deliveries after the budget = %+v, want failed", ds)
	}
}

// TestADamagedToastIsPutOff lets a toast's facts be unreadable once its push is
// due: the push ends within its budget and is not handed off for ever.
func TestADamagedToastIsPutOff(t *testing.T) {
	r, f, _ := newPushRig(t)
	f.Answer(http.StatusServiceUnavailable, 0)
	r.h.Advance(30 * time.Second)
	r.raise(itemFailed("item:1"))
	row, _ := r.open(alice, "item:1")
	if err := r.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, `update toast_messages set facts = '"a secret"' where id = ?`, row.ID)
		return err
	}); err != nil {
		t.Fatalf("damage the row: %v", err)
	}
	r.h.Advance(5 * time.Minute)
	if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryFailed || ds[0].Attempts < 2 {
		t.Errorf("deliveries after the budget = %+v, want failed after its attempts", ds)
	}
}
