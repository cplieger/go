package toasttest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// denied is a fake Config.Authorize: every principal reads every kind but
// the denied ones, and the demoted accounts read nothing.
type denied struct {
	*testdata.Rights
	kinds map[string]bool
}

func (d *denied) authorize(ctx context.Context, tx *sqlitestore.Tx, p toast.Principal, kind, subject string) bool {
	return !d.kinds[kind] && d.Authorize(ctx, tx, p, kind, subject)
}

// newReadRig is a ready rig whose read check the test changes through the
// answered denied.
func newReadRig(t *testing.T, opts ...HarnessOption) (*rig, *denied) {
	t.Helper()
	d := &denied{Rights: testdata.NewRights(), kinds: map[string]bool{}}
	r := newRig(t, append([]HarnessOption{WithConfig(func(cfg *toast.Config) { cfg.Authorize = d.authorize })}, opts...)...)
	r.svc.MarkReady()
	return r, d
}

func (r *rig) list(p toast.Principal, q toast.ListQuery) toast.ListPage {
	r.t.Helper()
	page, err := r.svc.List(r.t.Context(), p, q)
	if err != nil {
		r.t.Fatalf("List: %v", err)
	}
	return page
}

func subjects(views []toast.View) []string {
	out := make([]string, 0, len(views))
	for i := range views {
		out = append(out, views[i].Subject)
	}
	return out
}

func TestGet(t *testing.T) {
	r, d := newReadRig(t)
	r.raise(itemFailed("item:1"))
	row, _ := r.open(alice, "item:1")
	t.Run("answers the receiver's toast with its words", func(t *testing.T) {
		v, err := r.svc.Get(t.Context(), testdata.Session(alice), row.ID, "en")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if v.ID != row.ID || v.Title != "item:1 failed" || v.Body != "Open it to see why." || v.Action != "Open" ||
			v.Level != toast.Important || v.Tone != toast.ToneDanger || v.State != toast.Open || v.Rev != row.Rev ||
			v.Route != "/items/item:1" || v.Subject != "item:1" || v.Push != toast.PushOffered || v.Condition != "" {
			t.Errorf("View = %+v", v)
		}
	})
	t.Run("a kind with no Tone answers its level's", func(t *testing.T) {
		r.raise(toast.Toast{Kind: testdata.KindMention, Subject: "post:1", To: toast.Person(alice), Facts: map[string]any{"author": "Bob", "post": "1"}})
		m, _ := r.open(alice, "post:1")
		if v, err := r.svc.Get(t.Context(), testdata.Session(alice), m.ID, "en"); err != nil || v.Tone != toast.ToneWarning {
			t.Errorf("Get = Tone %d, %v; want the Important level's warning", v.Tone, err)
		}
	})
	t.Run("in the reader's best language", func(t *testing.T) {
		v, _ := r.svc.Get(t.Context(), testdata.Session(alice), row.ID, "ja-JP")
		if v.Title != "item:1が失敗しました" {
			t.Errorf("Title = %q, want the Japanese words", v.Title)
		}
		v, _ = r.svc.Get(t.Context(), testdata.Session(alice), row.ID, "fr")
		if v.Title != "item:1 failed" {
			t.Errorf("Title = %q, want the default language for an unmatched tag", v.Title)
		}
	})
	for _, c := range []struct {
		name string
		p    toast.Principal
		id   string
	}{
		{name: "another account's toast", p: testdata.Session(bob), id: row.ID},
		{name: "an unknown id", p: testdata.Session(alice), id: "nope"},
		{name: "a key without the read scope", p: testdata.Key(alice, false), id: row.ID},
	} {
		t.Run(c.name+" is not found", func(t *testing.T) {
			if _, err := r.svc.Get(t.Context(), c.p, c.id, "en"); !errors.Is(err, toast.ErrNotFound) {
				t.Errorf("Get = %v, want ErrNotFound", err)
			}
		})
	}
	t.Run("a kind the reader may no longer read is not found", func(t *testing.T) {
		d.kinds[testdata.KindItemFailed] = true
		defer delete(d.kinds, testdata.KindItemFailed)
		if _, err := r.svc.Get(t.Context(), testdata.Session(alice), row.ID, "en"); !errors.Is(err, toast.ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
	})
	t.Run("a condition its kind's Sync tracks carries its id", func(t *testing.T) {
		r.sync(testdata.KindItemStalled)
		r.sync(testdata.KindItemStalled, itemStalled("item:9", "copy"))
		held, _ := r.open(alice, "item:9")
		v, err := r.svc.Get(t.Context(), testdata.Session(alice), held.ID, "en")
		if err != nil || v.Condition != "item:9" || v.Push != toast.PushHeld {
			t.Errorf("View = %+v, %v; want Condition item:9 and a held push", v, err)
		}
	})
}

func TestReadsBeforeReady(t *testing.T) {
	r := newRig(t)
	if _, err := r.svc.Get(t.Context(), testdata.Session(alice), "x", "en"); !errors.Is(err, toast.ErrStarting) {
		t.Errorf("Get = %v, want ErrStarting", err)
	}
	if _, err := r.svc.List(t.Context(), testdata.Session(alice), toast.ListQuery{}); !errors.Is(err, toast.ErrStarting) {
		t.Errorf("List = %v, want ErrStarting", err)
	}
}

func TestList(t *testing.T) {
	t.Run("newest first, paged with a cursor", func(t *testing.T) {
		r, _ := newReadRig(t)
		for _, s := range []string{"item:1", "item:2", "item:3"} {
			r.raise(itemFailed(s))
			r.advance(time.Second)
		}
		first := r.list(testdata.Session(alice), toast.ListQuery{Limit: 2})
		if got := subjects(first.Toasts); len(got) != 2 || got[0] != "item:3" || got[1] != "item:2" || first.Next == "" {
			t.Fatalf("first page = %v next %q", got, first.Next)
		}
		second := r.list(testdata.Session(alice), toast.ListQuery{Limit: 2, Cursor: first.Next})
		if got := subjects(second.Toasts); len(got) != 1 || got[0] != "item:1" || second.Next != "" {
			t.Errorf("second page = %v next %q", got, second.Next)
		}
		if first.OpenTotal != 3 || first.Badge != 3 {
			t.Errorf("OpenTotal %d Badge %d, want 3 and 3", first.OpenTotal, first.Badge)
		}
	})
	t.Run("members list only under their fold, which counts once", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.better(1, 4, "sonarr")
		fold, _ := r.open(alice, foldSubject("sonarr", serviceStart))
		all := r.list(testdata.Session(alice), toast.ListQuery{})
		folded := 0
		for _, v := range all.Toasts {
			if v.Fold == fold.ID {
				folded++
			}
		}
		if len(all.Toasts) != 5 || folded != 4 {
			t.Errorf("list = %d views, %d under the fold; want the fold and its 4 members", len(all.Toasts), folded)
		}
		open := r.list(testdata.Session(alice), toast.ListQuery{OpenOnly: true})
		if got := subjects(open.Toasts); len(got) != 1 || got[0] != fold.Subject {
			t.Errorf("open-only = %v, want the fold alone", got)
		}
		if open.OpenTotal != 1 || open.Badge != 0 {
			t.Errorf("OpenTotal %d Badge %d, want 1 Info toast and no badge", open.OpenTotal, open.Badge)
		}
	})
	t.Run("a member waiting for its window fold lists nowhere", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.everything(alice)
		r.raise(review("review:1", alice, "alice"))
		page := r.list(testdata.Session(alice), toast.ListQuery{})
		if len(page.Toasts) != 0 || page.OpenTotal != 0 {
			t.Errorf("list = %v total %d, want nothing", subjects(page.Toasts), page.OpenTotal)
		}
	})
	t.Run("a closed toast lists but is not counted", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(itemFailed("item:1"), itemFailed("item:2"))
		r.closeSubject("item:1", toast.Resolved)
		page := r.list(testdata.Session(alice), toast.ListQuery{})
		if len(page.Toasts) != 2 || page.OpenTotal != 1 {
			t.Errorf("list = %v total %d, want both listed and 1 open", subjects(page.Toasts), page.OpenTotal)
		}
		if open := r.list(testdata.Session(alice), toast.ListQuery{OpenOnly: true}); len(open.Toasts) != 1 {
			t.Errorf("open-only = %v", subjects(open.Toasts))
		}
	})
	t.Run("a limit past either end is that end", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(itemFailed("item:1"), itemFailed("item:2"))
		if got := r.list(testdata.Session(alice), toast.ListQuery{Limit: -5}); len(got.Toasts) != 1 {
			t.Errorf("Limit -5 listed %d, want 1", len(got.Toasts))
		}
		if got := r.list(testdata.Session(alice), toast.ListQuery{Limit: 500}); len(got.Toasts) != 2 {
			t.Errorf("Limit 500 listed %d, want 2", len(got.Toasts))
		}
	})
}

func TestReadAuthorization(t *testing.T) {
	t.Run("a demoted receiver's toast leaves the list and the count", func(t *testing.T) {
		r, d := newReadRig(t)
		r.raise(itemFailed("item:1"))
		d.Demote(alice)
		page := r.list(testdata.Session(alice), toast.ListQuery{})
		if len(page.Toasts) != 0 || page.OpenTotal != 0 || page.Badge != 0 {
			t.Errorf("after the demotion = %v total %d badge %d", subjects(page.Toasts), page.OpenTotal, page.Badge)
		}
		if row, _ := r.open(alice, "item:1"); row.State != toast.Open {
			t.Errorf("the read changed the row: %v", row.State)
		}
	})
	t.Run("a kind the reader may not read leaves only that answer", func(t *testing.T) {
		r, d := newReadRig(t)
		r.raise(itemFailed("item:1"), password("pw:1"))
		d.kinds[testdata.KindItemFailed] = true
		page := r.list(testdata.Session(alice), toast.ListQuery{})
		if got := subjects(page.Toasts); len(got) != 1 || got[0] != "pw:1" || page.OpenTotal != 1 {
			t.Errorf("list = %v total %d, want pw:1 alone", got, page.OpenTotal)
		}
	})
	t.Run("a narrow key lists nothing and expires nothing", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(itemFailed("item:1"))
		row, _ := r.open(alice, "item:1")
		r.update(func(tx *store.Tx) error {
			return errors.Join(
				putSub(tx, store.Subscription{ID: "s1", Account: alice}, ""),
				tx.PutDelivery(&store.Delivery{ToastID: row.ID, SubscriptionID: "s1", State: store.DeliveryPending, NextAt: serviceStart}),
			)
		})
		if page := r.list(testdata.Key(alice, false), toast.ListQuery{}); len(page.Toasts) != 0 || page.OpenTotal != 0 {
			t.Errorf("a key without the read scope listed %v", subjects(page.Toasts))
		}
		if ds := r.deliveries(row.ID); len(ds) != 1 || ds[0].State != store.DeliveryPending {
			t.Errorf("deliveries = %+v, want the holder's pending delivery kept", ds)
		}
	})
}

func TestDismissAndMarkSeen(t *testing.T) {
	for _, c := range []struct {
		call  func(*toast.Service, context.Context, toast.Principal, string) error
		name  string
		state toast.State
	}{
		{name: "Dismiss", state: toast.Dismissed, call: (*toast.Service).Dismiss},
		{name: "MarkSeen", state: toast.Seen, call: (*toast.Service).MarkSeen},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := newReadRig(t)
			r.raise(itemFailed("item:1"))
			row, _ := r.open(alice, "item:1")
			r.update(func(tx *store.Tx) error {
				return errors.Join(
					putSub(tx, store.Subscription{ID: "s1", Account: alice}, ""),
					tx.PutDelivery(&store.Delivery{ToastID: row.ID, SubscriptionID: "s1", State: store.DeliveryPending, NextAt: serviceStart}),
				)
			})
			if err := c.call(r.svc, t.Context(), testdata.Session(bob), row.ID); !errors.Is(err, toast.ErrNotFound) {
				t.Errorf("another account's %s = %v, want ErrNotFound", c.name, err)
			}
			if err := c.call(r.svc, t.Context(), testdata.Session(alice), row.ID); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			first := r.toast(row.ID)
			r.advance(time.Minute)
			if err := c.call(r.svc, t.Context(), testdata.Session(alice), row.ID); err != nil {
				t.Fatalf("a second %s: %v", c.name, err)
			}
			got := r.toast(row.ID)
			if got.Rev != first.Rev || !got.ClosedAt.Equal(first.ClosedAt) {
				t.Errorf("a second %s wrote the row again: rev %d to %d", c.name, first.Rev, got.Rev)
			}
			if got.State != c.state || got.Cause != 0 || got.Push.State != toast.PushNone {
				t.Errorf("row = state %v cause %v push %v, want %v with no cause and no push", got.State, got.Cause, got.Push.State, c.state)
			}
			if ds := r.deliveries(row.ID); ds[0].State != store.DeliveryExpired {
				t.Errorf("delivery = %v, want expired", ds[0].State)
			}
		})
	}
	t.Run("a dismissed fold member's fold stays while others are open", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.better(1, 4, "sonarr")
		fold, _ := r.open(alice, foldSubject("sonarr", serviceStart))
		m := r.ofKind(alice, testdata.KindReleaseBetter)[0]
		if err := r.svc.Dismiss(t.Context(), testdata.Session(alice), m.ID); err != nil {
			t.Fatal(err)
		}
		if got := r.toast(fold.ID); got.State != toast.Open {
			t.Errorf("fold = %v, want open", got.State)
		}
	})
}

func TestDateForm(t *testing.T) {
	r, _ := newReadRig(t)
	r.prefs(store.Preferences{Account: alice, Preset: testdata.PresetEverything, TZ: "Europe/Paris"})
	paris := testdata.Paris()
	now := serviceStart.In(paris) // Thu 17 Dec 2026 10:00 in Paris
	for i, days := range testdata.FactDays {
		at := time.Date(now.Year(), now.Month(), now.Day()-days, 21, 14, 0, 0, paris)
		r.raise(toast.Toast{
			Kind: testdata.KindImport, Subject: "import:" + string(rune('a'+i)), To: toast.Starter(alice),
			Facts: map[string]any{"job": "j", "series": "S", "finished": at},
		})
	}
	cases := []struct{ subject, lang, want string }{
		{subject: "import:a", lang: "en", want: "Finished 21:14, job j."},
		{subject: "import:b", lang: "en", want: "Finished Mon 21:14, job j."},
		{subject: "import:c", lang: "en", want: "Finished 7 Dec, job j."},
		{subject: "import:d", lang: "en", want: "Finished 12 Nov 2025, job j."},
		{subject: "import:b", lang: "ja", want: "月 21:14に完了、ジョブj。"},
		{subject: "import:c", lang: "ja", want: "12月7日に完了、ジョブj。"},
		{subject: "import:d", lang: "ja", want: "2025年11月12日に完了、ジョブj。"},
	}
	for _, c := range cases {
		t.Run(c.subject+" in "+c.lang, func(t *testing.T) {
			row, _ := r.open(alice, c.subject)
			v, err := r.svc.Get(t.Context(), testdata.Session(alice), row.ID, c.lang)
			if err != nil || v.Body != c.want {
				t.Errorf("Body = %q, %v; want %q", v.Body, err, c.want)
			}
		})
	}
	t.Run("in the reader's zone", func(t *testing.T) {
		r.prefs(store.Preferences{Account: alice, Preset: testdata.PresetEverything})
		row, _ := r.open(alice, "import:a")
		if v, _ := r.svc.Get(t.Context(), testdata.Session(alice), row.ID, "en"); v.Body != "Finished 20:14, job j." {
			t.Errorf("Body = %q, want the time in UTC, the app's zone", v.Body)
		}
	})
}

func TestFoldWordsRendered(t *testing.T) {
	r, _ := newReadRig(t)
	r.raise(
		release(testdata.KindReleaseGone, "r:1", "sonarr", "A"),
		release(testdata.KindReleaseBetter, "r:2", "sonarr", "B"),
		release(testdata.KindReleaseUpgrade, "r:3", "sonarr", "C"),
		release(testdata.KindReleaseBetter, "r:4", "sonarr", "A"),
		release(testdata.KindReleaseBetter, "r:5", "sonarr", "D"),
	)
	f, _ := r.open(alice, foldSubject("sonarr", serviceStart))
	// {counts} follows the table's kind order, not the arrival order, and
	// release.upgrade counts under release.better's key.
	cases := []struct{ lang, title, body string }{
		{lang: "en", title: "4 better releases and 1 gone in sonarr label", body: "For A and B and 2 more."},
		{lang: "ja", title: "sonarr label: より良いリリース4件と消えたもの1件", body: "AとBほか2件。"},
	}
	for _, c := range cases {
		t.Run(c.lang, func(t *testing.T) {
			v, err := r.svc.Get(t.Context(), testdata.Session(alice), f.ID, c.lang)
			if err != nil || v.Title != c.title || v.Body != c.body {
				t.Errorf("words = %q / %q, %v; want %q / %q", v.Title, v.Body, err, c.title, c.body)
			}
		})
	}
}

func TestFoldWordsOneMember(t *testing.T) {
	r, _ := newReadRig(t)
	put := func(id string, n int64) {
		r.update(func(tx *store.Tx) error {
			return tx.PutToast(&store.Toast{
				ID: id, Receiver: alice, Kind: testdata.KindReviewFold, Subject: "review:alice:" + id, Route: "/reviews/alice",
				State: toast.Open, RaisedAt: serviceStart, Push: store.Push{State: toast.PushNone},
				Facts: map[string]any{"n": n, "start": serviceStart, "owner": "alice-login", "count." + testdata.KindReview: n, "list.more": int64(0)},
			})
		})
	}
	put("one", 1)
	put("two", 2)
	cases := []struct{ id, title, body string }{
		{id: "one", title: "A review request for alice-login", body: "Since 09:00: 1 review request."},
		{id: "two", title: "2 review requests for alice-login", body: "Since 09:00: 2 review requests."},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			v, err := r.svc.Get(t.Context(), testdata.Session(alice), c.id, "en")
			if err != nil || v.Title != c.title || v.Body != c.body {
				t.Errorf("words = %q / %q, %v; want %q / %q", v.Title, v.Body, err, c.title, c.body)
			}
		})
	}
}
