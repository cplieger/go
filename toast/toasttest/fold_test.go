package toasttest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// better raises n release.better members in sonarr, each its own subject
// and series, in one commit.
func (r *rig) better(from, n int, arr string) {
	r.t.Helper()
	ts := make([]toast.Toast, 0, n)
	for i := from; i < from+n; i++ {
		ts = append(ts, release(testdata.KindReleaseBetter, fmt.Sprintf("release:%s:%d", arr, i), arr, fmt.Sprintf("Series %d", i)))
	}
	r.raise(ts...)
}

func foldSubject(arr string, start time.Time) string {
	return fmt.Sprintf("release:%s:%d", arr, start.Unix())
}

func TestBurstFold(t *testing.T) {
	t.Run("4 members in one commit make one fold and push none", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 4, "sonarr")
		fold, ok := r.open(alice, foldSubject("sonarr", serviceStart))
		if !ok || fold.Kind != testdata.KindReleaseFold || !offered(fold.Push) {
			t.Fatalf("fold = %+v (open %v), want a release.burst row decided as any toast", fold, ok)
		}
		if fold.Facts["n"] != int64(4) || fold.Facts["count."+testdata.KindReleaseBetter] != int64(4) || fold.Route != "/arrs/sonarr/releases" {
			t.Errorf("fold = %+v", fold)
		}
		for _, m := range r.ofKind(alice, testdata.KindReleaseBetter) {
			if m.Fold != fold.ID || m.Push.State != toast.PushNone || m.State != toast.Open {
				t.Errorf("member %s = fold %q push %v state %v, want open under the fold with no push", m.Subject, m.Fold, m.Push.State, m.State)
			}
		}
		w, _ := r.window(fold.Window)
		if w.Toast != fold.ID || w.Members != 4 || w.Open != 4 {
			t.Errorf("window = %+v", w)
		}
	})
	t.Run("5 new subjects of a member kind in one Sync make one fold", func(t *testing.T) {
		r := newRig(t)
		r.sync(testdata.KindReleaseBetter)
		present := make([]toast.Present, 5)
		for i := range present {
			present[i] = toast.Present{Subject: fmt.Sprintf("release:%d", i), To: toast.Role(admins), Facts: releaseFacts("sonarr", fmt.Sprintf("S%d", i))}
		}
		r.sync(testdata.KindReleaseBetter, present...)
		folds := r.ofKind(alice, testdata.KindReleaseFold)
		if len(folds) != 1 || folds[0].Facts["n"] != int64(5) {
			t.Fatalf("folds = %+v, want one counting 5", folds)
		}
		for _, m := range r.ofKind(alice, testdata.KindReleaseBetter) {
			if m.Fold != folds[0].ID || m.Push.State != toast.PushNone {
				t.Errorf("member %s = fold %q push %v, want under the fold with no push", m.Subject, m.Fold, m.Push.State)
			}
		}
	})
	t.Run("across commits the 3 sent stay sent and the 4th forms the fold", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 3, "sonarr")
		first := r.ofKind(alice, testdata.KindReleaseBetter)
		if len(first) != 3 || first[0].Fold != "" {
			t.Fatalf("3 members = %+v, want 3 on their own", first)
		}
		for _, m := range first {
			r.pushed(m.ID)
		}
		r.better(4, 1, "sonarr")
		fold, ok := r.open(alice, foldSubject("sonarr", serviceStart))
		if !ok {
			t.Fatal("the 4th member formed no fold")
		}
		for _, m := range r.ofKind(alice, testdata.KindReleaseBetter) {
			want := toast.PushSent
			if m.Subject == "release:sonarr:4" {
				want = toast.PushNone
			}
			if m.Fold != fold.ID || m.Push.State != want {
				t.Errorf("member %s = fold %q push %v, want under the fold with %v", m.Subject, m.Fold, m.Push.State, want)
			}
		}
		r.advance(time.Minute)
		r.better(5, 1, "sonarr")
		again, _ := r.open(alice, foldSubject("sonarr", serviceStart))
		if again.ID != fold.ID || again.Rev <= fold.Rev || again.Facts["n"] != int64(5) {
			t.Errorf("after a 5th = %+v, want %s in place with n 5 under a higher rev", again, fold.ID)
		}
		if want := serviceStart.Add(time.Minute + time.Hour); !again.RaisedAt.Equal(serviceStart.Add(time.Minute)) || !again.ExpiresAt.Equal(want) {
			t.Errorf("RaisedAt %v ExpiresAt %v, want both moved to the join", again.RaisedAt, again.ExpiresAt)
		}
	})
	t.Run("members with different By values fold apart", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 4, "sonarr")
		r.better(1, 4, "radarr")
		for _, arr := range []string{"sonarr", "radarr"} {
			if f, ok := r.open(alice, foldSubject(arr, serviceStart)); !ok || f.Facts["n"] != int64(4) {
				t.Errorf("%s fold = %+v (open %v), want 4 members", arr, f, ok)
			}
		}
	})
	t.Run("the label is the opening member's", func(t *testing.T) {
		r := newRig(t)
		for i, label := range []string{"Sonarr", "Sonarr", "Sonarr", "Sonarr", "Other"} {
			in := release(testdata.KindReleaseBetter, fmt.Sprintf("release:%d", i), "sonarr", fmt.Sprintf("S%d", i))
			in.Facts["arr_name"] = label
			r.raise(in)
		}
		f, _ := r.open(alice, foldSubject("sonarr", serviceStart))
		if f.Facts["arr"] != "Sonarr" || f.Subject != foldSubject("sonarr", serviceStart) || f.Route != "/arrs/sonarr/releases" {
			t.Errorf("fold = %+v, want the label in its words and the By value in subject and route", f)
		}
	})
	t.Run("a member after the window's end opens a new window", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 1, "sonarr")
		w1 := r.ofKind(alice, testdata.KindReleaseBetter)[0].Window
		r.advance(10*time.Minute + time.Second)
		r.better(2, 1, "sonarr")
		w2 := r.ofKind(alice, testdata.KindReleaseBetter)[1].Window
		if w1 == w2 {
			t.Error("a member after the window's end joined it")
		}
	})
	t.Run("a receiver whose preferences leave the fold out keeps its members", func(t *testing.T) {
		r := newRig(t)
		r.prefs(store.Preferences{Account: alice, Preset: "custom", Custom: map[string]store.Switches{testdata.KindReleaseFold: {}}})
		r.better(1, 5, "sonarr")
		if _, ok := r.open(alice, foldSubject("sonarr", serviceStart)); ok {
			t.Error("alice, with the fold off, got a fold")
		}
		for _, m := range r.ofKind(alice, testdata.KindReleaseBetter) {
			if m.Fold != "" || !offered(m.Push) {
				t.Errorf("member %s = %+v, want on its own", m.Subject, m.Push)
			}
		}
		if _, ok := r.open(bob, foldSubject("sonarr", serviceStart)); !ok {
			t.Error("bob's fold did not form")
		}
	})
}

func TestFoldWords(t *testing.T) {
	r := newRig(t)
	r.raise(
		release(testdata.KindReleaseBetter, "r:1", "sonarr", "A"),
		release(testdata.KindReleaseUpgrade, "r:2", "sonarr", "B"),
		release(testdata.KindReleaseGone, "r:3", "sonarr", "C"),
		release(testdata.KindReleaseBetter, "r:4", "sonarr", "A"),
		release(testdata.KindReleaseBetter, "r:5", "sonarr", "D"),
	)
	f, _ := r.open(alice, foldSubject("sonarr", serviceStart))
	want := map[string]any{
		"n": int64(5), "start": serviceStart, "list.0": "A", "list.1": "B", "list.more": int64(2),
		"count." + testdata.KindReleaseBetter: int64(4), "count." + testdata.KindReleaseGone: int64(1), "arr": "sonarr label",
	}
	if !same(f.Facts, want) {
		t.Errorf("fold facts = %v, want %v", f.Facts, want)
	}
	w, _ := r.window(f.Window)
	if w.Distinct != 4 || len(w.Named) != 2 {
		t.Errorf("window Distinct %d Named %v, want 4 distinct and 2 named: a repeated value counts in n alone", w.Distinct, w.Named)
	}
	r.closeSubject("r:1", toast.Resolved)
	if got, _ := r.open(alice, foldSubject("sonarr", serviceStart)); !same(got.Facts, want) || got.Rev != f.Rev {
		t.Errorf("a member's close changed the fold: %v", got.Facts)
	}
}

func TestFoldClose(t *testing.T) {
	closers := []struct {
		name  string
		close func(r *rig)
		cause store.CloseCause
	}{
		{name: "Close", cause: store.CauseResolved, close: func(r *rig) {
			for i := 1; i <= 3; i++ {
				r.closeSubject(fmt.Sprintf("release:sonarr:%d", i), toast.Resolved)
			}
			if _, ok := r.open(alice, foldSubject("sonarr", serviceStart)); !ok {
				r.t.Error("the fold closed with a member still open")
			}
			r.closeSubject("release:sonarr:4", toast.Resolved)
		}},
		{name: "ClosePrefix", cause: store.CauseMuted, close: func(r *rig) { r.closePrefix("release:sonarr:", toast.Muted) }},
	}
	for _, c := range closers {
		t.Run("the last member's "+c.name+" closes the fold with its cause", func(t *testing.T) {
			r := newRig(t)
			r.better(1, 4, "sonarr")
			f, _ := r.open(alice, foldSubject("sonarr", serviceStart))
			c.close(r)
			got := r.toast(f.ID)
			if got.State != toast.Closed || got.Cause != c.cause {
				t.Errorf("fold = state %v cause %v, want closed %v", got.State, got.Cause, c.cause)
			}
			if w, _ := r.window(f.Window); w.Open != 0 {
				t.Errorf("window Open = %d, want 0", w.Open)
			}
		})
	}
	t.Run("an absence at Sync closes the last member and its fold", func(t *testing.T) {
		r := newRig(t)
		r.sync(testdata.KindReleaseBetter)
		present := make([]toast.Present, 4)
		for i := range present {
			present[i] = toast.Present{Subject: fmt.Sprintf("release:%d", i), To: toast.Role(admins), Facts: releaseFacts("sonarr", fmt.Sprintf("S%d", i))}
		}
		r.sync(testdata.KindReleaseBetter, present...)
		f, ok := r.open(alice, foldSubject("sonarr", serviceStart))
		if !ok || f.Facts["n"] != int64(4) {
			t.Fatalf("Sync folds: 4 subjects in one Sync made fold %+v (open %v)", f, ok)
		}
		r.sync(testdata.KindReleaseBetter)
		if got := r.toast(f.ID); got.State != toast.Closed || got.Cause != store.CauseResolved {
			t.Errorf("fold = %+v, want closed Resolved", got)
		}
	})
	t.Run("a fold a later window replaced closes only with the later window's last member", func(t *testing.T) {
		table := testdata.Table()
		for i := range table.Kinds {
			if table.Kinds[i].Name == testdata.KindReleaseFold {
				table.Kinds[i].Subject = "release:{arr}"
			}
		}
		r := newRigOn(t, table, 0)
		r.better(1, 4, "sonarr")
		r.advance(11 * time.Minute)
		r.better(5, 4, "sonarr")
		f, ok := r.open(alice, "release:sonarr")
		if !ok || f.Facts["n"] != int64(4) {
			t.Fatalf("fold = %+v, want the later window's 4", f)
		}
		for i := 1; i <= 4; i++ {
			r.closeSubject(fmt.Sprintf("release:sonarr:%d", i), toast.Resolved)
		}
		if _, ok := r.open(alice, "release:sonarr"); !ok {
			t.Fatal("the earlier window's last close closed the fold the later window shows")
		}
		for i := 5; i <= 8; i++ {
			r.closeSubject(fmt.Sprintf("release:sonarr:%d", i), toast.Resolved)
		}
		if _, ok := r.open(alice, "release:sonarr"); ok {
			t.Error("the later window's last close left its fold open")
		}
	})
}

func TestCrossKindReplaceInFold(t *testing.T) {
	t.Run("a member replaced by a kind outside its fold stands on its own", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 4, "sonarr")
		f, _ := r.open(alice, foldSubject("sonarr", serviceStart))
		r.raise(toast.Toast{Kind: testdata.KindItemFailed, Subject: "release:sonarr:1", To: toast.Accounts(alice), Facts: map[string]any{"item": "x"}})
		row, _ := r.open(alice, "release:sonarr:1")
		if row.Kind != testdata.KindItemFailed || row.Fold != "" || row.Window != "" || !offered(row.Push) {
			t.Errorf("replaced member = %+v, want on its own", row)
		}
		w, _ := r.window(f.Window)
		if w.Open != 3 || w.Counts[testdata.KindReleaseBetter] != 3 || w.Members != 4 {
			t.Errorf("window = %+v, want 3 open under release.better, 4 joined", w)
		}
	})
	t.Run("the window's last open member replaced closes the fold superseded", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 4, "sonarr")
		f, _ := r.open(alice, foldSubject("sonarr", serviceStart))
		for i := 1; i <= 3; i++ {
			r.closeSubject(fmt.Sprintf("release:sonarr:%d", i), toast.Resolved)
		}
		r.raise(toast.Toast{Kind: testdata.KindItemFailed, Subject: "release:sonarr:4", To: toast.Accounts(alice), Facts: map[string]any{"item": "x"}})
		if got := r.toast(f.ID); got.State != toast.Closed || got.Cause != store.CauseSuperseded {
			t.Errorf("fold = state %v cause %v, want closed superseded", got.State, got.Cause)
		}
	})
	t.Run("a member replaced by another member kind of its fold moves its count", func(t *testing.T) {
		r := newRig(t)
		r.better(1, 4, "sonarr")
		old, _ := r.open(alice, "release:sonarr:2")
		r.raise(release(testdata.KindReleaseGone, "release:sonarr:2", "sonarr", "Series 2"))
		row := r.toast(old.ID)
		if row.Kind != testdata.KindReleaseGone || row.Window != old.Window || row.Fold != old.Fold {
			t.Fatalf("row = %+v, want it kept in its window and fold", row)
		}
		fold := r.toast(old.Fold)
		if fold.Facts["n"] != int64(4) || fold.Facts["count."+testdata.KindReleaseBetter] != int64(3) || fold.Facts["count."+testdata.KindReleaseGone] != int64(1) {
			t.Errorf("fold facts = %v, want n 4 with better 3 and gone 1", fold.Facts)
		}
		if w, _ := r.window(old.Window); w.Members != 4 || w.Open != 4 || w.Counts[testdata.KindReleaseBetter] != 3 || w.Counts[testdata.KindReleaseGone] != 1 {
			t.Errorf("window = %+v, want 4 members, 4 open, better 3 and gone 1", w)
		}
	})
	t.Run("a cross-kind replace after the person turned the fold off writes no fold", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.better(1, 4, "sonarr")
		old, _ := r.open(alice, "release:sonarr:2")
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindReleaseFold: {}}))
		if f := r.toast(old.Fold); f.State != toast.Closed || f.Cause != store.CauseKindOff {
			t.Fatalf("fold = %v %v, want closed kind_off", f.State, f.Cause)
		}
		r.raise(release(testdata.KindReleaseGone, "release:sonarr:2", "sonarr", "Series 2"))
		for _, f := range r.ofKind(alice, testdata.KindReleaseFold) {
			if f.State == toast.Open {
				t.Errorf("open fold %+v, want none while the fold is off", f)
			}
		}
	})
	t.Run("a member replaced by another fold's member joins that window", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.better(1, 1, "sonarr")
		old := r.ofKind(alice, testdata.KindReleaseBetter)[0]
		r.raise(review("release:sonarr:1", alice, "alice"))
		row := r.toast(old.ID)
		if row.Kind != testdata.KindReview || row.Window == "" || row.Window == old.Window {
			t.Fatalf("row = %+v, want it in a review window", row)
		}
		if w, _ := r.window(row.Window); w.Kind != testdata.KindReviewFold || w.Open != 1 {
			t.Errorf("window = %+v", w)
		}
		if w, _ := r.window(old.Window); w.Open != 0 {
			t.Errorf("the old window kept the member open: %+v", w)
		}
	})
}

func review(subject, receiver, owner string) toast.Toast {
	return toast.Toast{Kind: testdata.KindReview, Subject: subject, To: toast.Person(receiver), Facts: map[string]any{
		"owner": owner, "owner_login": owner + "-login", "repo": "repo",
	}}
}

func TestWindowFold(t *testing.T) {
	t.Run("members push nothing and the window runs on the top of the hour", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.advance(20 * time.Minute)
		r.raise(review("review:1", alice, "alice"))
		m, ok := r.open(alice, "review:1")
		if !ok || m.Push.State != toast.PushNone || !m.ExpiresAt.IsZero() {
			t.Fatalf("member = %+v, want no push and no TTL of its own", m)
		}
		w, _ := r.window(m.Window)
		if !w.Start.Equal(serviceStart) || !w.End.Equal(serviceStart.Add(time.Hour)) || w.Label != "alice-login" {
			t.Errorf("window = %+v, want 09:00 to 10:00 UTC labelled alice-login", w)
		}
	})
	t.Run("in the receiver's zone", func(t *testing.T) {
		r := newRig(t)
		r.prefs(store.Preferences{Account: alice, Preset: testdata.PresetEverything, TZ: "Asia/Kolkata"})
		r.raise(review("review:1", alice, "alice"))
		m, _ := r.open(alice, "review:1")
		w, _ := r.window(m.Window)
		if want := serviceStart.Add(-30 * time.Minute); !w.Start.Equal(want) {
			t.Errorf("window start = %v, want %v, the top of the hour in Kolkata", w.Start, want)
		}
	})
	t.Run("a zone change moves the next window only", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.raise(review("review:1", alice, "alice"))
		first, _ := r.open(alice, "review:1")
		r.prefs(store.Preferences{Account: alice, Preset: testdata.PresetEverything, TZ: "Asia/Kolkata"})
		r.advance(10 * time.Minute)
		r.raise(review("review:2", alice, "alice"))
		if second, _ := r.open(alice, "review:2"); second.Window != first.Window {
			t.Error("a member inside the window opened another after the zone change")
		}
		r.advance(55 * time.Minute)
		r.raise(review("review:3", alice, "alice"))
		third, _ := r.open(alice, "review:3")
		w, _ := r.window(third.Window)
		if want := serviceStart.Add(30 * time.Minute); !w.Start.Equal(want) || !w.End.Equal(want.Add(time.Hour)) {
			t.Errorf("next window = %v to %v, want the Kolkata hour from %v", w.Start, w.End, want)
		}
	})
	t.Run("a member whose fold is off is not written", func(t *testing.T) {
		r := newRig(t)
		r.prefs(store.Preferences{Account: alice, Preset: "custom", Custom: map[string]store.Switches{
			testdata.KindReviewFold: {}, testdata.KindReview: {InApp: true, Browser: true},
		}})
		r.raise(review("review:1", alice, "alice"))
		if _, ok := r.open(alice, "review:1"); ok {
			t.Error("a window-fold member was written with its fold off")
		}
	})
	for _, sw := range []toast.Switches{{InApp: true}, {Browser: true}} {
		t.Run(fmt.Sprintf("a member with only %+v on is written", sw), func(t *testing.T) {
			r := newRig(t)
			r.prefs(store.Preferences{Account: alice, Preset: "custom", Custom: map[string]store.Switches{
				testdata.KindReviewFold: {Browser: true}, testdata.KindReview: store.Switches(sw),
			}})
			r.raise(review("review:1", alice, "alice"))
			if _, ok := r.open(alice, "review:1"); !ok {
				t.Error("the member was not written")
			}
		})
	}
	t.Run("a member with both switches off is not written", func(t *testing.T) {
		r := newRig(t)
		r.prefs(store.Preferences{Account: alice, Preset: "custom", Custom: map[string]store.Switches{
			testdata.KindReviewFold: {InApp: true, Browser: true}, testdata.KindReview: {},
		}})
		r.raise(review("review:1", alice, "alice"))
		if _, ok := r.open(alice, "review:1"); ok {
			t.Error("the member was written")
		}
	})
}

func round(subject, receiver, profile string) toast.Toast {
	return toast.Toast{Kind: testdata.KindRound, Subject: subject, To: toast.Person(receiver), Facts: map[string]any{"profile": profile, "title": subject}}
}

func TestDigestDue(t *testing.T) {
	due := func(r *rig, kind string) {
		r.t.Helper()
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			return s.DigestDue(ctx, tx, kind)
		})
	}
	digestSubject := func(day int) string { return fmt.Sprintf("round:hd:2026-12-%02d", day) }
	t.Run("delivers each waiting member now, once per local date", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.raise(round("item:1", alice, "hd"), round("item:2", alice, "hd"))
		m, _ := r.open(alice, "item:1")
		if m.Push.State != toast.PushNone || m.Fold != "" {
			t.Fatalf("member before the digest = %+v, want waiting unseen", m)
		}
		due(r, testdata.KindRoundDigest)
		d, ok := r.open(alice, digestSubject(17))
		if !ok || d.Kind != testdata.KindRoundDigest || d.Facts["n"] != int64(2) || !offered(d.Push) || d.Route != "/rounds/hd" {
			t.Fatalf("digest = %+v (open %v)", d, ok)
		}
		if m := r.toast(m.ID); m.Fold != d.ID {
			t.Errorf("member Fold = %q, want the digest %s", m.Fold, d.ID)
		}
		w, _ := r.window(d.Window)
		if !w.Delivered.Equal(serviceStart) || !w.Settled {
			t.Errorf("window = %+v, want delivered now and settled", w)
		}
		r.advance(time.Hour)
		r.raise(round("item:3", alice, "hd"))
		due(r, testdata.KindRoundDigest)
		if got := r.ofKind(alice, testdata.KindRoundDigest); len(got) != 1 {
			t.Errorf("digests = %d, want 1 on one local date", len(got))
		}
	})
	t.Run("the next date's digest closes the earlier one superseded and its members folded", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.advance(10 * time.Hour)
		r.raise(round("item:1", alice, "hd"))
		due(r, testdata.KindRoundDigest)
		first, _ := r.open(alice, digestSubject(17))
		r.advance(6 * time.Hour) // the next date, inside the digest's 8 h TTL
		r.raise(round("item:2", alice, "hd"))
		due(r, testdata.KindRoundDigest)
		if got := r.toast(first.ID); got.State != toast.Closed || got.Cause != store.CauseSuperseded {
			t.Errorf("day 1's digest = state %v cause %v, want closed superseded", got.State, got.Cause)
		}
		if m, _ := r.open(alice, "item:1"); m.ID != "" {
			t.Errorf("day 1's member is still open: %+v", m)
		}
		if m := r.ofKind(alice, testdata.KindRound)[0]; m.Cause != store.CauseFolded {
			t.Errorf("day 1's member cause = %v, want folded", m.Cause)
		}
		if _, ok := r.open(alice, digestSubject(18)); !ok {
			t.Error("day 2's digest did not deliver")
		}
	})
	t.Run("a window with no open member delivers nothing", func(t *testing.T) {
		r := newRig(t)
		r.everything(alice)
		r.raise(round("item:1", alice, "hd"))
		r.closeSubject("item:1", toast.Resolved)
		due(r, testdata.KindRoundDigest)
		if got := r.ofKind(alice, testdata.KindRoundDigest); len(got) != 0 {
			t.Errorf("digests = %+v, want none", got)
		}
	})
	t.Run("a kind that is not an Event digest is dropped", func(t *testing.T) {
		r := newRig(t)
		due(r, testdata.KindPickDigest)
		due(r, testdata.KindRound)
		if got := r.counter("toast_dropped_total", "unknown_kind"); got != 2 {
			t.Errorf("toast_dropped_total{unknown_kind} = %v, want 2", got)
		}
	})
}
