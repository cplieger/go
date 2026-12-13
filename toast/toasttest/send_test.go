package toasttest

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
	"github.com/cplieger/go/webpush"
	"github.com/cplieger/go/webpush/pushtest"
)

// sendOnce raises in for alice after scripting f, and answers the row and
// its delivery to alice's device.
func sendOnce(t *testing.T, script func(f *FakeSender), in toast.Toast) (*rig, *FakeSender, toast.Created, toast.ToastRow, toast.DeliveryRow) {
	t.Helper()
	f := &FakeSender{}
	script(f)
	r, _, c := newPushRig(t, WithSender(f))
	r.raise(in)
	row, _ := r.open(alice, in.Subject)
	var d toast.DeliveryRow
	for _, ds := range r.deliveries(row.ID) {
		if ds.SubscriptionID == c.ID {
			d = ds
		}
	}
	return r, f, c, row, d
}

func answering(status int, retryAfter time.Duration) func(*FakeSender) {
	return func(f *FakeSender) { f.Answer(status, retryAfter) }
}

func failing(t *testing.T, reason webpush.Reason) func(*FakeSender) {
	t.Helper()
	err := webpushFailure(t, reason)
	return func(f *FakeSender) { f.fail(err) }
}

func TestAnswers(t *testing.T) {
	t.Run("2xx accepts the delivery and records the subscription's last success", func(t *testing.T) {
		r, f, c, _, d := sendOnce(t, answering(http.StatusCreated, 0), itemFailed("item:1"))
		sub, _ := r.subscription(c.ID)
		if d.State != toast.DeliveryAccepted || len(f.Sent()) != 1 || !sub.LastOKAt.Equal(r.clock.Now()) || !sub.LastPushAt.Equal(r.clock.Now()) {
			t.Errorf("delivery %v, subscription %+v", d.State, sub)
		}
	})
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run("a "+http.StatusText(status)+" deletes the subscription and its delivery", func(t *testing.T) {
			r, _, c, row, _ := sendOnce(t, answering(status, 0), itemFailed("item:1"))
			if _, found := r.subscription(c.ID); found {
				t.Error("the subscription is kept")
			}
			if ds := r.deliveries(row.ID); len(ds) != 0 {
				t.Errorf("deliveries = %+v, want none", ds)
			}
			lines := r.log.named("toast.subscription.pruned")
			if len(lines) != 1 || lines[0].attrs["code"] != "gone" || lines[0].attrs["subscription_id"] != c.ID || lines[0].attrs["push_host"] != "fcm.googleapis.com" {
				t.Errorf("pruned lines = %+v", lines)
			}
			if inst, _ := r.installation(c.Installation); inst.EndedAt.IsZero() {
				t.Error("the installation left with no live grant has no ended_at")
			}
		})
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest} {
		t.Run("a "+http.StatusText(status)+" keeps the subscription, fails an unlocked delivery and starts the refusal state once", func(t *testing.T) {
			f := &FakeSender{}
			f.Answer(status, 0)
			f.Answer(status, 0)
			r, _, c := newPushRig(t, WithSender(f))
			r.raise(itemFailed("item:1"), itemFailed("item:2"))
			row, _ := r.open(alice, "item:1")
			if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryFailed {
				t.Errorf("deliveries = %+v, want failed", ds)
			}
			if _, found := r.subscription(c.ID); !found {
				t.Error("the subscription was deleted")
			}
			lines := r.log.named("toast.host.refusing")
			if len(lines) != 1 || lines[0].attrs["code"] != "4xx" || lines[0].attrs["push_host"] != "fcm.googleapis.com" {
				t.Errorf("refusing lines = %+v, want one with the status class", lines)
			}
			r.raise(itemFailed("item:3"))
			if lines := r.log.named("toast.host.accepting"); len(lines) != 1 {
				t.Errorf("accepting lines = %+v, want one once the host accepts", lines)
			}
		})
	}
	t.Run("a locked delivery a 401 refuses retries on its schedule", func(t *testing.T) {
		r, _, _, _, d := sendOnce(t, answering(http.StatusUnauthorized, 0), password("acc:1"))
		if d.State != toast.DeliveryPending || !d.NextAt.Equal(r.clock.Now().Add(2*time.Second)) {
			t.Errorf("delivery = %+v, want pending for 2 s", d)
		}
	})
	t.Run("a 413 fails the delivery and is logged once per kind", func(t *testing.T) {
		r, _, _, _, d := sendOnce(t, answering(http.StatusRequestEntityTooLarge, 0), itemFailed("item:1"))
		if d.State != toast.DeliveryFailed {
			t.Errorf("delivery = %v, want failed", d.State)
		}
		if lines := r.log.named("toast.payload.oversize"); len(lines) != 1 || lines[0].attrs["kind"] != testdata.KindItemFailed {
			t.Errorf("oversize lines = %+v", lines)
		}
	})
	for _, status := range []int{http.StatusTooManyRequests, http.StatusNotAcceptable} {
		t.Run("a "+http.StatusText(status)+" with Retry-After retries then and holds the host's gate", func(t *testing.T) {
			r, f, _, _, d := sendOnce(t, answering(status, 30*time.Second), itemFailed("item:1"))
			now := r.clock.Now()
			if d.State != toast.DeliveryPending || !d.NextAt.Equal(now.Add(30*time.Second)) {
				t.Errorf("delivery = %+v, want pending for the Retry-After", d)
			}
			r.raise(itemFailed("item:2"))
			second, _ := r.open(alice, "item:2")
			ds := r.deliveries(second.ID)
			if len(f.Sent()) != 1 || len(ds) != 1 || ds[0].State != toast.DeliveryPending || ds[0].NextAt.Before(now.Add(29*time.Second)) {
				t.Errorf("pushes %d, second delivery %+v; want it held by the gate, unsent", len(f.Sent()), ds)
			}
		})
	}
	t.Run("a 5xx retries after 2 s", func(t *testing.T) {
		r, _, _, _, d := sendOnce(t, answering(http.StatusServiceUnavailable, 0), itemFailed("item:1"))
		if d.State != toast.DeliveryPending || d.Attempts != 1 || !d.NextAt.Equal(r.clock.Now().Add(2*time.Second)) {
			t.Errorf("delivery = %+v, want pending for 2 s", d)
		}
	})
	t.Run("a transport failure retries as a 5xx and its debug line carries the cause, never the endpoint", func(t *testing.T) {
		r, _, _, _, d := sendOnce(t, failing(t, webpush.ReasonTransport), itemFailed("item:1"))
		if d.State != toast.DeliveryPending || !d.NextAt.Equal(r.clock.Now().Add(2*time.Second)) {
			t.Errorf("delivery = %+v, want pending for 2 s", d)
		}
		lines := r.log.named("toast.delivery.attempt")
		if len(lines) != 1 || lines[0].level != slog.LevelDebug || lines[0].attrs["cause"] != "reset" || lines[0].attrs["code"] != string(webpush.ReasonTransport) {
			t.Errorf("attempt lines = %+v", lines)
		}
		for _, l := range *r.log.lines {
			for k, v := range l.attrs {
				if strings.Contains(v, "/fcm/send") {
					t.Errorf("line %s attr %s holds the endpoint: %q", l.msg, k, v)
				}
			}
		}
	})
	t.Run("a proxy failure starts the refusal state once, fails an unlocked delivery and keeps a locked one", func(t *testing.T) {
		f := &FakeSender{}
		srv := pushtest.NewServer(t)
		p := pushtest.NewProxy(t, srv)
		p.SetStatus(http.StatusProxyAuthRequired)
		f.fail(proxyFailure(t, proxyAt("ftp")))
		for range 2 {
			f.fail(proxyFailure(t, http.ProxyURL(p.URL())))
		}
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.raise(itemFailed("item:2"), password("acc:1"))
		for _, s := range []string{"item:1", "item:2"} {
			row, _ := r.open(alice, s)
			if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryFailed {
				t.Errorf("%s deliveries = %+v, want failed", s, ds)
			}
		}
		locked, _ := r.open(alice, "acc:1")
		if ds := r.deliveries(locked.ID); len(ds) != 1 || ds[0].State != toast.DeliveryPending {
			t.Errorf("locked deliveries = %+v, want kept pending", ds)
		}
		if lines := r.log.named("toast.host.refusing"); len(lines) != 1 || lines[0].attrs["code"] != "proxy" {
			t.Errorf("refusing lines = %+v, want one with code proxy", lines)
		}
	})
	t.Run("a payload refusal fails the delivery", func(t *testing.T) {
		r, _, _, _, d := sendOnce(t, failing(t, webpush.ReasonPayload), itemFailed("item:1"))
		if d.State != toast.DeliveryFailed || len(r.log.named("toast.payload.oversize")) != 1 {
			t.Errorf("delivery %v, oversize lines %d", d.State, len(r.log.named("toast.payload.oversize")))
		}
	})
	for _, reason := range []webpush.Reason{webpush.ReasonTTL, webpush.ReasonTopic, webpush.ReasonUrgency} {
		t.Run("a "+string(reason)+" refusal fails the delivery as toast's bug, never retried", func(t *testing.T) {
			r, f, _, _, d := sendOnce(t, failing(t, reason), itemFailed("item:1"))
			r.h.Advance(time.Minute)
			if d.State != toast.DeliveryFailed || len(f.Sent()) != 1 {
				t.Errorf("delivery %v after %d pushes, want failed after 1", d.State, len(f.Sent()))
			}
			if lines := r.log.named("toast.send.refused"); len(lines) != 1 || lines[0].attrs["code"] != string(reason) {
				t.Errorf("send.refused lines = %+v", lines)
			}
		})
	}
	t.Run("a host off the list is pruned with no send", func(t *testing.T) {
		r, f, c := newPushRig(t)
		sub, _ := r.subscription(c.ID)
		sub.Endpoint = "https://push.example.com/device"
		r.update(func(tx toast.Tx) error { return tx.PutSubscription(sub) })
		r.raise(itemFailed("item:1"))
		if _, found := r.subscription(c.ID); found || len(f.Sent()) != 0 {
			t.Errorf("subscription kept %v, pushes %d; want pruned unsent", found, len(f.Sent()))
		}
		if lines := r.log.named("toast.subscription.pruned"); len(lines) != 1 || lines[0].attrs["code"] != "host_removed" {
			t.Errorf("pruned lines = %+v", lines)
		}
	})
	t.Run("a stored row webpush refuses is pruned with no send", func(t *testing.T) {
		r, f, c := newPushRig(t)
		sub, _ := r.subscription(c.ID)
		sub.Auth = "AAAA"
		r.update(func(tx toast.Tx) error { return tx.PutSubscription(sub) })
		r.raise(itemFailed("item:1"))
		if _, found := r.subscription(c.ID); found || len(f.Sent()) != 0 {
			t.Errorf("subscription kept %v, pushes %d; want pruned unsent", found, len(f.Sent()))
		}
		if lines := r.log.named("toast.subscription.pruned"); len(lines) != 1 || lines[0].attrs["code"] != "refused" {
			t.Errorf("pruned lines = %+v", lines)
		}
	})
	t.Run("a subscription made under another key is pruned with no send", func(t *testing.T) {
		r, f, c := newPushRig(t)
		sub, _ := r.subscription(c.ID)
		sub.KeyID = "another-key"
		r.update(func(tx toast.Tx) error { return tx.PutSubscription(sub) })
		r.raise(itemFailed("item:1"))
		if _, found := r.subscription(c.ID); found || len(f.Sent()) != 0 {
			t.Errorf("subscription kept %v, pushes %d; want pruned unsent", found, len(f.Sent()))
		}
		if lines := r.log.named("toast.subscription.pruned"); len(lines) != 1 || lines[0].attrs["code"] != "key_mismatch" {
			t.Errorf("pruned lines = %+v", lines)
		}
	})
	t.Run("under 1 s of TTL left the delivery expires unsent", func(t *testing.T) {
		in := itemFailed("item:1")
		in.At = serviceStart.Add(time.Minute - 4*time.Hour + 500*time.Millisecond)
		r, f, _, _, d := sendOnce(t, func(*FakeSender) {}, in)
		if d.State != toast.DeliveryExpired || len(f.Sent()) != 0 || r.counter("toast_push_total", "expired") != 1 {
			t.Errorf("delivery %v, pushes %d; want expired unsent and counted", d.State, len(f.Sent()))
		}
	})
}

func TestRetries(t *testing.T) {
	t.Run("no failure count or 401 deletes a subscription", func(t *testing.T) {
		f := &FakeSender{}
		for range 10 {
			f.Answer(http.StatusUnauthorized, 0)
		}
		r, _, c := newPushRig(t, WithSender(f))
		for i := range 10 {
			r.raise(itemFailed("item:" + string(rune('a'+i))))
		}
		if _, found := r.subscription(c.ID); !found || len(f.Sent()) != 10 {
			t.Errorf("subscription kept %v after %d refusals, want kept after 10", found, len(f.Sent()))
		}
	})
	t.Run("a locked delivery still retries on day 6", func(t *testing.T) {
		f := &FakeSender{}
		for range 200 {
			f.Answer(http.StatusServiceUnavailable, 0)
		}
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(password("acc:1"))
		row, _ := r.open(alice, "acc:1")
		for range 6 * 24 {
			r.h.Advance(time.Hour)
		}
		ds := r.deliveries(row.ID)
		if len(ds) != 1 || ds[0].State != toast.DeliveryPending || ds[0].Attempts < 100 {
			t.Errorf("deliveries on day 6 = %+v, want still pending after hourly attempts", ds)
		}
	})
	t.Run("an unlocked delivery stops after 3 attempts in 60 s", func(t *testing.T) {
		f := &FakeSender{}
		for range 5 {
			f.Answer(http.StatusServiceUnavailable, 0)
		}
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.h.Advance(2 * time.Second)
		r.h.Advance(8 * time.Second)
		r.h.Advance(time.Minute)
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryFailed || len(f.Sent()) != 3 {
			t.Errorf("deliveries = %+v after %d pushes, want failed after 3", ds, len(f.Sent()))
		}
		if lines := r.log.named("toast.delivery.budget_spent"); len(lines) != 1 || lines[0].attrs["kind"] != testdata.KindItemFailed {
			t.Errorf("budget_spent lines = %+v", lines)
		}
	})
	t.Run("a gate hold past 60 s from the first attempt ends an unlocked delivery's budget", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		f.Answer(http.StatusTooManyRequests, 90*time.Second)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(itemFailed("item:1"))
		r.raise(itemFailed("item:2"))
		r.h.Advance(2 * time.Second)
		row, _ := r.open(alice, "item:1")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryFailed || len(f.Sent()) != 2 {
			t.Errorf("deliveries = %+v after %d pushes; want the held retry failed unsent", ds, len(f.Sent()))
		}
	})
	t.Run("a Retry-After past 60 s ends an unlocked delivery's budget", func(t *testing.T) {
		_, _, _, _, d := sendOnce(t, answering(http.StatusTooManyRequests, 2*time.Minute), itemFailed("item:1"))
		if d.State != toast.DeliveryFailed {
			t.Errorf("delivery = %v, want failed", d.State)
		}
	})
}

func TestTTL(t *testing.T) {
	f := &FakeSender{}
	f.Answer(http.StatusServiceUnavailable, 0)
	r := newGrantRig(t, WithSender(f))
	r.everything(alice)
	r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	r.raise(itemFailed("item:1"))
	r.h.Advance(30 * time.Second)
	r.h.Advance(2 * time.Second)
	sent := f.Sent()
	if len(sent) != 2 || sent[0].TTL != 4*time.Hour-30*time.Second || sent[1].TTL != 4*time.Hour-32*time.Second {
		t.Errorf("pushes = %+v, want the TTL left after the hold and again at the retry", sent)
	}
}

func TestPushPayload(t *testing.T) {
	t.Run("a locked kind's outer words are the generic ones and its own travel in data.cp.words", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(password("acc:1"))
		p := f.Sent()[0]
		n, c := notification(t, p), cp(t, p)
		words, _ := c["words"].(map[string]any)
		if n["title"] != "Account security notice" || words["title"] != "Your password changed" || c["locked"] != true {
			t.Errorf("notification %v, words %v", n["title"], words)
		}
		if n["requireInteraction"] != true || p.Urgency != "high" {
			t.Errorf("requireInteraction %v, urgency %q; want true and high for Critical", n["requireInteraction"], p.Urgency)
		}
	})
	mention := toast.Toast{Kind: testdata.KindMention, Subject: "post:1", To: toast.Person(alice), Facts: map[string]any{"author": "Bob", "post": "1"}}
	t.Run("a Private kind's outer words are its nameless variant, its own words the named copy", func(t *testing.T) {
		f := &FakeSender{}
		r := newGrantRig(t, WithSender(f))
		r.everything(alice)
		shown := false
		req := subscribeReq(newDevice(t, 1))
		req.Private = &shown
		r.subscribe(testdata.Session(alice), req)
		r.h.Advance(time.Minute)
		r.raise(mention)
		p := f.Sent()[0]
		words, _ := cp(t, p)["words"].(map[string]any)
		if notification(t, p)["title"] != "Someone mentioned you" || words["title"] != "Bob mentioned you" {
			t.Errorf("outer %v, words %v", notification(t, p)["title"], words)
		}
	})
	t.Run("a private subscription, the default, gets the nameless variant and no named copy", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(mention)
		p := f.Sent()[0]
		if _, named := cp(t, p)["words"]; named || notification(t, p)["title"] != "Someone mentioned you" || cp(t, p)["private"] != true {
			t.Errorf("payload = %v", p.Payload)
		}
	})
	t.Run("a replacement of an accepted push is silent and coalesced at 2 minutes", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(itemFailed("item:1"))
		r.h.Advance(30 * time.Second)
		r.raise(toast.Toast{Kind: testdata.KindItemFailed, Subject: "item:1", To: toast.Starter(alice), Facts: map[string]any{"item": "item:1 again"}})
		if n := len(f.Sent()); n != 1 {
			t.Fatalf("pushes before the coalescing ends = %d, want 1", n)
		}
		r.h.Advance(90 * time.Second)
		sent := f.Sent()
		if len(sent) != 2 || notification(t, sent[1])["silent"] != true || notification(t, sent[1])["title"] != "item:1 again failed" {
			t.Fatalf("pushes = %d, want a silent replacement with the newest words", len(sent))
		}
		if _, silent := notification(t, sent[0])["silent"]; silent {
			t.Error("the first push is silent")
		}
	})
}

func TestSubscriptionExpiryPrune(t *testing.T) {
	f := &FakeSender{}
	r := newGrantRig(t, WithSender(f))
	r.everything(alice)
	req := subscribeReq(newDevice(t, 1))
	req.Expires = serviceStart.Add(time.Minute)
	c := r.subscribe(testdata.Session(alice), req)
	r.h.Advance(2 * time.Minute)
	r.raise(itemFailed("item:1"))
	row, _ := r.open(alice, "item:1")
	if _, found := r.subscription(c.ID); found || len(f.Sent()) != 0 || len(r.deliveries(row.ID)) != 0 {
		t.Errorf("subscription kept %v, pushes %d; want it and its delivery deleted with no send", found, len(f.Sent()))
	}
	if got := r.counter("toast_push_total", "pruned"); got != 1 {
		t.Errorf("toast_push_total{pruned} = %v, want 1", got)
	}
	if lines := r.log.named("toast.subscription.pruned"); len(lines) != 1 || lines[0].attrs["code"] != "expired" {
		t.Errorf("pruned lines = %+v", lines)
	}
}

// racingStore commits a replacement raise once the first transaction the
// loop opens after the armed commit returns, and fails the test on a
// PutPush for a row no read of the same Update answered.
type racingStore struct {
	*MemStore
	t       *testing.T
	replace func(tx toast.Tx) error
	skip    atomic.Int64 // transactions to let return before the replace
}

func (s *racingStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	err := s.MemStore.Update(ctx, func(tx toast.Tx) error { return fn(&watchTx{Tx: tx, t: s.t, read: map[string]bool{}}) })
	s.returned(ctx)
	return err
}

func (s *racingStore) View(ctx context.Context, fn func(toast.Tx) error) error {
	err := s.MemStore.View(ctx, fn)
	s.returned(ctx)
	return err
}

func (s *racingStore) In(txn toast.Txn) (toast.Tx, error) {
	if w, ok := txn.Unwrap().(*watchTx); ok {
		return w, nil
	}
	return s.MemStore.In(txn)
}

func (s *racingStore) returned(ctx context.Context) {
	if s.replace == nil || s.skip.Add(-1) >= 0 {
		return
	}
	replace := s.replace
	s.replace = nil
	if err := s.MemStore.Update(ctx, replace); err != nil {
		s.t.Errorf("replace: %v", err)
	}
}

// watchTx records the rows its reads answered.
type watchTx struct {
	toast.Tx
	t    *testing.T
	read map[string]bool
}

func (w *watchTx) seen(rows []toast.ToastRow, err error) ([]toast.ToastRow, error) {
	for i := range rows {
		w.read[rows[i].ID] = true
	}
	return rows, err
}

func (w *watchTx) Undecided(limit int) ([]toast.ToastRow, error) {
	return w.seen(w.Tx.Undecided(limit))
}

func (w *watchTx) HeldDue(before time.Time, limit int) ([]toast.ToastRow, error) {
	return w.seen(w.Tx.HeldDue(before, limit))
}

func (w *watchTx) ToastsOf(receiver string, r toast.Range) ([]toast.ToastRow, string, error) {
	rows, next, err := w.Tx.ToastsOf(receiver, r)
	_, _ = w.seen(rows, nil)
	return rows, next, err
}

func (w *watchTx) PutPush(id string, p toast.Push) error {
	if !w.read[id] {
		w.t.Errorf("PutPush(%s) for a row no read of this Update answered", id)
	}
	return w.Tx.PutPush(id, p)
}

func TestDecisionInOneUpdate(t *testing.T) {
	clk := NewClock(serviceStart)
	store := &racingStore{MemStore: NewMemStore(0, clk.Now), t: t}
	f := &FakeSender{}
	h := NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f))
	svc := h.Service()
	svc.MarkReady()
	if err := store.Update(t.Context(), func(tx toast.Tx) error {
		return tx.PutPreferences(toast.PreferencesRow{Account: alice, Preset: testdata.PresetEverything})
	}); err != nil {
		t.Fatalf("PutPreferences: %v", err)
	}
	if _, err := svc.Subscribe(t.Context(), testdata.Session(alice), subscribeReq(newDevice(t, 1))); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	h.Advance(time.Minute)
	raise := func(item string) func(toast.Txn) error {
		return func(txn toast.Txn) error {
			return svc.Raise(txn, toast.Toast{Kind: testdata.KindItemFailed, Subject: "item:1", To: toast.Starter(alice), Facts: map[string]any{"item": item}})
		}
	}
	store.replace = func(tx toast.Tx) error { return raise("replaced")(toast.WrapTxn(tx)) }
	store.skip.Store(1)
	h.Commit(raise("first"))
	h.Advance(2 * time.Minute)
	sent := f.Sent()
	if len(sent) == 0 || notification(t, sent[len(sent)-1])["title"] != "replaced failed" {
		t.Fatalf("pushes = %d, want the replacement pushed with its own words", len(sent))
	}
}

// appleRig is a ready rig whose alice's only subscription shows names and
// is on Apple's declarative host with an origin of n bytes after https://,
// as a hand-edited file could hold.
func appleRig(t *testing.T, n int) (*rig, *FakeSender) {
	t.Helper()
	f := &FakeSender{}
	r := newGrantRig(t, WithSender(f))
	r.everything(alice)
	shown := false
	req := subscribeReq(newDevice(t, 1))
	req.Private = &shown
	c := r.subscribe(testdata.Session(alice), req)
	sub, _ := r.subscription(c.ID)
	sub.Endpoint, sub.Origin = "https://web.push.apple.com/device", "https://"+strings.Repeat("a", n)
	r.update(func(tx toast.Tx) error { return tx.PutSubscription(sub) })
	r.h.Advance(time.Minute)
	return r, f
}

func TestPayloadCuts(t *testing.T) {
	mention := func(post string) toast.Toast {
		return toast.Toast{Kind: testdata.KindMention, Subject: "post:" + post, To: toast.Person(alice), Facts: map[string]any{"author": "Bob", "post": post}}
	}
	t.Run("a payload the named copy takes over MaxPayload is sent without it, at its measured size", func(t *testing.T) {
		r, f := appleRig(t, 1800)
		r.raise(mention("1"))
		sent := f.Sent()
		if len(sent) != 1 {
			t.Fatalf("pushes = %d, want 1", len(sent))
		}
		if _, named := cp(t, sent[0])["words"]; named || sent[0].size > webpush.MaxPayload {
			t.Errorf("size %d, named copy %v; want it cut to fit %d", sent[0].size, named, webpush.MaxPayload)
		}
		if nav, _ := notification(t, sent[0])["navigate"].(string); !strings.HasSuffix(nav, "/notifications/open/"+cp(t, sent[0])["id"].(string)) {
			t.Errorf("navigate = %q, want the landing in the declarative envelope", nav)
		}
	})
	t.Run("a payload over MaxPayload after every cut fails unsent, logged once per kind", func(t *testing.T) {
		r, f := appleRig(t, 3000)
		r.raise(mention("1"))
		r.raise(mention("2"))
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes = %d, want none", n)
		}
		row, _ := r.open(alice, "post:2")
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != toast.DeliveryFailed {
			t.Errorf("deliveries = %+v, want failed", ds)
		}
		if lines := r.log.named("toast.payload.oversize"); len(lines) != 1 || lines[0].attrs["kind"] != testdata.KindMention {
			t.Errorf("oversize lines = %+v, want one for the kind", lines)
		}
	})
}

func TestUndecodableRow(t *testing.T) {
	r, _, _ := newPushRig(t)
	now := r.clock.Now()
	for _, id := range []string{"gone-1", "gone-2"} {
		r.update(func(tx toast.Tx) error {
			return tx.PutToast(toast.ToastRow{
				ID: id, Receiver: alice, Kind: "kind.removed", Subject: "s:" + id, Route: "/x",
				RaisedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), State: toast.Open, Push: toast.Push{State: toast.PushNew},
			})
		})
	}
	r.h.Advance(0)
	for _, id := range []string{"gone-1", "gone-2"} {
		if got := r.toast(id); got.State != toast.Expired {
			t.Errorf("%s = %v, want closed expired", id, got.State)
		}
	}
	if lines := r.log.named("toast.row.undecodable"); len(lines) != 1 || lines[0].attrs["kind"] != "kind.removed" {
		t.Errorf("undecodable lines = %+v, want one for the kind", lines)
	}
}

// missingStore answers ErrNoToast to every PutPush, as a store bug would.
type missingStore struct{ *MemStore }

func (s *missingStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	return s.MemStore.Update(ctx, func(tx toast.Tx) error { return fn(&missingTx{Tx: tx}) })
}

func (s *missingStore) In(txn toast.Txn) (toast.Tx, error) {
	if m, ok := txn.Unwrap().(*missingTx); ok {
		return m, nil
	}
	return s.MemStore.In(txn)
}

type missingTx struct{ toast.Tx }

func (*missingTx) PutPush(string, toast.Push) error { return toast.ErrNoToast }

func TestStoreMissing(t *testing.T) {
	clk := NewClock(serviceStart)
	store := &missingStore{MemStore: NewMemStore(0, clk.Now)}
	logs := newCapture()
	h := NewHarness(t, testdata.Table(), clk, store, store.Expire, withLogger(logs))
	svc := h.Service()
	h.Commit(func(txn toast.Txn) error {
		return errors.Join(svc.Raise(txn, itemFailed("item:1")), svc.Raise(txn, itemFailed("item:2")))
	})
	lines := logs.named("toast.store.missing")
	if len(lines) != 1 || lines[0].level != slog.LevelError || lines[0].attrs["toast_id"] == "" {
		t.Errorf("missing lines = %+v, want one error naming a toast", lines)
	}
	if lines := logs.named("toast.store.unavailable"); len(lines) != 0 {
		t.Errorf("store.unavailable lines = %+v; the Update commits the other decisions", lines)
	}
}
