package messages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/bolttable/v2/settings"
	"github.com/cplieger/go/api"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/outbound/webpush"
	"github.com/cplieger/go/outbound/webpush/pushtest"
)

// world is an app with three people: ann reads and signs in, bob reads,
// cat only signs in. A browser's service takes what is sent.
type world struct {
	*Messages
	t     *testing.T
	store *bolttabletest.Store
	srv   *httptest.Server
	push  *pushtest.Server
	logs  *bytes.Buffer
	mu    sync.Mutex
	at    time.Time
	holds map[int64][]string
	cfg   Config
}

const (
	ann = 1
	bob = 2
	cat = 3
)

var testKinds = []Kind{
	{Name: "main_fails", About: "The main branch fails.", Level: Urgent, Needs: "repos.read"},
	{Name: "added", About: "Something was added.", Level: Ordinary, Needs: "repos.read"},
	{Name: "chatter", About: "Every small thing.", Level: Ordinary, Needs: "repos.read", Off: true},
	{Name: "signed_in", About: "Somebody signed in as you.", Level: Important, Always: true},
}

const testWords = `{"en": {"main_fails": "{name} fails on main.", "added": "{name} was added by {who}.", "main_fails.name": "A main branch fails.",
	"signed_in": "Somebody signed in with {name}.", "signed_in.name": "Somebody signed in as you.", "other": "Something happened.", "more": "There are more.", "try": "It works.", "over": "Over: {text}"}}`

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, at: time.Now(), logs: &bytes.Buffer{}, push: pushtest.NewServer(t), holds: map[int64][]string{ann: {"repos.read"}, bob: {"repos.read"}, cat: {}}}
	s := bolttable.Must(bolttable.NewSchema("app"))
	kept := bolttable.Must(Define(s, "app.messages"))
	all := bolttable.Must(settings.New(bolttable.Must(s.Namespace("settings", bolttable.NamespaceOptions{ID: "app.settings"})), "app.settings"))
	ways := bolttable.Must(DefineWays(all, "repos.read", "repos.edit", testKinds))
	w.store = bolttabletest.NewStore(t, s, bolttable.Options{Name: "app"})
	w.cfg = Config{
		DB: w.store.DB, Kinds: testKinds, App: "Trial", Site: "https://app.example.org", Contact: "https://example.org/app",
		Sealer: sealed.NewEphemeral(), Log: slog.New(slog.NewTextHandler(w.logs, nil)), Words: []byte(testWords), Ways: ways,
		Holders: w.holders,
		PersonOf: func(ctx context.Context) int64 {
			n, _ := strconv.ParseInt(api.Caller(ctx).ID, 10, 64)
			return n
		},
	}
	w.cfg.SessionOf = func(ctx context.Context) int64 { return w.cfg.PersonOf(ctx) * 100 }
	w.open(kept)
	return w
}

func (w *world) holders(_ context.Context, need string) (ids []int64, _ error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, has := range w.holds {
		if need == api.SignedIn || slices.Contains(has, need) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (w *world) open(kept *Kept) {
	w.t.Helper()
	w.cfg.Changes = api.NewChanges("1")
	m, calls, err := New(w.t.Context(), kept, w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	m.now = func() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.at }
	key, err := m.key(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	m.push.out = pushtest.NewSender(w.t, w.push, webpush.Config{Key: key, Contact: w.cfg.Contact})
	m.push.pause = []time.Duration{0, 0, 0}
	w.Messages = m
	a, err := api.New(api.Config{
		Title: "Trial", Version: "1.0", Calls: calls, Changes: w.cfg.Changes, Log: w.cfg.Log,
		Permissions: []api.Permission{{Name: "repos.read", About: "Read."}},
		Guard: func(r *http.Request, need string) (*api.Who, error) {
			id := r.Header.Get("Person")
			n, _ := strconv.ParseInt(id, 10, 64)
			w.mu.Lock()
			defer w.mu.Unlock()
			if need != api.SignedIn && !slices.Contains(w.holds[n], need) {
				return nil, api.Refuse(api.PermissionNeeded, "")
			}
			return &api.Who{Context: r.Context(), ID: id, Name: id}, nil
		},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	w.srv = httptest.NewServer(a.Bare())
	w.t.Cleanup(w.srv.Close)
}

// ask sends a call as a person and reads the answer into out.
func (w *world) ask(person int64, method, path string, body, out any) int {
	w.t.Helper()
	var b io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			w.t.Fatal(err)
		}
		b = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(w.t.Context(), method, w.srv.URL+path, b)
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Person", strconv.FormatInt(person, 10))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	if out != nil && res.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			w.t.Fatalf("%s %s: %v in %s", method, path, err, raw)
		}
	} else if out != nil {
		w.t.Fatalf("%s %s: %d %s\n%s", method, path, res.StatusCode, raw, w.logs)
	}
	return res.StatusCode
}

func (w *world) list(person int64) (out MessageList) {
	w.t.Helper()
	w.ask(person, "GET", "/api/messages", nil, &out)
	return out
}

func (w *world) raise(msg Message) {
	w.t.Helper()
	if err := w.store.DB.Update(w.t.Context(), func(tx *bolttable.Tx) error { return w.Raise(tx, msg) }); err != nil {
		w.t.Fatal(err)
	}
}

func fails(n int) Message {
	return Message{Kind: "main_fails", Subject: "repo " + strconv.Itoa(n), Values: map[string]any{"name": "repo " + strconv.Itoa(n)}, To: "/items/" + strconv.Itoa(n)}
}

func (w *world) told(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Error(err)
	}
}

func (w *world) later(d time.Duration) { w.mu.Lock(); defer w.mu.Unlock(); w.at = w.at.Add(d) }

// browser adds a browser for a person and gives its number.
func (w *world) browser(person int64, private bool) string {
	w.t.Helper()
	sub := pushtest.Subscription(w.push)
	sub.Endpoint += "-" + strconv.FormatInt(person, 10)
	var d MessageDevice
	w.ask(person, "POST", "/api/messages/devices", map[string]any{
		"endpoint": sub.Endpoint, "p256dh": sub.P256dh, "auth": sub.Auth, "name": "Firefox on Linux", "private": private, "lang": "en",
	}, &d)
	return d.ID
}

type shownThere struct {
	Notification struct {
		Title, Body, Navigate, Lang, Tag string
		AppBadge                         string `json:"app_badge"`
	} `json:"notification"`
	WebPush  int    `json:"web_push"`
	AppBadge string `json:"app_badge"`
}

// send lets ten seconds pass, sends what is due and gives what arrived since
// the last time.
func (w *world) send(want int) (got []shownThere) {
	w.t.Helper()
	before := len(w.push.Requests())
	w.later(wait)
	if _, err := w.Messages.push.round(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	end := time.Now().Add(5 * time.Second)
	for len(w.push.Requests()) < before+want && time.Now().Before(end) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond) // one too many would come now
	all := w.push.Requests()[before:]
	if len(all) != want {
		w.t.Fatalf("%d messages arrived, want %d", len(all), want)
	}
	for _, m := range all {
		var s shownThere
		if err := json.Unmarshal(m.Payload, &s); err != nil {
			w.t.Fatal(err)
		}
		got = append(got, s)
	}
	return got
}

func TestListShowsWhatThePersonMaySee(t *testing.T) {
	w := newWorld(t)
	w.raise(fails(7))
	w.raise(Message{Kind: "signed_in", Subject: "1", To: "/account", Person: cat})
	if got := w.list(ann); got.Total != 1 || got.Unseen != 1 || got.Items[0].Kind != "main_fails" || got.Items[0].Values["name"] != "repo 7" || got.Items[0].To != "/items/7" {
		t.Errorf("ann sees %+v", got)
	}
	if got := w.list(cat); got.Total != 1 || got.Items[0].Kind != "signed_in" {
		t.Errorf("cat sees %+v", got)
	}
	w.mu.Lock()
	w.holds[ann] = nil
	w.mu.Unlock()
	if got := w.list(ann); got.Total != 0 {
		t.Errorf("without the right ann still sees %+v", got)
	}
}

func TestSameSubjectReplacesAndSettles(t *testing.T) {
	w := newWorld(t)
	w.raise(fails(7))
	w.ask(ann, "POST", "/api/messages/seen", map[string]any{"ids": []uint64{w.list(ann).Items[0].ID}}, nil)
	if got := w.list(ann); got.Unseen != 0 || !got.Items[0].Seen {
		t.Errorf("after it was seen: %+v", got)
	}
	if got := w.list(bob); got.Unseen != 1 {
		t.Errorf("bob has not seen it: %+v", got)
	}
	w.raise(fails(7))
	w.raise(fails(8))
	if got := w.list(ann); got.Total != 2 || got.Unseen != 2 || got.Items[0].Subject() != "/items/8" {
		t.Errorf("a new one about the same: %+v", got)
	}
	if err := w.store.DB.Update(t.Context(), func(tx *bolttable.Tx) error { return w.Settle(tx, "main_fails", "repo 7") }); err != nil {
		t.Fatal(err)
	}
	if got := w.list(ann); got.Total != 1 || got.Items[0].To != "/items/8" {
		t.Errorf("after it was over: %+v", got)
	}
}

func (s MessageShown) Subject() string { return s.To }

func TestWishChoosesByLevelAndKind(t *testing.T) {
	w := newWorld(t)
	w.raise(fails(1))
	w.raise(Message{Kind: "added", Subject: "a", To: "/a"})
	w.raise(Message{Kind: "chatter", Subject: "c", To: "/c"})
	w.raise(Message{Kind: "signed_in", Subject: "s", To: "/account", Person: ann})
	for _, c := range []struct {
		choice string
		kinds  []string
		want   int
	}{{"all", nil, 3}, {"important", nil, 2}, {"urgent", nil, 2}, {"own", []string{"chatter"}, 2}, {"own", nil, 1}} {
		var got MessageWish
		w.ask(ann, "PUT", "/api/messages/wish", map[string]any{"choice": c.choice, "kinds": append([]string{}, c.kinds...)}, &got)
		if n := w.list(ann).Total; n != c.want {
			t.Errorf("%s %v shows %d, want %d", c.choice, c.kinds, n, c.want)
		}
		if len(got.Offered) != 4 || !got.Offered[3].On {
			t.Errorf("%s offers %+v", c.choice, got.Offered)
		}
	}
	if code := w.ask(ann, "PUT", "/api/messages/wish", map[string]any{"choice": "own", "kinds": []string{"nothing"}}, nil); code != 400 {
		t.Errorf("a kind that is not there: %d", code)
	}
	var got MessageWish
	if w.ask(cat, "GET", "/api/messages/wish", nil, &got); len(got.Offered) != 1 {
		t.Errorf("cat is offered %+v", got.Offered)
	}
	if code := w.ask(0, "PUT", "/api/messages/wish", map[string]any{"choice": "all", "kinds": []string{}}, nil); code != 403 {
		t.Errorf("a key without a person: %d", code)
	}
}

// A mistake in a message never costs the app what it saves with it.
func TestMistakeLeavesTheSaveAlone(t *testing.T) {
	w := newWorld(t)
	circle := map[string]any{}
	circle["itself"] = circle
	for name, tt := range map[string]struct {
		msg      Message
		to, says string // to is empty for one that is left out
	}{
		"unknown kind":         {Message{Kind: "no", To: "/"}, "", "no such kind"},
		"nobody":               {Message{Kind: "signed_in", To: "/"}, "", "Person is not set"},
		"another site":         {Message{Kind: "added", To: "//evil.example"}, "/", "no place in the app"},
		"another site, hidden": {Message{Kind: "added", To: "/\\evil.example"}, "/", "no place in the app"},
		"no address":           {Message{Kind: "added", To: "items"}, "/", "no place in the app"},
		"a call":               {Message{Kind: "added", To: "/api/people"}, "/", "no place in the app"},
		"a name with a %":      {Message{Kind: "added", To: "/files/100% Wolf"}, "/", "no place in the app"},
		"odd values": {Message{Kind: "added", To: "/x", Values: map[string]any{
			"list": []string{"a"}, "yes": true, "big": uint64(7), "at": time.Unix(0, 0).UTC(), "none": math.NaN(), "circle": circle,
		}}, "/x", ""},
	} {
		w.logs.Reset()
		w.raise(tt.msg) // fails the test when the save fails
		got := w.list(ann)
		if (tt.to == "") != (got.Total == 0) || got.Total == 1 && got.Items[0].To != tt.to || !strings.Contains(w.logs.String(), tt.says) {
			t.Errorf("%s: %+v, log %s", name, got.Items, w.logs)
		}
		if tt.msg.Values != nil {
			if v := got.Items[0].Values; v["list"] != `["a"]` || v["yes"] != true || v["big"] != 7.0 || v["at"] != "1970-01-01T00:00:00Z" || v["none"] != "?" || v["circle"] != "?" {
				t.Errorf("%s became %v", name, v)
			}
		}
		if err := w.store.DB.Update(t.Context(), func(tx *bolttable.Tx) error { return w.Settle(tx, tt.msg.Kind, tt.msg.Subject) }); err != nil {
			t.Fatal(err)
		}
	}
}

// Who took over a sign-in cannot keep it from its owner: neither by marking
// the message as seen, nor by many of them, nor by signing the others out.
func TestOwnSignInIsAlwaysToldAtOnce(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	about := func(n int) Message {
		return Message{Kind: "signed_in", Subject: strconv.Itoa(n), To: "/account", Person: ann, Values: map[string]any{"name": "phone"}}
	}
	for n := range 9 {
		w.raise(about(n))
	}
	var ids []uint64
	for _, m := range w.list(ann).Items {
		ids = append(ids, m.ID)
	}
	w.ask(ann, "POST", "/api/messages/seen", map[string]any{"ids": ids}, nil)
	w.told(w.SignedOut(ann, 999))
	w.raise(fails(1)) // no more of anything else
	var left MessageDevices
	if w.ask(ann, "GET", "/api/messages/devices", nil, &left); len(left.Items) != 0 {
		t.Errorf("a browser that was signed out is listed: %+v", left)
	}
	for _, got := range w.send(9) {
		if got.Notification.Body != "Somebody signed in as you." {
			t.Errorf("it says %q", got.Notification.Body)
		}
	}
	w.later(lastWords)
	w.raise(about(10))
	w.send(0)
}

// A key adds no browser: that would outlive the key and show more than it may.
func TestKeyAddsNoBrowser(t *testing.T) {
	w := newWorld(t)
	id := w.browser(ann, false)
	w.Messages.cfg.SessionOf = func(context.Context) int64 { return 0 }
	sub := pushtest.Subscription(w.push)
	body := map[string]any{"endpoint": sub.Endpoint + "-9", "p256dh": sub.P256dh, "auth": sub.Auth, "name": "x", "lang": "en"}
	add := w.ask(ann, "POST", "/api/messages/devices", body, nil)
	remove := w.ask(ann, "DELETE", "/api/messages/devices/"+id, nil, nil)
	try := w.ask(ann, "POST", "/api/messages/devices/"+id+"/try", nil, nil)
	if add != 403 || remove != 403 || try != 403 {
		t.Errorf("a key adds: %d, removes: %d, tries: %d", add, remove, try)
	}
}

// Twenty made-up browsers push no real one out, and one that is not known
// shows no names until somebody says so.
func TestBrowserTooManyAndUnknown(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	sub := pushtest.Subscription(w.push)
	add := func(n int) int {
		return w.ask(ann, "POST", "/api/messages/devices", map[string]any{
			"endpoint": sub.Endpoint + "-x" + strconv.Itoa(n), "p256dh": sub.P256dh, "auth": sub.Auth, "name": "x", "lang": "en",
		}, nil)
	}
	for range 3 { // those that hear the last words are not without end either
		for n := range devicesMost {
			add(n)
		}
		w.told(w.SignedOut(ann, 0))
	}
	var kept []found
	if err := w.store.DB.View(t.Context(), func(r *bolttable.ReadTx) (err error) {
		kept, err = w.devicesThat(r, func(*device) bool { return true })
		return err
	}); err != nil || len(kept) > 2*devicesMost {
		t.Errorf("%d browsers are kept, %v", len(kept), err)
	}
	w.later(lastWords)
	real := w.browser(ann, false)
	w.later(time.Second)
	for n := range devicesMost - 1 {
		if code := add(n); code >= 300 {
			t.Fatalf("browser %d: %d", n+2, code)
		}
	}
	var all MessageDevices
	if code := add(99); code != 409 {
		t.Errorf("one too many: %d", code)
	}
	w.ask(ann, "GET", "/api/messages/devices", nil, &all)
	if len(all.Items) != devicesMost || all.Items[0].ID != real || all.Items[0].Private || !all.Items[1].Private {
		t.Errorf("%d are left, the first two %+v", len(all.Items), all.Items[:2])
	}
}

// A wrong clock here is no reason to forget somebody's browser.
func TestRefusedSenderKeepsTheBrowser(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.push.SetAnswer(pushtest.Answer{Status: 403})
	w.raise(fails(1))
	w.send(3)
	w.push.SetAnswer(pushtest.Answer{Status: 201})
	w.raise(fails(2))
	w.send(1)
	if !strings.Contains(w.logs.String(), "is the clock of this machine right?") {
		t.Errorf("nobody is told: %s", w.logs)
	}
}

// A long place or text is cut and not refused, or nobody would hear of it.
func TestLongMessageFits(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	for i, msg := range []Message{
		{Kind: "added", To: "/" + strings.Repeat("a", 3000), Values: map[string]any{"name": "x", "who": "y"}},
		{Kind: "main_fails", To: "/x", Values: map[string]any{"name": strings.Repeat("<", 3000)}},
	} {
		w.raise(msg)
		if got := w.send(1)[0].Notification; got.Body == "" || (i == 0) != strings.HasSuffix(got.Navigate, ".org/") {
			t.Errorf("%d: it says %q and leads to %q", i, got.Body, got.Navigate)
		}
	}
}

// The number on the app's icon is what the person has not seen: nothing they
// may not see or do not want counts, and the message itself does.
func TestNumberForTheIcon(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.raise(fails(1))
	w.raise(Message{Kind: "chatter", To: "/"}) // off until somebody wants it
	w.raise(Message{Kind: "signed_in", To: "/account", Person: bob})
	if got := w.send(1)[0]; got.AppBadge != "1" || got.Notification.AppBadge != "1" {
		t.Errorf("the first one says %q and %q, want 1", got.AppBadge, got.Notification.AppBadge)
	}
	w.raise(fails(2))
	if got := w.send(1)[0]; got.AppBadge != "2" {
		t.Errorf("the second one says %q, want 2", got.AppBadge)
	}
	w.ask(ann, "POST", "/api/messages/seen", map[string]any{"ids": []uint64{w.list(ann).Items[0].ID, w.list(ann).Items[1].ID}}, nil)
	w.raise(fails(3))
	if got := w.send(1)[0]; got.AppBadge != "1" || w.list(ann).Unseen != 1 {
		t.Errorf("after a look it says %q, want 1 as the list", got.AppBadge)
	}
	w.told(w.SignedOut(ann, 0))
	w.raise(Message{Kind: "signed_in", To: "/account", Person: ann})
	if got := w.send(1)[0]; got.AppBadge != "" {
		t.Errorf("a browser that was signed out hears of %q messages", got.AppBadge)
	}
}

// The browsers' service reads the name of a message, and learns nothing by it.
func TestNameOfAMessageTellsNothing(t *testing.T) {
	w := newWorld(t)
	p := w.Messages.push
	one := p.tagOf(ann, "main_fails", "repo 7")
	plain := sha256.Sum256(subjectKey("main_fails", "repo 7"))
	if one != p.tagOf(ann, "main_fails", "repo 7") || one == p.tagOf(bob, "main_fails", "repo 7") || one == base64.RawURLEncoding.EncodeToString(plain[:24]) || len(one) != 32 {
		t.Errorf("the name is %s", one)
	}
}

func TestBrowserShowsWhatNobodySaw(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.browser(bob, true)
	w.browser(cat, false)
	w.raise(fails(7))
	w.send(2)
	got := w.push.Requests()
	bodies := []string{}
	for _, m := range got {
		var s shownThere
		if err := json.Unmarshal(m.Payload, &s); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, s.Notification.Body)
		if s.WebPush != 8030 || s.Notification.Title != "Trial" || s.Notification.Navigate != "https://app.example.org/items/7" || len(s.Notification.Tag) != 32 {
			t.Errorf("it says %+v", s)
		}
	}
	slices.Sort(bodies)
	if !slices.Equal(bodies, []string{"A main branch fails.", "repo 7 fails on main."}) {
		t.Errorf("bodies %q", bodies)
	}
	w.send(0) // once only

	w.raise(Message{Kind: "signed_in", Subject: "1", To: "/account", Person: ann, Values: map[string]any{"name": "Firefox"}})
	w.raise(Message{Kind: "added", Subject: "a", To: "/a", Person: ann, Values: map[string]any{"name": "a\u202eb\nc"}}) // the sentence wants more than that
	bodies = nil
	for _, s := range w.send(2) {
		bodies = append(bodies, s.Notification.Body)
	}
	slices.Sort(bodies)
	if !slices.Equal(bodies, []string{"Somebody signed in as you.", "Something happened."}) {
		t.Errorf("bodies %q", bodies)
	}

	w.raise(fails(8))
	for _, who := range []int64{ann, bob} {
		w.ask(who, "POST", "/api/messages/seen", map[string]any{"ids": []uint64{w.list(who).Items[0].ID}}, nil)
	}
	w.send(0) // both saw it in the page
}

func TestBrowserHearsNothingWithoutRight(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.raise(fails(7))
	w.raise(Message{Kind: "signed_in", Subject: "1", To: "/account", Person: ann})
	w.mu.Lock()
	delete(w.holds, ann) // switched off within the ten seconds
	w.mu.Unlock()
	w.send(0)
}

func TestManyOfAKindBecomeOne(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	for i := range 9 {
		w.raise(fails(i))
	}
	got := w.send(6)
	if n := len(slices.DeleteFunc(got, func(s shownThere) bool { return s.Notification.Body != "There are more." })); n != 1 {
		t.Errorf("%d say that there are more", n)
	}
	w.later(sameWithin)
	w.raise(fails(20))
	w.send(1)
}

func TestSeenOnesDoNotUseUpTheFive(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	for i := range 6 {
		w.raise(fails(i))
	}
	var ids []uint64
	for _, m := range w.list(ann).Items {
		ids = append(ids, m.ID)
	}
	w.ask(ann, "POST", "/api/messages/seen", map[string]any{"ids": ids}, nil)
	w.send(0)
	w.raise(fails(7))
	if got := w.send(1); got[0].Notification.Body != "repo 7 fails on main." {
		t.Errorf("the first one unseen says %q", got[0].Notification.Body)
	}
}

func TestLastWordCountsBeforeSending(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	p := w.Messages.push
	// waiting has a message wait for its turn while something changes.
	waiting := func(msg Message, change func()) {
		var held []func()
		for range atOnce {
			free, _ := p.turn(t.Context(), "fcm.googleapis.com")
			held = append(held, free)
		}
		w.raise(msg)
		w.later(wait)
		if _, err := p.round(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		change()
		for _, free := range held {
			free()
		}
	}
	waiting(fails(1), func() { w.browser(ann, true) }) // names go off
	if got := w.send(1); got[0].Notification.Body != "A main branch fails." {
		t.Errorf("with names switched off it says %q", got[0].Notification.Body)
	}
	waiting(fails(2), func() {
		w.mu.Lock()
		w.holds[ann] = nil
		w.mu.Unlock()
	})
	w.send(0)
}

func TestStopInTheMiddleForgetsNothing(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.raise(fails(1))
	w.later(wait)
	now := w.now()
	err := w.store.DB.Update(t.Context(), func(tx *bolttable.Tx) error {
		due, _, err := w.Messages.push.take(tx, now, now.Add(stale))
		if len(due) != 1 {
			t.Errorf("due: %+v", due)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	w.send(0) // it is on its way, as far as anybody knows; then the app stops
	w.Messages.push.resume(t.Context())
	w.send(1)
	w.Messages.push.resume(t.Context())
	w.send(0) // it has arrived
}

func TestServiceThatFailsIsAskedAgain(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.push.SetAnswer(pushtest.Answer{Status: 503})
	w.raise(fails(1))
	w.send(3) // each of the three tries
	w.push.SetAnswer(pushtest.Answer{Status: 410})
	w.raise(fails(2))
	w.send(1)
	var left MessageDevices
	if w.ask(ann, "GET", "/api/messages/devices", nil, &left); len(left.Items) != 0 {
		t.Errorf("a browser that is gone stays: %+v", left)
	}
	if strings.Contains(w.logs.String(), "fcm.googleapis.com/") {
		t.Errorf("an endpoint in the log: %s", w.logs)
	}
}

func TestDevicesAreOnesOwn(t *testing.T) {
	w := newWorld(t)
	id := w.browser(ann, false)
	if code := w.ask(bob, "POST", "/api/messages/devices/"+id+"/try", nil, nil); code != 404 {
		t.Errorf("bob tries ann's browser: %d", code)
	}
	w.ask(bob, "DELETE", "/api/messages/devices/"+id, nil, nil) // not bob's: it stays, as the trial below shows
	var tried MessageTried
	if w.ask(ann, "POST", "/api/messages/devices/"+id+"/try", nil, &tried); tried.Result != "sent" {
		t.Errorf("a trial: %+v", tried)
	}
	if code := w.ask(ann, "POST", "/api/messages/devices", map[string]any{"endpoint": "https://192.0.2.1/x", "p256dh": "a", "auth": "b", "name": "x", "private": false, "lang": "en"}, nil); code != 400 {
		t.Errorf("an address that is no browser's service: %d", code)
	}
	// The same browser, used by somebody else now: ann's messages stop there.
	sub := pushtest.Subscription(w.push)
	w.ask(bob, "POST", "/api/messages/devices", map[string]any{"endpoint": sub.Endpoint + "-1", "p256dh": sub.P256dh, "auth": sub.Auth, "name": "x", "private": false, "lang": "en"}, nil)
	var hers MessageDevices
	if w.ask(ann, "GET", "/api/messages/devices", nil, &hers); len(hers.Items) != 0 {
		t.Errorf("ann keeps %+v", hers)
	}
}

// Whoever reads the store finds no address of a browser. One that does not
// open is of no use and goes.
func TestAddressLiesSealed(t *testing.T) {
	w := newWorld(t)
	id := w.browser(ann, false)
	var d device
	if err := w.store.DB.View(t.Context(), func(r *bolttable.ReadTx) (err error) {
		d, _, err = w.kept.devices.Get(r, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	sub := pushtest.Subscription(w.push)
	for _, secret := range []string{"/fcm/send/", sub.P256dh, sub.Auth} {
		if strings.Contains(string(raw), secret) || d.Host == "" {
			t.Errorf("the store holds %q in %s", secret, raw)
		}
	}
	w.Messages.cfg.Sealer = sealed.NewEphemeral()
	var tried MessageTried
	var left MessageDevices
	w.ask(ann, "POST", "/api/messages/devices/"+id+"/try", nil, &tried)
	if w.ask(ann, "GET", "/api/messages/devices", nil, &left); tried.Result != gone || len(left.Items) != 0 {
		t.Errorf("an address that does not open: %+v, left %+v", tried, left)
	}
}

func TestCopyHoldsNoBrowser(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.raise(fails(1))
	file := filepath.Join(t.TempDir(), "copy.db")
	if _, err := w.store.DB.CopyTo(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("fcm.googleapis.com")) || !bytes.Contains(raw, []byte("main_fails")) {
		t.Error("the copy holds a browser, or no message")
	}
}

func TestSignedOutBrowserShowsNothingMore(t *testing.T) {
	w := newWorld(t)
	left := func(person int64) int {
		var out MessageDevices
		w.ask(person, "GET", "/api/messages/devices", nil, &out)
		for _, d := range out.Items {
			if !d.SameSignIn {
				t.Errorf("a browser of the same sign-in: %+v", d)
			}
		}
		return len(out.Items)
	}
	w.browser(ann, false)
	w.browser(bob, false)
	w.told(w.Ended([]int64{ann, bob, 999})) // people whose rights changed keep theirs
	w.told(w.SignedOut(ann, 100))
	if left(ann) != 1 || left(bob) != 1 {
		t.Error("a browser went that should stay")
	}
	w.told(w.Ended([]int64{100}))
	w.told(w.SignedOut(bob, 0))
	if left(ann) != 0 || left(bob) != 0 {
		t.Error("a browser that was signed out stays")
	}
	// Told again, as after a crash, it hears the last words no longer than before.
	w.later(lastWords - time.Minute)
	w.told(w.SignedOut(bob, 0))
	w.later(time.Minute)
	w.raise(Message{Kind: "signed_in", Subject: "1", To: "/account", Person: bob})
	w.send(0)
	// What could not be saved is said, so that access tells it again.
	if err := w.store.DB.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.Ended([]int64{100}) == nil || w.SignedOut(bob, 0) == nil {
		t.Error("nobody hears that a browser may go on showing messages")
	}
}

func TestForgetTakesEverythingOfAPerson(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	w.raise(Message{Kind: "signed_in", Subject: "1", To: "/account", Person: ann})
	if err := w.store.DB.Update(t.Context(), func(tx *bolttable.Tx) error { return w.Forget(tx, ann) }); err != nil {
		t.Fatal(err)
	}
	var left MessageDevices
	if w.ask(ann, "GET", "/api/messages/devices", nil, &left); len(left.Items) != 0 || w.list(ann).Total != 0 {
		t.Errorf("left: %+v", left)
	}
}

func TestKeyStaysAndANewOneEndsTheDevices(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	was := w.Messages.push.out.PublicKey()
	w.open(w.kept)
	if now := w.Messages.push.out.PublicKey(); now != was {
		t.Error("the key changed over a restart")
	}
	w.cfg.Sealer = sealed.NewEphemeral() // a copy without its key file
	w.open(w.kept)
	var left MessageDevices
	if w.ask(ann, "GET", "/api/messages/devices", nil, &left); len(left.Items) != 0 || w.Messages.push.out.PublicKey() == was {
		t.Errorf("a new key, and yet %+v", left)
	}
}

func TestRunSendsByItself(t *testing.T) {
	w := newWorld(t)
	w.browser(ann, false)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- w.Run(ctx) }()
	w.raise(fails(1))
	w.later(wait)
	w.raise(fails(2)) // wakes it: the first is due now
	end := time.Now().Add(5 * time.Second)
	for len(w.push.Requests()) < 1 && time.Now().Before(end) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(w.push.Requests()); n != 1 {
		t.Errorf("%d arrived", n)
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
