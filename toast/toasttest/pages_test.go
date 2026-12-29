package toasttest

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// sent answers how many pushes went out.
func sent(f *FakeSender) int { return len(f.Sent()) }

// shown is what a page says of alice's open toast on subject as it stands.
func shown(r *rig, subject string) toast.Shown {
	r.t.Helper()
	row, ok := r.open(alice, subject)
	if !ok {
		r.t.Fatalf("no open toast on %s", subject)
	}
	return toast.Shown{ID: row.ID, Rev: row.Rev}
}

func (r *rig) pushState(subject string) toast.PushState {
	r.t.Helper()
	row, _ := r.open(alice, subject)
	return row.Push.State
}

func TestOffer(t *testing.T) {
	t.Run("with no page open a toast goes to the browser at once", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(itemFailed("item:1"))
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want 1", n)
		}
	})
	t.Run("a page that says nothing lets it go after 10 seconds", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.OpenPage(alice)
		raised := r.clock.Now()
		r.raise(itemFailed("item:1"))
		if row, _ := r.open(alice, "item:1"); row.Push != (store.Push{State: toast.PushOffered, HoldUntil: raised.Add(10 * time.Second)}) {
			t.Fatalf("push = %+v, want offered for 10 seconds", row.Push)
		}
		r.h.Advance(9 * time.Second)
		if n := sent(f); n != 0 {
			t.Errorf("pushes after 9 seconds = %d, want 0", n)
		}
		r.h.Advance(time.Second)
		if n := sent(f); n != 1 {
			t.Errorf("pushes after 10 seconds = %d, want 1", n)
		}
	})
	t.Run("a page that shows it keeps it from the browser and leaves it open", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		r.h.Advance(9 * time.Second)
		r.h.Shown(alice, shown(r, "item:1"))
		r.h.Advance(time.Hour)
		if n := sent(f); n != 0 {
			t.Errorf("pushes = %d, want 0", n)
		}
		if row, ok := r.open(alice, "item:1"); !ok || row.Push.State != toast.PushNone {
			t.Errorf("row = %+v, want open with no push", row)
		}
	})
	t.Run("a burst goes 10 seconds after its first text, with the newest", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.OpenPage(alice)
		for i := range 5 {
			in := itemFailed("item:1")
			in.Facts["item"] = fmt.Sprintf("text %d", i)
			r.raise(in)
			r.h.Advance(2 * time.Second)
		}
		got := f.Sent()
		if len(got) != 1 || notification(t, got[0])["title"] != "text 4 failed" {
			t.Errorf("pushes = %+v, want one with the newest text", got)
		}
	})
	t.Run("a page's word on an older text takes nothing back", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		old := shown(r, "item:1")
		r.raise(itemFailed("item:1"))
		r.h.Shown(alice, old)
		r.h.Advance(10 * time.Second)
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want 1", n)
		}
	})
	t.Run("a text after one that was shown has 10 seconds of its own", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		r.h.Shown(alice, shown(r, "item:1"))
		r.h.Advance(9 * time.Second)
		r.raise(itemFailed("item:1"))
		r.h.Advance(9 * time.Second)
		if n := sent(f); n != 0 {
			t.Errorf("pushes 9 seconds after the second text = %d, want 0", n)
		}
		r.h.Advance(time.Second)
		if n := sent(f); n != 1 {
			t.Errorf("pushes 10 seconds after the second text = %d, want 1", n)
		}
	})
	t.Run("another account's page is no page of alice's", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.h.OpenPage(bob)
		r.raise(itemFailed("item:1"))
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want 1", n)
		}
	})
}

func TestPageEnds(t *testing.T) {
	t.Run("a page counts for 10 seconds after its end", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		end := r.h.OpenPage(alice)
		end()
		r.h.Advance(9 * time.Second)
		r.raise(itemFailed("item:1"))
		if got := r.pushState("item:1"); got != toast.PushOffered {
			t.Errorf("9 seconds after the end = %v, want offered", got)
		}
		r.h.Advance(time.Second)
		r.raise(itemFailed("item:2"))
		if got := r.pushState("item:2"); got != toast.PushSent || sent(f) != 1 {
			t.Errorf("10 seconds after the end = %v with %d pushes, want sent", got, sent(f))
		}
	})
	t.Run("one of two pages ends, twice", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		end := r.h.OpenPage(alice)
		r.h.OpenPage(alice)
		end()
		end()
		r.h.Advance(time.Minute)
		r.raise(itemFailed("item:1"))
		if got := r.pushState("item:1"); got != toast.PushOffered {
			t.Errorf("with one page left = %v, want offered", got)
		}
	})
	t.Run("a page that comes back counts on past the first one's end", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		r.h.OpenPage(alice)()
		end := r.h.OpenPage(alice)
		r.h.Advance(time.Minute)
		end()
		r.h.Advance(5 * time.Second)
		r.raise(itemFailed("item:1"))
		if got := r.pushState("item:1"); got != toast.PushOffered {
			t.Errorf("5 seconds after the second end = %v, want offered", got)
		}
	})
}

func TestShown(t *testing.T) {
	t.Run("only a reader's own open toast is taken back, and every other id is answered alike", func(t *testing.T) {
		rights := testdata.NewRights()
		r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) { cfg.Authorize = rights.Authorize }))
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		one := shown(r, "item:1")
		r.h.Shown(bob, one)
		r.h.Shown(alice, toast.Shown{ID: "none", Rev: one.Rev})
		if err := r.svc.Shown(t.Context(), testdata.Key(alice, true), []toast.Shown{one}); err != nil {
			t.Errorf("Shown by a key = %v, want nil", err)
		}
		rights.Demote(alice)
		r.h.Shown(alice, one)
		if got := r.toast(one.ID).Push.State; got != toast.PushOffered {
			t.Errorf("push = %v, want still offered", got)
		}
		if n := sent(f); n != 0 {
			t.Errorf("pushes = %d, want 0", n)
		}
	})
	t.Run("a push that has gone and a toast that is closed stay as they are", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		r.raise(itemFailed("item:1"), itemFailed("item:2"))
		gone, closed := shown(r, "item:1"), shown(r, "item:2")
		r.closeSubject("item:2", toast.Resolved)
		was := r.toast(closed.ID)
		r.h.Shown(alice, gone, toast.Shown{ID: closed.ID, Rev: was.Rev})
		if ds := r.deliveries(gone.ID); r.toast(gone.ID).Push.State != toast.PushSent || len(ds) != 1 || ds[0].State != store.DeliveryAccepted {
			t.Errorf("deliveries of the sent one = %+v, want accepted", ds)
		}
		if got := r.toast(closed.ID); got.Push != was.Push || got.State != toast.Closed {
			t.Errorf("the closed one = %+v, want unchanged", got)
		}
	})
	t.Run("more than 100 are refused", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		err := r.svc.Shown(t.Context(), testdata.Session(alice), make([]toast.Shown, 101))
		fields, ok := errors.AsType[errcode.FieldErrors](err)
		if !ok || len(fields) != 1 || fields[0].Path != "shown" || fields[0].Code != errcode.FieldRange {
			t.Errorf("Shown of 101 = %v, want shown out of range", err)
		}
		r.h.Shown(alice, make([]toast.Shown, 100)...)
	})
	t.Run("one kept for the hourly summary is left out of it", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		for i := range 22 {
			r.raise(itemFailed(fmt.Sprintf("item:%d", i)))
		}
		r.h.Shown(alice, shown(r, "item:20"), shown(r, "item:21"))
		r.h.Advance(time.Hour)
		if n := sent(f); n != 20 {
			t.Errorf("pushes = %d, want the 20 under the cap and no summary", n)
		}
		if rows := r.ofKind(alice, "capped"); len(rows) != 0 {
			t.Errorf("summaries = %+v, want none", rows)
		}
	})
	t.Run("an app that never calls PageOpen is told once", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		r.raise(itemFailed("item:1"))
		r.h.Shown(alice, shown(r, "item:1"))
		r.h.Shown(alice, shown(r, "item:1"))
		if lines := r.log.named("toast.page.uncounted"); len(lines) != 1 {
			t.Errorf("lines = %+v, want one", lines)
		}
		r2, _, _ := newPushRig(t)
		r2.h.OpenPage(bob)()
		r2.raise(itemFailed("item:1"))
		r2.h.Shown(alice, shown(r2, "item:1"))
		if lines := r2.log.named("toast.page.uncounted"); len(lines) != 0 {
			t.Errorf("lines where a page was counted = %+v, want none", lines)
		}
		r3 := newRig(t)
		r3.raise(itemFailed("item:1"))
		r3.h.Shown(alice, shown(r3, "item:1"))
		if lines := r3.log.named("toast.page.uncounted"); len(lines) != 0 {
			t.Errorf("lines in the process's first seconds = %+v, want none", lines)
		}
	})
}

func TestHoldThenOffer(t *testing.T) {
	var changed []string
	f := &FakeSender{}
	r, _, _ := newPushRig(t, WithSender(f), WithOnChange(func(receiver string) { changed = append(changed, receiver) }))
	r.h.OpenPage(alice)
	r.sync(testdata.KindItemStalled)
	r.sync(testdata.KindItemStalled, itemStalled("item:1", "import"))
	held := shown(r, "item:1")
	r.h.Shown(alice, held)
	if got := r.pushState("item:1"); got != toast.PushHeld {
		t.Fatalf("push while it holds = %v, want held whatever a page says", got)
	}
	changed = nil
	r.h.Advance(10 * time.Minute)
	told := shown(r, "item:1")
	if told.Rev <= held.Rev || !slices.Equal(changed, []string{alice}) {
		t.Errorf("at the hold's end: Rev %d after %d, OnChange %v; want a newer one and alice told once", told.Rev, held.Rev, changed)
	}
	if got := r.pushState("item:1"); got != toast.PushOffered || sent(f) != 0 {
		t.Errorf("at the hold's end = %v with %d pushes, want offered", got, sent(f))
	}
	r.h.Shown(alice, held)
	r.h.Advance(10 * time.Second)
	if n := sent(f); n != 1 {
		t.Errorf("pushes 10 seconds after the hold = %d, want 1", n)
	}
}

func TestHoldOutlastsTheSwitch(t *testing.T) {
	r, f, _ := newPushRig(t)
	r.sync(testdata.KindItemStalled)
	r.sync(testdata.KindItemStalled, itemStalled("item:1", "import"))
	r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemStalled: {InApp: true}}))
	held := shown(r, "item:1")
	if got := r.pushState("item:1"); got != toast.PushHeld {
		t.Fatalf("push once the browser is off = %v, want held for the pages", got)
	}
	r.h.Advance(10 * time.Minute)
	if told := shown(r, "item:1"); told.Rev <= held.Rev || r.pushState("item:1") != toast.PushNone || sent(f) != 0 {
		t.Errorf("at the hold's end: Rev %d after %d, push %v, %d pushes; want a newer Rev and none", told.Rev, held.Rev, r.pushState("item:1"), sent(f))
	}
}

// TestOfferOverARetry holds a retry of an older text back while the newer
// one is offered to a page.
func TestOfferOverARetry(t *testing.T) {
	setup := func(t *testing.T) (*rig, *FakeSender) {
		t.Helper()
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		r.h.Advance(9 * time.Second)
		if n := sent(f); n != 1 {
			t.Fatalf("pushes while the newer text is offered = %d, want the first attempt alone", n)
		}
		return r, f
	}
	t.Run("nobody shows it: the one send goes", func(t *testing.T) {
		r, f := setup(t)
		r.h.Advance(time.Second)
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); sent(f) != 2 || len(ds) != 1 || ds[0].State != store.DeliveryAccepted {
			t.Errorf("pushes = %d, deliveries = %+v; want the retry accepted", sent(f), ds)
		}
	})
	t.Run("a page shows it: the retry ends", func(t *testing.T) {
		r, f := setup(t)
		r.h.Shown(alice, shown(r, "item:1"))
		r.h.Advance(time.Hour)
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); sent(f) != 1 || len(ds) != 1 || ds[0].State != store.DeliveryExpired {
			t.Errorf("pushes = %d, deliveries = %+v; want the retry expired unsent", sent(f), ds)
		}
	})
	t.Run("a new process holds it back for its first 10 seconds too", func(t *testing.T) {
		r, _ := setup(t)
		f2 := &FakeSender{}
		r.restart(WithSender(f2))
		r.readyAt(5)
		r.h.Advance(9 * time.Second)
		if n := sent(f2); n != 0 {
			t.Errorf("pushes 9 seconds into the new process = %d, want 0", n)
		}
		r.h.Advance(time.Second)
		if n := sent(f2); n != 1 {
			t.Errorf("pushes 10 seconds into the new process = %d, want 1", n)
		}
	})
	t.Run("the cap keeps the newer text: the older one's retry ends", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		for i := range 20 {
			r.raise(itemFailed(fmt.Sprintf("item:%d", i)))
		}
		r.raise(itemFailed("item:0"))
		r.h.Advance(time.Minute)
		if n := sent(f); n != 20 || r.pushState("item:0") != toast.PushCapped {
			t.Errorf("pushes = %d with item:0 %v, want the 20 first attempts and item:0 capped", n, r.pushState("item:0"))
		}
	})
	t.Run("an offer that a replacement comes due in keeps it a replacement", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(itemFailed("item:1"))
		r.raise(itemFailed("item:1"))
		r.h.OpenPage(alice)
		r.h.Advance(115 * time.Second)
		r.raise(itemFailed("item:1"))
		r.h.Advance(5 * time.Second)
		r.h.Advance(5 * time.Second)
		got := f.Sent()
		if len(got) != 2 || notification(t, got[1])["silent"] != true {
			t.Errorf("pushes = %+v, want the second silent, as it replaces the first", got)
		}
	})
	t.Run("an offer brings no replacement forward", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(itemFailed("item:1"))
		r.raise(itemFailed("item:1"))
		r.h.OpenPage(alice)
		r.raise(itemFailed("item:1"))
		r.h.Advance(119 * time.Second)
		if n := sent(f); n != 1 {
			t.Errorf("pushes in the 2 minutes after the first = %d, want none more", n)
		}
		r.h.Advance(time.Second)
		if n := sent(f); n != 2 {
			t.Errorf("pushes 2 minutes after the first = %d, want the replacement", n)
		}
	})
	t.Run("a page shows the older text's retry away", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.h.OpenPage(alice)
		r.h.Shown(alice, shown(r, "item:1"))
		r.h.Advance(time.Hour)
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want the first attempt alone", n)
		}
	})
}

func TestLockedKnowsNoPage(t *testing.T) {
	t.Run("a page's word leaves its retry", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.h.OpenPage(alice)
		r.raise(password("acc:1"))
		r.h.Shown(alice, shown(r, "acc:1"))
		r.h.Advance(time.Minute)
		if n := sent(f); n != 2 {
			t.Errorf("pushes = %d, want the attempt and its retry", n)
		}
	})
	for name, closeIt := range map[string]func(*toast.Service) func(*testing.T, string) error{
		"dismissed": func(s *toast.Service) func(*testing.T, string) error {
			return func(t *testing.T, id string) error { return s.Dismiss(t.Context(), testdata.Session(alice), id) }
		},
		"seen": func(s *toast.Service) func(*testing.T, string) error {
			return func(t *testing.T, id string) error { return s.MarkSeen(t.Context(), testdata.Session(alice), id) }
		},
	} {
		t.Run(name+" elsewhere it still goes", func(t *testing.T) {
			f := &FakeSender{}
			f.Answer(http.StatusServiceUnavailable, 0)
			f.Answer(http.StatusServiceUnavailable, 0)
			r, _, _ := newPushRig(t, WithSender(f))
			r.raise(password("acc:1"), itemFailed("item:1"))
			first := sent(f)
			for _, subject := range []string{"acc:1", "item:1"} {
				if err := closeIt(r.svc)(t, shown(r, subject).ID); err != nil {
					t.Fatalf("close %s: %v", subject, err)
				}
			}
			r.h.Advance(time.Minute)
			if n := sent(f) - first; n != 1 {
				t.Errorf("pushes after the close = %d, want the locked one's retry alone", n)
			}
		})
	}
	t.Run("dismissed elsewhere it stays on the devices that have it", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(password("acc:1"), itemFailed("item:1"))
		item := shown(r, "item:1").ID
		for _, subject := range []string{"acc:1", "item:1"} {
			if err := r.svc.Dismiss(t.Context(), testdata.Session(alice), shown(r, subject).ID); err != nil {
				t.Fatalf("Dismiss %s: %v", subject, err)
			}
		}
		r.raise(itemFailed("item:2"))
		got := f.Sent()
		closes, _ := cp(t, got[len(got)-1])["closes"].([]any)
		if first, _ := append(closes, nil)[0].([]any); len(closes) != 1 || first[0] != item {
			t.Errorf("the next push closes %v, want the other toast alone", closes)
		}
	})
	t.Run("dismissed and then closed by the app it does not", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(password("acc:1"))
		if err := r.svc.Dismiss(t.Context(), testdata.Session(alice), shown(r, "acc:1").ID); err != nil {
			t.Fatalf("Dismiss: %v", err)
		}
		r.closeSubject("acc:1", toast.Resolved)
		r.h.Advance(time.Minute)
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want the first attempt alone", n)
		}
	})
	t.Run("an account the app no longer knows still gets it", func(t *testing.T) {
		rights := testdata.NewRights()
		r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) { cfg.Authorize = rights.Authorize }))
		rights.Demote(alice)
		r.raise(password("acc:1"), itemFailed("item:1"))
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want the notice about the account alone", n)
		}
	})
	t.Run("closed by the app it does not", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(password("acc:1"))
		r.closeSubject("acc:1", toast.Resolved)
		r.h.Advance(time.Minute)
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want the first attempt alone", n)
		}
	})
}

// TestOfferAtStart is the first 10 seconds of a process, when a page may
// not have come back yet.
func TestOfferAtStart(t *testing.T) {
	f := &FakeSender{}
	r := newGrantRig(t, WithSender(f))
	r.everything(alice)
	r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	r.raise(itemFailed("item:1"), password("acc:1"))
	locked, _ := r.open(alice, "acc:1")
	if got := f.Sent(); len(got) != 1 || cp(t, got[0])["id"] != locked.ID {
		t.Fatalf("pushes at start = %+v, want the locked toast alone", got)
	}
	r.h.Advance(9 * time.Second)
	if n := sent(f); n != 1 {
		t.Errorf("pushes in the first 9 seconds = %d, want the locked one alone", n)
	}
	r.h.Advance(time.Second)
	if n := sent(f); n != 2 {
		t.Errorf("pushes at 10 seconds = %d, want 2", n)
	}
	r.raise(itemFailed("item:2"))
	if n := sent(f); n != 3 {
		t.Errorf("pushes of a raise after the first 10 seconds = %d, want 3", n)
	}
}
