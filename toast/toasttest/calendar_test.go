package toasttest

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func waitingPick(subject, receiver, series string) toast.Toast {
	return toast.Toast{Kind: testdata.KindPick, Subject: subject, To: toast.Person(receiver), Facts: map[string]any{"series": series}}
}

// tableWith answers the fixture table with fn applied to kind.
func tableWith(t *testing.T, kind string, fn func(k *toast.Kind)) *toast.Table {
	t.Helper()
	tb := testdata.Table()
	for i := range tb.Kinds {
		if tb.Kinds[i].Name == kind {
			fn(&tb.Kinds[i])
			return tb
		}
	}
	t.Fatalf("no kind %q in the fixture table", kind)
	return nil
}

// recordLoops makes the Harness register its loops into r.
func recordLoops(r *loopRecord) HarnessOption {
	return func(o *harnessOptions) { o.addLoops = r.add }
}

// calendarBeat answers the toast_calendar lease r recorded.
func calendarBeat(t *testing.T, r *loopRecord) *fakeBeat {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, id := range r.ids {
		if id == "toast_calendar" {
			return r.beats[i]
		}
	}
	t.Fatal("no toast_calendar loop")
	return nil
}

// listed answers the toast ids alice's first list page shows on their own,
// leaving out the members it lists under a fold or digest.
func (r *rig) listed() []string {
	r.t.Helper()
	page := r.list(testdata.Session(alice), toast.ListQuery{})
	var ids []string
	for i := range page.Toasts {
		if page.Toasts[i].Fold == "" {
			ids = append(ids, page.Toasts[i].ID)
		}
	}
	return ids
}

func TestCalendar(t *testing.T) {
	t.Run("the Harness's pass beats once a minute and reads no C", func(t *testing.T) {
		loops := &loopRecord{}
		r := newRig(t, recordLoops(loops))
		b := calendarBeat(t, loops)
		if n := b.beats.Load(); n != 1 {
			t.Fatalf("beats after the start pass = %d, want 1", n)
		}
		r.h.Advance(59 * time.Second)
		if n := b.beats.Load(); n != 1 {
			t.Errorf("beats at 59 s = %d, want 1", n)
		}
		r.h.Advance(time.Second)
		if n := b.beats.Load(); n != 2 {
			t.Errorf("beats at 60 s = %d, want 2", n)
		}
		if n := b.reads.Load(); n != 0 {
			t.Errorf("calls to C = %d, want 0", n)
		}
	})
	t.Run("Run's calendar loop passes at start, beats and never reads C", func(t *testing.T) {
		clk := NewClock(serviceStart)
		db := newDB(t)
		f := &FakeSender{}
		loops := &loopRecord{}
		h := &Harness{t: t, db: db, clock: clk}
		d, err := testhook.New(h.config(testdata.Table(), &harnessOptions{sender: f}), testhook.Hooks{Clock: clk.m, NewSender: f.newSender(clk.Now, h.subscriptionOf), AddLoops: loops.add})
		if err != nil {
			t.Fatalf("testhook.New: %v", err)
		}
		b := calendarBeat(t, loops)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		eventually(t, "the calendar's start pass", func() bool { return b.beats.Load() == 1 })
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if n := b.reads.Load(); n != 0 {
			t.Errorf("calls to the calendar lease's C = %d, want 0", n)
		}
	})
	t.Run("a calendar pass cut by Run's cancel logs no failure", func(t *testing.T) {
		clk := NewClock(serviceStart)
		db := newDB(t)
		held, release := make(chan struct{}), make(chan struct{})
		go func() {
			_ = db.Save(context.WithoutCancel(t.Context()), func(context.Context, *sqlitestore.Tx) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		logs := newCapture()
		f := &FakeSender{}
		h := &Harness{t: t, db: db, clock: clk}
		cfg := h.config(testdata.Table(), &harnessOptions{sender: f, config: []func(*toast.Config){func(cfg *toast.Config) { cfg.Logger = slog.New(logs) }}})
		d, err := testhook.New(cfg, testhook.Hooks{Clock: clk.m, NewSender: f.newSender(clk.Now, h.subscriptionOf), AddLoops: idleLoops})
		if err != nil {
			t.Fatalf("testhook.New: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		eventually(t, "the start's passes waiting for their save", func() bool {
			s, err := db.State(t.Context())
			return err == nil && s.Waiting >= 2
		})
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		close(release)
		if lines := logs.named("toast.calendar.failing"); len(lines) != 0 {
			t.Errorf("toast.calendar.failing lines = %+v, want none for a pass the cancel cut", lines)
		}
	})
	t.Run("a Config.Zone that changes between two passes applies at the second", func(t *testing.T) {
		newYork, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Fatalf("LoadLocation: %v", err)
		}
		var zone atomic.Pointer[time.Location]
		zone.Store(newYork)
		r := newRig(t, WithConfig(func(cfg *toast.Config) {
			cfg.Zone = func(ctx context.Context, tx *sqlitestore.Tx) *time.Location { // the app's setting, in the same file
				var n int
				if err := tx.QueryRowContext(ctx, "select count(*) from toast_messages").Scan(&n); err != nil {
					t.Errorf("a query in Zone: %v", err)
				}
				return zone.Load()
			}
		}))
		r.everything(alice)
		r.raise(waitingPick("pick:1", alice, "Show"))
		r.h.Advance(time.Minute) // 04:01 in New York, before the 08:30 trigger
		if got := r.ofKind(alice, testdata.KindPickDigest); len(got) != 0 {
			t.Fatalf("digests under New York's zone = %d, want 0", len(got))
		}
		zone.Store(testdata.Paris())
		r.h.Advance(time.Minute) // 10:02 in Paris
		if got := r.ofKind(alice, testdata.KindPickDigest); len(got) != 1 || got[0].Subject != "picks:2026-12-17" {
			t.Errorf("digests after the zone change = %+v, want one for 17 Dec", got)
		}
	})
}

func TestWindowFoldDelivery(t *testing.T) {
	foldOf := func(r *rig) []store.Toast { return r.ofKind(alice, testdata.KindReviewFold) }
	t.Run("members push nothing and list nowhere, and the window's end delivers one fold with the counts", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(review("review:1", alice, "octo"), review("review:2", alice, "octo"))
		if ids := r.listed(); len(ids) != 0 {
			t.Fatalf("listed before the window's end = %v, want none", ids)
		}
		r.h.Advance(58 * time.Minute)
		if got := foldOf(r); len(got) != 0 {
			t.Fatalf("folds before the window's end = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		folds := foldOf(r)
		subject := fmt.Sprintf("review:octo:%d", serviceStart.Unix())
		if len(folds) != 1 || folds[0].Subject != subject || folds[0].Facts["n"] != int64(2) || folds[0].Facts["count.review.requested"] != int64(2) {
			t.Fatalf("folds at the window's end = %+v, want one on %s counting 2", folds, subject)
		}
		fold := folds[0]
		pushes := pushesOf(t, f, fold.ID)
		if len(pushes) != 1 || pushes[0].Urgency != "low" {
			t.Errorf("the fold's pushes = %+v, want one at Urgency low", pushes)
		}
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes = %d, want the fold's alone", n)
		}
		if ids := r.listed(); len(ids) != 1 || ids[0] != fold.ID {
			t.Errorf("listed = %v, want the fold alone", ids)
		}
		m, _ := r.open(alice, "review:1")
		if m.Fold != fold.ID {
			t.Errorf("member Fold = %q, want %s", m.Fold, fold.ID)
		}
		if w, _ := r.window(fold.Window); !w.Settled || w.Toast != fold.ID {
			t.Errorf("window = %+v, want settled under the fold", w)
		}
		r.h.Advance(time.Hour)
		if got := foldOf(r); len(got) != 1 {
			t.Errorf("folds an hour later = %d, want the one", len(got))
		}
	})
	t.Run("a window whose members all closed delivers nothing", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(review("review:1", alice, "octo"))
		m, _ := r.open(alice, "review:1")
		r.closeSubject("review:1", toast.Resolved)
		r.h.Advance(time.Hour)
		if got := foldOf(r); len(got) != 0 {
			t.Errorf("folds = %+v, want none", got)
		}
		if _, found := r.window(m.Window); found {
			t.Error("the settled empty window is still stored")
		}
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes = %d, want 0", n)
		}
	})
}

// TestGathererUnwritten pins that a window whose fold or digest toast cannot
// be written is deleted and its members close folded, so none waits unlisted
// on a bound slot.
func TestGathererUnwritten(t *testing.T) {
	ended := func(r *rig, ids []string, window string) {
		r.t.Helper()
		for _, id := range ids {
			if m := r.toast(id); m.State != toast.Closed || m.Cause != store.CauseFolded {
				r.t.Errorf("member %s = %v %v, want closed folded", id, m.State, m.Cause)
			}
		}
		if _, found := r.window(window); found {
			r.t.Error("the window is still stored")
		}
	}
	t.Run("a window fold over a receiver at the bound", func(t *testing.T) {
		r := newRigOn(t, testdata.Table(), 2)
		r.everything(alice)
		r.raise(review("review:1", alice, "octo"), review("review:2", alice, "octo"))
		m1, _ := r.open(alice, "review:1")
		m2, _ := r.open(alice, "review:2")
		r.h.Advance(time.Hour)
		if got := r.ofKind(alice, testdata.KindReviewFold); len(got) != 0 {
			t.Errorf("folds = %+v, want none", got)
		}
		ended(r, []string{m1.ID, m2.ID}, m1.Window)
		if got := r.counter("toast_dropped_total", "bound"); got != 1 {
			t.Errorf("toast_dropped_total{bound} = %v, want 1", got)
		}
	})
	t.Run("a window fold whose subject renders empty", func(t *testing.T) {
		table := tableWith(t, testdata.KindReleaseFold, func(k *toast.Kind) {
			k.Fold.Mode, k.Subject = toast.FoldWindow, "{arr}"
		})
		r := newRigOn(t, table, 0)
		r.raise(release(testdata.KindReleaseBetter, "rel:1", "", "A"))
		m, _ := r.open(alice, "rel:1")
		r.h.Advance(10 * time.Minute)
		ended(r, []string{m.ID}, m.Window)
		if got := r.counter("toast_dropped_total", "subject"); got != 2 {
			t.Errorf("toast_dropped_total{subject} = %v, want one per receiver", got)
		}
	})
	t.Run("a digest whose subject a locked toast holds", func(t *testing.T) {
		r := newRigAt(t, serviceStart.Add(-2*time.Hour), testdata.Table(), 0)
		r.everything(alice)
		r.raise(waitingPick("pick:1", alice, "A"), password("picks:2026-12-17"))
		m, _ := r.open(alice, "pick:1")
		r.h.Advance(90 * time.Minute)
		if got := r.ofKind(alice, testdata.KindPickDigest); len(got) != 0 {
			t.Errorf("digests = %+v, want none", got)
		}
		ended(r, []string{m.ID}, m.Window)
		if row, ok := r.open(alice, "picks:2026-12-17"); !ok || row.Kind != testdata.KindPassword {
			t.Errorf("the locked toast = %+v, %v; want it open", row, ok)
		}
	})
	t.Run("a window fold whose subject another fold's toast holds", func(t *testing.T) {
		table := tableWith(t, testdata.KindReleaseFold, func(k *toast.Kind) { k.Subject = "review:{arr}:{window}" })
		r := newRigOn(t, table, 0)
		r.everything(alice)
		r.better(1, 4, "octo")
		r.raise(review("review:1", alice, "octo"))
		burst, _ := r.open(alice, fmt.Sprintf("review:octo:%d", serviceStart.Unix()))
		m, _ := r.open(alice, "review:1")
		r.h.Advance(time.Hour)
		ended(r, []string{m.ID}, m.Window)
		if got := r.toast(burst.ID); got.Kind != testdata.KindReleaseFold || got.Cause == store.CauseSuperseded {
			t.Errorf("the burst fold = %s %v, want it kept", got.Kind, got.Cause)
		}
		if got := r.counter("toast_dropped_total", "subject"); got != 1 {
			t.Errorf("toast_dropped_total{subject} = %v, want 1", got)
		}
	})
}

// TestGathererReplacesInPlace pins that a fold's toast takes the id of
// another kind's open toast on its subject, so the bound never refuses it.
func TestGathererReplacesInPlace(t *testing.T) {
	r := newRigOn(t, testdata.Table(), 3)
	r.everything(alice)
	subject := fmt.Sprintf("review:octo:%d", serviceStart.Unix())
	r.raise(review("review:1", alice, "octo"), review("review:2", alice, "octo"), itemFailed(subject))
	other, _ := r.open(alice, subject)
	r.h.Advance(time.Hour)
	fold := r.toast(other.ID)
	if fold.Kind != testdata.KindReviewFold || fold.State != toast.Open || fold.Facts["n"] != int64(2) {
		t.Fatalf("the subject's row = %+v, want the fold counting 2 in its place", fold)
	}
	if m, _ := r.open(alice, "review:1"); m.Fold != other.ID {
		t.Errorf("member Fold = %q, want %s", m.Fold, other.ID)
	}
	if got := r.counter("toast_dropped_total", "bound"); got != 0 {
		t.Errorf("toast_dropped_total{bound} = %v, want 0", got)
	}
}

func TestAlignedFoldAcrossDaylightSaving(t *testing.T) {
	paris := func(r *rig) {
		r.prefs(store.Preferences{Account: alice, Preset: testdata.PresetEverything, TZ: "Europe/Paris"})
	}
	folds := func(r *rig) []store.Toast { return r.ofKind(alice, testdata.KindReviewFold) }
	t.Run("29 Mar 2026: the 01:00 window runs to 03:00, one hour, with no 02:00 window", func(t *testing.T) {
		r := newRigAt(t, testdata.SpringStart(), testdata.Table(), 0)
		paris(r)
		r.raise(review("review:1", alice, "octo"))
		m, _ := r.open(alice, "review:1")
		w, _ := r.window(m.Window)
		start := time.Date(2026, time.March, 29, 1, 0, 0, 0, testdata.Paris())
		if !w.Start.Equal(start) || w.End.Sub(w.Start) != time.Hour {
			t.Fatalf("window = %v to %v, want 01:00 CET and one elapsed hour", w.Start, w.End)
		}
		r.h.Advance(29 * time.Minute)
		if got := folds(r); len(got) != 0 {
			t.Fatalf("folds before 03:00 CEST = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		got := folds(r)
		if len(got) != 1 || got[0].Subject != fmt.Sprintf("review:octo:%d", start.Unix()) {
			t.Fatalf("folds at 03:00 CEST = %+v, want one whose {window} is 01:00 CET", got)
		}
		r.raise(review("review:2", alice, "octo"))
		m2, _ := r.open(alice, "review:2")
		w2, _ := r.window(m2.Window)
		if want := time.Date(2026, time.March, 29, 3, 0, 0, 0, testdata.Paris()); !w2.Start.Equal(want) {
			t.Errorf("next window starts %v, want 03:00 CEST", w2.Start)
		}
		r.h.Advance(time.Hour)
		if got := folds(r); len(got) != 2 {
			t.Errorf("folds after the next window = %d, want 2, each window once", len(got))
		}
	})
	t.Run("25 Oct 2026: the 02:00 window runs to 03:00 after the change, two hours, one window", func(t *testing.T) {
		r := newRigAt(t, testdata.AutumnStart(), testdata.Table(), 0)
		paris(r)
		r.h.Advance(30 * time.Minute) // 02:00 CEST
		r.raise(review("review:1", alice, "octo"))
		m, _ := r.open(alice, "review:1")
		w, _ := r.window(m.Window)
		if w.End.Sub(w.Start) != 2*time.Hour {
			t.Fatalf("window = %v to %v, want two elapsed hours", w.Start, w.End)
		}
		r.h.Advance(90 * time.Minute) // 02:30 CET, the repeated hour
		r.raise(review("review:2", alice, "octo"))
		if m2, _ := r.open(alice, "review:2"); m2.Window != m.Window {
			t.Fatal("a member in the repeated hour opened a second window")
		}
		r.h.Advance(29 * time.Minute)
		if got := folds(r); len(got) != 0 {
			t.Fatalf("folds before 03:00 CET = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		got := folds(r)
		if len(got) != 1 || got[0].Facts["n"] != int64(2) || got[0].Subject != fmt.Sprintf("review:octo:%d", w.Start.Unix()) {
			t.Errorf("folds at 03:00 CET = %+v, want one counting both", got)
		}
	})
}

func TestDigest(t *testing.T) {
	early := serviceStart.Add(-2 * time.Hour) // 07:00 UTC, before the 08:30 trigger
	picks := func(r *rig) []store.Toast { return r.ofKind(alice, testdata.KindPickDigest) }
	longPicks := tableWith(t, testdata.KindPickDigest, func(k *toast.Kind) { k.TTL = 72 * time.Hour })
	t.Run("members wait unseen until the local time, then one digest delivers", func(t *testing.T) {
		r := newRigAt(t, early, testdata.Table(), 0)
		r.svc.MarkReady()
		r.everything(alice)
		r.raise(waitingPick("pick:1", alice, "A"), waitingPick("pick:2", alice, "B"))
		if ids := r.listed(); len(ids) != 0 {
			t.Fatalf("listed before the trigger = %v, want none", ids)
		}
		r.h.Advance(89 * time.Minute)
		if got := picks(r); len(got) != 0 {
			t.Fatalf("digests at 08:29 = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		got := picks(r)
		if len(got) != 1 || got[0].Subject != "picks:2026-12-17" || got[0].Facts["n"] != int64(2) {
			t.Fatalf("digests at 08:30 = %+v, want one counting 2", got)
		}
		if ids := r.listed(); len(ids) != 1 || ids[0] != got[0].ID {
			t.Errorf("listed = %v, want the digest alone", ids)
		}
		r.h.Advance(time.Hour)
		if got := picks(r); len(got) != 1 {
			t.Errorf("digests later that day = %d, want 1", len(got))
		}
	})
	t.Run("with Carry the next date's digest counts the open members again and supersedes, closing none", func(t *testing.T) {
		r := newRigAt(t, early, longPicks, 0)
		r.everything(alice)
		r.raise(waitingPick("pick:1", alice, "A"), waitingPick("pick:2", alice, "B"))
		r.h.Advance(90 * time.Minute)
		day1 := picks(r)[0]
		r.h.Advance(24*time.Hour - 90*time.Minute) // 07:00 on 18 Dec
		r.raise(waitingPick("pick:3", alice, "C"))
		r.h.Advance(90 * time.Minute)
		if got := r.toast(day1.ID); got.State != toast.Closed || got.Cause != store.CauseSuperseded {
			t.Errorf("day 1's digest = %v %v, want closed superseded", got.State, got.Cause)
		}
		day2, ok := r.open(alice, "picks:2026-12-18")
		if !ok || day2.Facts["n"] != int64(3) || day2.Facts["list.more"] != int64(0) {
			t.Fatalf("day 2's digest = %+v, want 3 members named", day2)
		}
		named := []string{day2.Facts["list.0"].(string), day2.Facts["list.1"].(string), day2.Facts["list.2"].(string)}
		slices.Sort(named)
		if !slices.Equal(named, []string{"A", "B", "C"}) {
			t.Errorf("day 2's named values = %v, want the carried A and B with C", named)
		}
		if _, found := r.window(day1.Window); found {
			t.Error("day 1's window, emptied by the carry, is still stored")
		}
		r.update(func(tx *store.Tx) error {
			sum := sha256.Sum256([]byte("A"))
			added, err := tx.AddSeen(day2.Window, [8]byte(sum[:8]))
			if added {
				t.Error("day 2's window lost the carried value A with day 1's window")
			}
			return err
		})
		for _, s := range []string{"pick:1", "pick:2", "pick:3"} {
			if m, ok := r.open(alice, s); !ok || m.Fold != day2.ID {
				t.Errorf("%s = %+v, want open under day 2's digest", s, m)
			}
		}
		r.closeSubject("pick:1", toast.Resolved)
		r.h.Advance(24 * time.Hour) // 08:30 on 19 Dec, no new member
		if got := r.toast(day2.ID); got.State != toast.Closed || got.Cause != store.CauseSuperseded {
			t.Errorf("day 2's digest = %v %v, want closed superseded", got.State, got.Cause)
		}
		if _, found := r.window(day2.Window); found {
			t.Error("day 2's window, settled with no open member, is still stored")
		}
		day3, ok := r.open(alice, "picks:2026-12-19")
		if !ok || day3.Facts["n"] != int64(2) || day3.Facts["count.pick.waiting"] != int64(2) {
			t.Fatalf("day 3's digest = %+v, want the 2 open members", day3)
		}
		for _, s := range []string{"pick:2", "pick:3"} {
			if m, ok := r.open(alice, s); !ok || m.Fold != day3.ID {
				t.Errorf("%s = %+v, want open under day 3's digest", s, m)
			}
		}
	})
	t.Run("without Carry the members close folded with their digest and day 2 delivers nothing", func(t *testing.T) {
		r := newRigAt(t, early, testdata.Table(), 0)
		r.everything(alice)
		r.raise(round("item:1", alice, "hd"))
		r.h.Advance(14 * time.Hour) // 21:00, the fallback
		d, ok := r.open(alice, "round:hd:2026-12-17")
		if !ok {
			t.Fatal("the fallback delivered no digest")
		}
		r.h.Advance(8 * time.Hour) // its 8 h TTL
		if got := r.toast(d.ID); got.State != toast.Expired {
			t.Errorf("digest = %v, want expired", got.State)
		}
		if m := r.ofKind(alice, testdata.KindRound)[0]; m.State != toast.Closed || m.Cause != store.CauseFolded {
			t.Errorf("member = %v %v, want closed folded", m.State, m.Cause)
		}
		r.h.Advance(16 * time.Hour) // 21:00 on 18 Dec
		if got := r.ofKind(alice, testdata.KindRoundDigest); len(got) != 1 {
			t.Errorf("digests = %d, want day 1's alone", len(got))
		}
	})
}

func TestDigestEvent(t *testing.T) {
	due := func(r *rig) {
		r.t.Helper()
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			return s.DigestDue(ctx, tx, testdata.KindRoundDigest)
		})
	}
	rounds := func(r *rig) []store.Toast { return r.ofKind(alice, testdata.KindRoundDigest) }
	t.Run("DigestDue delivers and the fallback adds none that date", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.raise(round("item:1", alice, "hd"))
		r.h.Advance(3 * time.Hour)
		due(r)
		if got := rounds(r); len(got) != 1 {
			t.Fatalf("digests after DigestDue = %d, want 1", len(got))
		}
		r.raise(round("item:2", alice, "hd"))
		r.h.Advance(9 * time.Hour) // 21:00
		if got := rounds(r); len(got) != 1 {
			t.Errorf("digests after the fallback = %d, want 1", len(got))
		}
	})
	t.Run("the fallback delivers and DigestDue adds none that date", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.raise(round("item:1", alice, "hd"))
		r.h.Advance(12*time.Hour - time.Minute)
		if got := rounds(r); len(got) != 0 {
			t.Fatalf("digests at 20:59 = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		if got := rounds(r); len(got) != 1 {
			t.Fatalf("digests at 21:00 = %d, want 1", len(got))
		}
		r.raise(round("item:2", alice, "hd"))
		due(r)
		if got := rounds(r); len(got) != 1 {
			t.Errorf("digests after DigestDue = %d, want 1", len(got))
		}
	})
	t.Run("a digest kind with no trigger time delivers at 09:00", func(t *testing.T) {
		tb := tableWith(t, testdata.KindPickDigest, func(k *toast.Kind) { k.Digest.At = toast.LocalTime{} })
		r := newRigAt(t, serviceStart.Add(-2*time.Hour), tb, 0)
		r.everything(alice)
		r.raise(waitingPick("pick:1", alice, "A"))
		r.h.Advance(119 * time.Minute)
		if got := r.ofKind(alice, testdata.KindPickDigest); len(got) != 0 {
			t.Fatalf("digests at 08:59 = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		if got := r.ofKind(alice, testdata.KindPickDigest); len(got) != 1 {
			t.Errorf("digests at 09:00 = %d, want 1", len(got))
		}
	})
}

func TestDigestAcrossDaylightSaving(t *testing.T) {
	at230 := tableWith(t, testdata.KindPickDigest, func(k *toast.Kind) { k.Digest.At = toast.LocalTime{Hour: 2, Minute: 30} })
	newParis := func(t *testing.T, start time.Time) *rig {
		r := newRigAt(t, start, at230, 0)
		r.prefs(store.Preferences{Account: alice, Preset: testdata.PresetEverything, TZ: "Europe/Paris"})
		return r
	}
	picks := func(r *rig) []store.Toast { return r.ofKind(alice, testdata.KindPickDigest) }
	t.Run("a skipped 02:30 runs at the first minute after it", func(t *testing.T) {
		r := newParis(t, testdata.SpringStart())
		r.raise(waitingPick("pick:1", alice, "A"))
		r.h.Advance(29 * time.Minute) // 01:59 CET
		if got := picks(r); len(got) != 0 {
			t.Fatalf("digests at 01:59 CET = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute) // 03:00 CEST
		if got := picks(r); len(got) != 1 {
			t.Errorf("digests at 03:00 CEST = %d, want 1", len(got))
		}
	})
	t.Run("a repeated 02:30 runs once", func(t *testing.T) {
		r := newParis(t, testdata.AutumnStart())
		r.raise(waitingPick("pick:1", alice, "A"))
		r.h.Advance(59 * time.Minute)
		if got := picks(r); len(got) != 0 {
			t.Fatalf("digests at 02:29 CEST = %d, want 0", len(got))
		}
		r.h.Advance(time.Minute)
		if got := picks(r); len(got) != 1 {
			t.Fatalf("digests at 02:30 CEST = %d, want 1", len(got))
		}
		r.h.Advance(30 * time.Minute) // 02:00 CET
		r.raise(waitingPick("pick:2", alice, "B"))
		r.h.Advance(time.Hour) // 03:00 CET, past the repeated 02:30
		if got := picks(r); len(got) != 1 {
			t.Errorf("digests on 25 Oct = %d, want 1", len(got))
		}
	})
}

func TestCapFold(t *testing.T) {
	// The app's read check knows only its table's kinds and reply.
	known := map[string]bool{"reply": true}
	for _, k := range testdata.Table().Kinds {
		known[k.Name] = true
	}
	r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) {
		cfg.Authorize = func(_ context.Context, _ *sqlitestore.Tx, _ toast.Principal, kind, _ string) bool { return known[kind] }
	}))
	for i := range 23 {
		r.raise(itemFailed(fmt.Sprintf("item:%d", i)))
	}
	capped := []string{"item:20", "item:21", "item:22"}
	for _, s := range capped {
		if row, _ := r.open(alice, s); row.Push.State != toast.PushCapped {
			t.Fatalf("%s push = %+v, want capped", s, row.Push)
		}
	}
	r.closeSubject("item:22", toast.Resolved)
	r.h.Advance(58 * time.Minute)
	end := time.Date(2026, time.December, 17, 10, 0, 0, 0, time.UTC)
	if _, ok := r.open(alice, fmt.Sprintf("toast:capped:%d", end.Unix())); ok {
		t.Fatal("the cap's fold went before the hour's end")
	}
	r.h.Advance(time.Minute)
	fold, ok := r.open(alice, fmt.Sprintf("toast:capped:%d", end.Unix()))
	if !ok || fold.Kind != "capped" || fold.Facts["n"] != int64(2) {
		t.Fatalf("the cap's fold = %+v (open %v), want one counting the 2 still capped", fold, ok)
	}
	for _, s := range capped[:2] {
		row, _ := r.open(alice, s)
		if row.Push.State != toast.PushNone || len(pushesOf(t, f, row.ID)) != 0 {
			t.Errorf("%s push = %+v, want none and never pushed", s, row.Push)
		}
	}
	pushes := pushesOf(t, f, fold.ID)
	if len(pushes) != 1 {
		t.Fatalf("the fold's pushes = %d, want 1", len(pushes))
	}
	if n := notification(t, pushes[0]); n["title"] != "2 more toasts from Fixture" || n["body"] != "Open Fixture to see them." {
		t.Errorf("the fold's words = %q / %q", n["title"], n["body"])
	}
	v, err := r.svc.Get(t.Context(), testdata.Session(alice), fold.ID, "en")
	if err != nil || v.Title != "2 more toasts from Fixture" {
		t.Errorf("Get = %+v, %v, want the fold with its words", v, err)
	}
	var due int
	r.update(func(tx *store.Tx) error {
		rows, err := tx.Capped(end.Add(time.Hour), 10)
		due = len(rows)
		return err
	})
	if due != 0 {
		t.Errorf("CappedDue after the fold = %d rows, want 0", due)
	}
}

func TestCapFoldSubjectTaken(t *testing.T) {
	r, f, _ := newPushRig(t)
	end := time.Date(2026, time.December, 17, 10, 0, 0, 0, time.UTC)
	for i := range 20 {
		r.raise(itemFailed(fmt.Sprintf("item:%d", i)))
	}
	taken := fmt.Sprintf("toast:capped:%d", end.Unix())
	r.raise(itemFailed(taken))
	r.h.Advance(59 * time.Minute)
	row, _ := r.open(alice, taken)
	if row.Kind != testdata.KindItemFailed || row.Push.State != toast.PushNone {
		t.Errorf("the app's toast on the subject = %+v, want kept and its cap ended", row)
	}
	if n := len(f.Sent()); n != 20 {
		t.Errorf("pushes = %d, want the 20 under the cap and no fold", n)
	}
}

// TestAFoldTakesAnothersLastMember ends two windows in one pass, where the
// first one's fold takes the subject of the second one's only member: nothing
// is left to sum up there.
func TestAFoldTakesAnothersLastMember(t *testing.T) {
	r := newRig(t)
	r.everything(alice)
	r.raise(review("review:1", alice, "ann"))
	taken := fmt.Sprintf("review:ann:%d", serviceStart.Unix())
	r.raise(review(taken, alice, "bob"))
	member, _ := r.open(alice, taken)
	r.update(func(tx *store.Tx) error {
		w, _, err := tx.Window(member.Window)
		w.End = w.End.Add(time.Second) // so it is settled second
		return errors.Join(err, tx.PutWindow(&w))
	})
	r.h.Advance(61 * time.Minute)
	folds := r.ofKind(alice, testdata.KindReviewFold)
	if len(folds) != 1 || folds[0].Subject != taken || folds[0].ID != member.ID {
		t.Errorf("folds = %+v, want ann's alone, in the member's place", folds)
	}
	if _, found := r.window(member.Window); found {
		t.Error("the window with no member left is still there")
	}
}

// TestAWindowFoldEndsWithItsMembers closes the members of a fold whose window
// has ended: with the last one the fold closes, and the window goes.
func TestAWindowFoldEndsWithItsMembers(t *testing.T) {
	r := newRig(t)
	r.everything(alice)
	r.raise(review("review:1", alice, "ann"), review("review:2", alice, "ann"))
	member, _ := r.open(alice, "review:1")
	r.h.Advance(61 * time.Minute)
	fold := r.ofKind(alice, testdata.KindReviewFold)[0]
	r.closeSubject("review:1", toast.Resolved)
	if got := r.toast(fold.ID); got.State != toast.Open {
		t.Errorf("the fold with one member left = %v, want open", got.State)
	}
	r.closeSubject("review:2", toast.Resolved)
	if got := r.toast(fold.ID); got.State != toast.Closed || got.Cause != store.CauseResolved {
		t.Errorf("the fold with none left = %v by %v, want closed as its last member", got.State, got.Cause)
	}
	if _, found := r.window(member.Window); found {
		t.Error("the window of the closed fold is still there")
	}
}

// TestOldToastsGo deletes more than one save takes, by itself.
func TestOldToastsGo(t *testing.T) {
	r := newRig(t)
	r.update(func(tx *store.Tx) error {
		for i := range 1200 {
			if err := tx.PutToast(&store.Toast{
				ID: fmt.Sprint("t", i), Receiver: alice, Kind: testdata.KindItemFailed, Subject: "s", State: toast.Closed,
				Push: store.Push{State: toast.PushNone}, RaisedAt: serviceStart, UpdatedAt: serviceStart, ClosedAt: serviceStart,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	r.h.Advance(30*24*time.Hour - time.Minute)
	if n := len(r.rows(alice)); n != 1200 {
		t.Fatalf("toasts before 30 days = %d, want all 1200", n)
	}
	r.h.Advance(time.Hour)
	if n := len(r.rows(alice)); n != 0 {
		t.Errorf("toasts after 30 days = %d, want none", n)
	}
}
