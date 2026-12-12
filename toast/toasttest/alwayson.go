package toasttest

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// The always-on cases' holder, their start and the origin they subscribe on.
const (
	holder       = "holder"
	holderOrigin = "https://app.example.com"
)

var alwaysOnStart = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)

// AlwaysOn runs the always-on cases, the rules a LockedBoth kind keeps
// under every preset, on a Harness over stores made by newStore with the
// Harness's Clock and the testdata table, so a store runs them on its own
// storage too.
func AlwaysOn(t *testing.T, newStore func(t *testing.T, bound int, now func() time.Time) (toast.Store, func(ctx context.Context) error)) {
	for _, c := range alwaysOnCases {
		t.Run(c.name, func(t *testing.T) { c.run(t, newStore) })
	}
}

var alwaysOnCases = []struct {
	run  func(t *testing.T, newStore storeMaker)
	name string
}{
	{name: "a LockedBoth toast raised while the holder looks reaches every subscription with no hold", run: alwaysOnLooking},
	{name: "a grant the entry ended receives a LockedBoth toast, one enrolled after its Seq never does", run: alwaysOnAtSeqLocked},
	{name: "an unlocked AtSeq row never targets an ended grant", run: alwaysOnAtSeqUnlocked},
	{name: "a LockedBoth toast is never folded, capped or held, and a mute leaves it open", run: alwaysOnMute},
	{name: "a save that turns a LockedBoth kind off answers ErrKindLocked", run: alwaysOnSave},
	{name: "an informational raise never overwrites an open locked row", run: alwaysOnNoOverwrite},
	{name: "a locked raise over an open informational one closes it and pops", run: alwaysOnOverInfo},
	{name: "a locked send while the checkpoint is below Head waits for the reader's commit", run: alwaysOnBehindHead},
}

// kit is one always-on case's Harness, store, sender and log.
type kit struct {
	t      *testing.T
	h      *Harness
	svc    *toast.Service
	store  toast.Store
	sender *FakeSender
	log    *lineLog
}

// newKit is a ready Harness at head and checkpoint 5 whose holder takes
// every kind.
func newKit(t *testing.T, newStore storeMaker) *kit {
	t.Helper()
	clk := NewClock(alwaysOnStart)
	store, expire := newStore(t, 0, clk.Now)
	k := &kit{t: t, store: store, sender: &FakeSender{}, log: &lineLog{}}
	logger := WithConfig(func(cfg *toast.Config) { cfg.Logger = slog.New(k.log) })
	k.h = NewHarness(t, testdata.Table(), clk, store, expire, WithSender(k.sender), logger)
	k.svc = k.h.Service()
	k.svc.MarkReady()
	k.at(5)
	k.update(func(tx toast.Tx) error {
		return tx.PutPreferences(toast.PreferencesRow{Account: holder, Preset: testdata.PresetEverything})
	})
	return k
}

// at moves the head and the reader's checkpoint to seq.
func (k *kit) at(seq uint64) {
	k.t.Helper()
	k.h.SetHead(seq)
	k.update(func(tx toast.Tx) error { return tx.PutCursorAndCheckpoint(toast.Cursor{Seq: seq}) })
}

func (k *kit) update(fn func(tx toast.Tx) error) {
	k.t.Helper()
	if err := k.store.Update(k.t.Context(), fn); err != nil {
		k.t.Fatalf("Update: %v", err)
	}
}

func (k *kit) commit(fn func(s *toast.Service, txn toast.Txn) error) {
	k.t.Helper()
	k.h.Commit(func(txn toast.Txn) error { return fn(k.svc, txn) })
}

func (k *kit) raise(ts ...toast.Toast) {
	k.t.Helper()
	k.commit(func(s *toast.Service, txn toast.Txn) error {
		errs := make([]error, 0, len(ts))
		for i := range ts {
			errs = append(errs, s.Raise(txn, ts[i]))
		}
		return errors.Join(errs...)
	})
}

// subscribe enrols device n of the holder.
func (k *kit) subscribe(n int) toast.Created {
	k.t.Helper()
	c, err := k.svc.Subscribe(k.t.Context(), testdata.Session(holder), toast.SubscribeRequest{Subscription: device(k.t, n), Lang: "en", Origin: holderOrigin})
	if err != nil {
		k.t.Fatalf("Subscribe: %v", err)
	}
	return c
}

func (k *kit) open(subject string) (toast.ToastRow, bool) {
	k.t.Helper()
	var (
		row   toast.ToastRow
		found bool
	)
	err := k.store.View(k.t.Context(), func(tx toast.Tx) error {
		var err error
		row, found, err = tx.OpenToast(holder, subject)
		return err
	})
	if err != nil {
		k.t.Fatalf("OpenToast: %v", err)
	}
	return row, found
}

func (k *kit) toast(id string) toast.ToastRow {
	k.t.Helper()
	var row toast.ToastRow
	if err := k.store.View(k.t.Context(), func(tx toast.Tx) error {
		var err error
		row, _, err = tx.Toast(id)
		return err
	}); err != nil {
		k.t.Fatalf("Toast: %v", err)
	}
	return row
}

// device is a browser subscription on a listed push host with a fresh key.
func device(t *testing.T, n int) toast.Subscription {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatalf("rand: %v", err)
	}
	return toast.Subscription{
		Endpoint: fmt.Sprintf("https://fcm.googleapis.com/fcm/send/always-on-%d", n),
		P256dh:   base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
	}
}

func lockedToast(subject string) toast.Toast {
	return toast.Toast{Kind: testdata.KindPassword, Subject: subject, To: toast.Holder(holder), Facts: map[string]any{}}
}

func infoToast(subject string) toast.Toast {
	return toast.Toast{Kind: testdata.KindItemFailed, Subject: subject, To: toast.Starter(holder), Facts: map[string]any{"item": subject}}
}

func alwaysOnLooking(t *testing.T, newStore storeMaker) {
	k := newKit(t, newStore)
	k.subscribe(1)
	k.subscribe(2)
	k.h.Advance(time.Minute)
	k.h.Look(holder, "page")
	k.raise(lockedToast("acc:1"))
	if n := len(k.sender.Sent()); n != 2 {
		t.Errorf("pushes = %d, want both devices at once", n)
	}
}

// atSeq enrols one device at Seq 4 and one at Seq 6, then raises at Seq 5
// a toast the same entry's account-wide end follows.
func atSeq(t *testing.T, newStore storeMaker, locked bool) (k *kit, before toast.Created) {
	t.Helper()
	k = newKit(t, newStore)
	k.at(4)
	before = k.subscribe(1)
	k.at(6)
	k.subscribe(2)
	k.h.Advance(time.Minute)
	in := infoToast("acc:5")
	if locked {
		in = lockedToast("acc:5")
	}
	in.Devices = toast.AtSeq(5)
	k.commit(func(s *toast.Service, txn toast.Txn) error {
		return errors.Join(s.Raise(txn, in), s.EndGrants(txn, toast.End{Account: holder, Seq: 5, AccountWide: true}))
	})
	return k, before
}

func alwaysOnAtSeqLocked(t *testing.T, newStore storeMaker) {
	k, before := atSeq(t, newStore, true)
	if sent := k.sender.Sent(); len(sent) != 1 || sent[0].SubscriptionID != before.ID {
		t.Errorf("pushes = %+v, want the grant made before Seq 5 alone", sent)
	}
}

func alwaysOnAtSeqUnlocked(t *testing.T, newStore storeMaker) {
	k, _ := atSeq(t, newStore, false)
	if n := len(k.sender.Sent()); n != 0 {
		t.Errorf("pushes = %d, want none", n)
	}
}

func alwaysOnMute(t *testing.T, newStore storeMaker) {
	k := newKit(t, newStore)
	k.raise(lockedToast("acc:1"), infoToast("a:1"))
	row, _ := k.open("acc:1")
	if row.Push.State == toast.PushHeld || row.Push.State == toast.PushCapped || row.Fold != "" {
		t.Errorf("locked row push = %+v, fold %q", row.Push, row.Fold)
	}
	k.commit(func(s *toast.Service, txn toast.Txn) error { return s.Close(txn, "acc:1", toast.Muted) })
	for range 2 {
		k.commit(func(s *toast.Service, txn toast.Txn) error { return s.ClosePrefix(txn, "a", toast.Muted) })
	}
	if _, ok := k.open("acc:1"); !ok {
		t.Error("a mute closed the locked row")
	}
	if _, ok := k.open("a:1"); ok {
		t.Error("ClosePrefix left the unlocked row under a open")
	}
	lines := k.log.named("toast.call.refused")
	if len(lines) != 2 || lines[0]["call"] != "close" || lines[1]["call"] != "close_prefix" {
		t.Errorf("toast.call.refused = %+v, want one close and one close_prefix", lines)
	}
	for _, l := range lines {
		if l["code"] != "locked" {
			t.Errorf("code = %q, want locked", l["code"])
		}
	}
	k.commit(func(s *toast.Service, txn toast.Txn) error { return s.Close(txn, "acc:1", toast.Resolved) })
	if _, ok := k.open("acc:1"); ok {
		t.Error("a Resolved close left the locked row open")
	}
}

func alwaysOnSave(t *testing.T, newStore storeMaker) {
	k := newKit(t, newStore)
	for _, c := range []struct {
		kind string
		sw   toast.Switches
	}{
		{kind: testdata.KindPassword, sw: toast.Switches{InApp: true}},
		{kind: testdata.KindSession, sw: toast.Switches{Browser: true}},
	} {
		doc := toast.Preferences{Preset: "custom", Custom: map[string]toast.Switches{c.kind: c.sw}}
		if _, err := k.svc.SavePreferences(t.Context(), testdata.Session(holder), "", doc); !errors.Is(err, toast.ErrKindLocked) {
			t.Errorf("SavePreferences turning %s to %+v = %v, want ErrKindLocked", c.kind, c.sw, err)
		}
	}
}

func alwaysOnNoOverwrite(t *testing.T, newStore storeMaker) {
	k := newKit(t, newStore)
	k.raise(lockedToast("acc:7"))
	locked, _ := k.open("acc:7")
	k.raise(infoToast("acc:7"))
	if got := k.toast(locked.ID); got.Kind != testdata.KindPassword || got.Rev != locked.Rev || got.State != toast.Open {
		t.Errorf("the locked row changed: %+v", got)
	}
}

func alwaysOnOverInfo(t *testing.T, newStore storeMaker) {
	k := newKit(t, newStore)
	k.raise(infoToast("acc:8"))
	info, _ := k.open("acc:8")
	k.raise(lockedToast("acc:8"))
	if got := k.toast(info.ID); got.State != toast.Closed || got.Cause != toast.CauseSuperseded {
		t.Errorf("the informational row = %+v, want closed superseded", got)
	}
	locked, ok := k.open("acc:8")
	if !ok || locked.ID == info.ID || locked.Kind != testdata.KindPassword || !locked.Locked || locked.Quiet {
		t.Errorf("the locked row = %+v, want a new locked row that pops", locked)
	}
}

func alwaysOnBehindHead(t *testing.T, newStore storeMaker) {
	k := newKit(t, newStore)
	k.subscribe(1)
	k.h.Advance(time.Minute)
	k.h.SetHead(7)
	k.raise(lockedToast("acc:1"))
	k.h.Advance(time.Minute)
	if n := len(k.sender.Sent()); n != 0 {
		t.Fatalf("pushes behind the head = %d, want 0", n)
	}
	k.commit(func(s *toast.Service, txn toast.Txn) error { return s.Advance(txn, toast.Cursor{Seq: 7}) })
	if n := len(k.sender.Sent()); n != 1 {
		t.Errorf("pushes once the checkpoint reached the head = %d, want 1", n)
	}
}

// lineLog records each log line's message and string attributes.
type lineLog struct {
	lines []loggedLine
	mu    sync.Mutex
}

type loggedLine struct {
	attrs map[string]string
	msg   string
}

func (l *lineLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *lineLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *lineLog) WithGroup(string) slog.Handler            { return l }

func (l *lineLog) Handle(_ context.Context, r slog.Record) error { //nolint:gocritic // hugeParam: slog.Handler's signature takes the Record by value
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, loggedLine{msg: r.Message, attrs: attrs})
	return nil
}

// named answers the attributes of each line with message msg, in order.
func (l *lineLog) named(msg string) []map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]string
	for _, line := range l.lines {
		if line.msg == msg {
			out = append(out, line.attrs)
		}
	}
	return out
}
