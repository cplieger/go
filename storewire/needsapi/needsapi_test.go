package needsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/needsapi"
)

const hint = "AAAAAAAAAAAAAAAAAAAAAA"

// code is what can wait in this app.
type code string

func (code) Values() []string    { return []string{"disk_low", "key_refused", "review"} }
func (code) Open() bool          { return true }
func (code) Bytes() (lo, hi int) { return 1, 64 }

// app is an app that says what is wrong with it. Ada and Bob sign in, and a key is Ada's.
type app struct {
	wrong  []health.Condition
	silent []string // the codes that it cannot ask
	set    *sqlitestore.Set
	api    *httpwire.API
	needs  *needsapi.Needs[code]
	person string
	mu     sync.Mutex // a mute that is over tells from a timer
	told   []string
}

// heard is what the open pages were told since the last time.
func (a *app) heard() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := a.told
	a.told = nil
	return all
}

func (a *app) Admit(r *http.Request, _ string, access httpwire.Access, _ bool) httpwire.Admission {
	if r.Header.Get("Authorization") == "" {
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:"+a.person, hint, nil), "session")
	}
	p := httpwire.KeyPrincipal("k:1", nil)
	if access.Scope != "read" { // what this key may do
		return httpwire.Refuse(p, &httpwire.Error{Code: "auth_forbidden", Message: "no"}, "")
	}
	return httpwire.Admitted(r.Context(), p, "key")
}

func (*app) MayRead(_ context.Context, _ httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	return slices.Repeat([]bool{true}, len(reads)), nil
}

func (a *app) PersonOf(httpwire.Principal) string { return a.person }

func (*app) Codes(httpwire.Access) []errcode.Code { return []errcode.Code{"auth_forbidden"} }

func newApp(t *testing.T, edit ...func(*needsapi.Config)) *app {
	t.Helper()
	a := &app{person: "ada"}
	var err error
	a.set, err = sqlitestore.Create(t.Context(), sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{needsapi.Part()}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.set.Close(context.Background()) })
	both := []string{"session", "key"}
	c := needsapi.Config{
		Open: func() *sqlitestore.Set { return a.set }, File: "app", Changes: "needs",
		Conditions: func(context.Context) ([]health.Condition, []string, error) { return a.wrong, a.silent, nil },
		Caller:     func(context.Context) (person, name string) { return a.person, strings.ToUpper(a.person) },
		Read:       httpwire.Access{Class: httpwire.Scoped, Schemes: both, Scope: "read"}, Mute: httpwire.Access{Class: httpwire.Scoped, Schemes: both, Scope: "mute"},
		See: httpwire.Access{Class: httpwire.Session, Schemes: both[:1], PersonOnly: true},
	}
	for _, e := range edit {
		e(&c)
	}
	if a.needs, err = needsapi.New[code](c); err != nil {
		t.Fatal(err)
	}
	catalog, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Ask.", NoEffect: true, PreLookup: true}})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	adapter := a.needs.Adapter()
	var lists httpwire.Access
	if watch := adapter.Watch; watch != nil {
		lists = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
		adapter.Watch = func(moved func(string, ...string)) func() {
			return watch(func(kind string, persons ...string) {
				a.mu.Lock()
				a.told = append(a.told, strings.Join(append([]string{kind}, persons...), " "))
				a.mu.Unlock()
				moved(kind, persons...)
			})
		}
	}
	var mount []string
	for i := range adapter.Endpoints {
		mount = append(mount, adapter.Endpoints[i].Name)
	}
	var own []httpwire.Endpoint // the list of an app that has entries
	var bindings []httpwire.Binding
	if c.Entries != nil && c.Changes != "" {
		own = []httpwire.Endpoint{{
			Name: "needs.get", Method: http.MethodGet, Path: "/needs", Access: c.Read, Personal: true, Changes: []string{c.Changes},
			Summary: "List what waits", Description: "Lists what waits.", Response: reflect.TypeFor[needsapi.Muted](),
		}}
		bindings = []httpwire.Binding{httpwire.Bind("needs.get", func(context.Context, httpwire.NoParts) (needsapi.Muted, error) { return needsapi.Muted{}, nil })}
	}
	a.api, err = httpwire.New(&httpwire.Table{
		Prefix: "/api", Catalog: catalog, Lists: lists, Endpoints: own,
		Schemes:  []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}},
		Adapters: []httpwire.AdapterUse{{Adapter: adapter, Mount: mount}},
	}, bindings, httpwire.WithKeyRate(keys), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(a), httpwire.WithSealer(sealed.New([32]byte{1})),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return func() {}, nil }), httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:" + a.person }))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *app) call(t *testing.T, status int, method, path string, body any, header ...string) string {
	t.Helper()
	text := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		text = string(b)
	}
	ctx := httpserver.WithTestAuthorityCovering(t.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true})
	r := httptest.NewRequestWithContext(ctx, method, "/api/"+path, strings.NewReader(text))
	if method != http.MethodGet {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Wire-Version", "1.0")
		r.Header.Set("Account-Expect", `"`+hint+`"`)
	}
	for i := 0; i < len(header); i += 2 {
		if r.Header.Del(header[i]); header[i+1] != "" {
			r.Header.Set(header[i], header[i+1])
		}
	}
	rec := httptest.NewRecorder()
	a.api.ServeHTTP(rec, r)
	if rec.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, path, rec.Code, rec.Body, status)
	}
	return rec.Body.String()
}

func (a *app) list(t *testing.T, query string) (l needsapi.List[code]) {
	t.Helper()
	if err := json.Unmarshal([]byte(a.call(t, http.StatusOK, http.MethodGet, "needs"+query, nil)), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

// marked are the entries of a list as a page sends them back.
func (a *app) marked(t *testing.T, query string) (all []needsapi.Marked) {
	t.Helper()
	for _, r := range a.list(t, query).Items {
		all = append(all, needsapi.Marked{Code: needsapi.Code(r.Code), ID: r.ID, Mark: r.Mark})
	}
	return all
}

// names are the codes and ids of a list, in its order.
func (a *app) names(t *testing.T, query string) string {
	t.Helper()
	var all []string
	for _, r := range a.list(t, query).Items {
		all = append(all, strings.TrimSuffix(string(r.Code)+"/"+string(r.ID), "/"))
	}
	return strings.Join(all, " ")
}

func (a *app) mute(t *testing.T, until *time.Time, rows ...needsapi.Marked) (refused []needsapi.Which) {
	t.Helper()
	body := map[string]any{"needs": rows}
	if until != nil {
		body["until"] = until
	}
	var m needsapi.Muted
	if err := json.Unmarshal([]byte(a.call(t, http.StatusOK, http.MethodPost, "needs/mute", body)), &m); err != nil || m.Refused == nil {
		t.Fatalf("needs.mute = %+v, %v", m, err)
	}
	return m.Refused
}

var monday = time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)

func condition(code, id string, level health.Level, since time.Time) health.Condition {
	return health.Condition{Code: code, ID: id, Level: level, Since: since}
}

func TestList_order(t *testing.T) {
	a := newApp(t)
	if l := a.list(t, ""); l.Items == nil || l.Total != 0 || time.Since(l.At) > time.Minute {
		t.Errorf("an app with nothing wrong answers %+v", l)
	}
	refused := condition("key_refused", "sonarr", health.LevelProblem, monday)
	refused.Facts.SetText("name", "Sonarr")
	a.wrong = []health.Condition{
		condition("disk_low", "", health.LevelWarning, monday), condition("key_refused", "radarr", health.LevelProblem, monday.Add(time.Hour)), refused,
	}
	if got, want := a.names(t, ""), "key_refused/sonarr key_refused/radarr disk_low"; got != want {
		t.Errorf("the list = %s, want %s", got, want)
	}
	first := a.list(t, "?limit=1&counts=true")
	if name, _ := first.Items[0].Facts.Text("name"); name != "Sonarr" || first.Items[0].Level != needsapi.Broken || !first.Items[0].Since.Equal(monday) {
		t.Errorf("the first = %+v", first.Items[0])
	}
	want := map[string]map[string]httpwire.Tally{"level": {"broken": 2, "stale": 1}, "code": {"key_refused": 2, "disk_low": 1}, "new": {"true": 3}}
	if !reflect.DeepEqual(first.Counts, want) {
		t.Errorf("the counts = %v, want %v", first.Counts, want)
	}
	second := a.list(t, "?limit=1&cursor="+url.QueryEscape(first.NextCursor))
	third := a.list(t, "?limit=1&cursor="+url.QueryEscape(second.NextCursor))
	back := a.list(t, "?limit=1&cursor="+url.QueryEscape(third.PrevCursor))
	if second.Items[0].ID != "radarr" || third.Items[0].Code != "disk_low" || third.NextCursor != "" || back.Items[0].ID != "radarr" {
		t.Errorf("page by page: %v, %v, and back %v", second.Items, third.Items, back.Items)
	}
	for query, want := range map[string]string{"?level=stale": "disk_low", "?code=key_refused&level=stale": "", "?code=key_refused": "key_refused/sonarr key_refused/radarr"} {
		if got := a.names(t, query); got != want {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}
}

func TestMute_untilSomethingNew(t *testing.T) {
	a := newApp(t)
	a.wrong = []health.Condition{condition("key_refused", "sonarr", health.LevelProblem, monday), condition("disk_low", "", health.LevelWarning, monday)}
	seen := a.marked(t, "")
	if n := a.mute(t, nil, seen...); len(n) != 0 || a.names(t, "") != "" {
		t.Fatalf("%v refused, still there: %s", n, a.names(t, ""))
	}
	a.person = "bob"
	muted := a.list(t, "?muted=true").Items
	if len(muted) != 2 || muted[0].MutedBy != "ADA" || muted[0].MutedAt == nil || muted[0].MutedUntil != nil {
		t.Errorf("for somebody else: %+v, want both muted by ADA", muted)
	}
	a.wrong[0].Since = monday.Add(time.Hour)
	if got := a.names(t, ""); got != "key_refused/sonarr" {
		t.Errorf("when it is refused anew: %s", got)
	}
	// Bob has not seen that it is another one.
	want := []needsapi.Which{{Code: "key_refused", ID: "sonarr"}, {Code: "gone"}}
	if n := a.mute(t, nil, seen[0], needsapi.Marked{Code: "gone", Mark: "1"}); !slices.Equal(n, want) || a.names(t, "") != "key_refused/sonarr" {
		t.Errorf("refused = %v, want the one with an old mark and the one that is gone", n)
	}
	// Bob sends what Ada has muted already.
	a.wrong[1].Level = health.LevelWarning
	a.mute(t, nil, needsapi.Marked{Code: needsapi.Code(muted[1].Code), ID: muted[1].ID, Mark: muted[1].Mark})
	if again := a.list(t, "?muted=true").Items; len(again) != 1 || again[0].MutedBy != "ADA" {
		t.Errorf("after the same mute once more: %+v, want it muted by ADA", again)
	}
	a.wrong[1].Level = health.LevelProblem
	if got := a.names(t, ""); got != "disk_low key_refused/sonarr" {
		t.Errorf("when the warning has become a problem: %s", got)
	}
	a.wrong[1].Level = health.LevelWarning
	a.call(t, http.StatusNoContent, http.MethodPost, "needs/unmute", map[string]any{"needs": []needsapi.Which{{Code: "disk_low"}, {Code: "never_muted"}}})
	if got := a.names(t, ""); got != "key_refused/sonarr disk_low" {
		t.Errorf("after the end of the mute: %s", got)
	}
	if got, want := a.heard(), []string{"needs", "needs", "needs"}; !slices.Equal(got, want) {
		t.Errorf("the open pages heard %q, want %q: a refused mute changes nothing", got, want)
	}
	a.needs.Changed()
	if got := a.heard(); len(got) != 1 {
		t.Errorf("the open pages heard %q after Changed()", got)
	}
}

func TestMute_untilATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t)
		a.wrong = []health.Condition{condition("disk_low", "", health.LevelWarning, time.Now())}
		friday := time.Now().Add(72 * time.Hour)
		a.mute(t, &friday, a.marked(t, "")...)
		if m := a.list(t, "?muted=true").Items; len(m) != 1 || !m[0].MutedUntil.Equal(friday) {
			t.Errorf("muted = %+v, want until %v", m, friday)
		}
		time.Sleep(time.Hour)
		a.person = "bob" // looks, and cannot see it
		a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": a.list(t, "").At})
		a.heard()
		time.Sleep(71 * time.Hour)
		synctest.Wait()
		if got, want := a.heard(), []string{"needs"}; !slices.Equal(got, want) {
			t.Errorf("on Friday the open pages heard %q, want %q", got, want)
		}
		if got := a.names(t, "?new=true"); got != "disk_low" {
			t.Errorf("on Friday: %q, want it, and new for Bob", got)
		}
		row := a.list(t, "").Items[0]
		body := map[string]any{"until": friday, "needs": []needsapi.Marked{{Code: needsapi.Code(row.Code), Mark: row.Mark}}}
		if got := a.call(t, http.StatusBadRequest, http.MethodPost, "needs/mute", body); !strings.Contains(got, `"until"`) {
			t.Errorf("a mute that is over already = %s", got)
		}
	})
}

// A site that is away for a day brings nothing back, and one that is gone leaves nothing.
func TestMute_ofAnEntryThatIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t)
		began := time.Now()
		waits := condition("disk_low", "", health.LevelWarning, began)
		other := func(i int) health.Condition {
			return condition("other", fmt.Sprint(i), health.LevelWarning, began)
		}
		a.wrong = []health.Condition{waits}
		a.mute(t, nil, a.marked(t, "")...)
		for i, tt := range []struct {
			away time.Duration
			want string
		}{{24 * time.Hour, ""}, {29 * 24 * time.Hour, ""}, {31 * 24 * time.Hour, "disk_low"}} {
			// It is there, and nobody mutes anything.
			a.wrong = []health.Condition{waits}
			a.names(t, "")
			time.Sleep(60 * 24 * time.Hour)
			for j, wait := range []time.Duration{0, tt.away} {
				a.wrong = []health.Condition{other(10*i + j)}
				time.Sleep(wait)
				a.mute(t, nil, a.marked(t, "?code=other")...) // whoever mutes clears away
			}
			a.wrong = []health.Condition{waits}
			if got := a.names(t, ""); got != tt.want {
				t.Errorf("after %v away: %q, want %q", tt.away, got, tt.want)
			}
		}
	})
}

func TestSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t)
		a.wrong = []health.Condition{condition("disk_low", "", health.LevelWarning, time.Now())}
		time.Sleep(time.Minute)
		l := a.list(t, "")
		if !l.Items[0].New {
			t.Error("the first look finds nothing new")
		}
		time.Sleep(time.Minute)
		a.wrong = append(a.wrong, condition("key_refused", "", health.LevelProblem, time.Now())) // while Ada reads
		time.Sleep(time.Minute)
		a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": l.At})
		if got := a.names(t, "?new=true"); got != "key_refused" {
			t.Errorf("new for Ada = %q, want what came up while she read", got)
		}
		if got, want := a.heard(), []string{"needs ada"}; !slices.Equal(got, want) {
			t.Errorf("the open pages heard %q, want %q", got, want)
		}
		a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": time.Now().Add(time.Hour)})
		a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": l.At})
		if got := a.names(t, "?new=true"); got != "" {
			t.Errorf("new for Ada = %q, want none: the time never goes back", got)
		}
		time.Sleep(time.Minute)
		a.wrong = append(a.wrong, condition("late", "", health.LevelProblem, time.Now()))
		if got := a.names(t, "?new=true"); got != "late" {
			t.Errorf("new for Ada = %q, want what came up after a look that said it was in an hour", got)
		}
		a.person = "bob"
		if got := a.names(t, "?new=true"); got != "key_refused late disk_low" && got != "late key_refused disk_low" {
			t.Errorf("new for Bob = %q, want all", got)
		}
	})
}

func TestSeen_aClockThatWasAhead(t *testing.T) {
	a := newApp(t)
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert into needs_seen values('ada', ?)", time.Now().AddDate(1, 0, 0).UnixMilli())
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": a.list(t, "").At})
	time.Sleep(2 * time.Millisecond)
	a.wrong = []health.Condition{condition("disk_low", "", health.LevelWarning, time.Now())}
	if got := a.names(t, "?new=true"); got != "disk_low" {
		t.Errorf("new = %q, want what has come up", got)
	}
}

func TestMute_anotherRight(t *testing.T) {
	a := newApp(t)
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	for _, call := range []string{"needs/mute", "needs/unmute"} {
		a.call(t, http.StatusForbidden, http.MethodPost, call, map[string]any{"needs": []needsapi.Marked{{Code: "disk_low"}}}, key...)
	}
}

// Somebody knows that the disk is nearly full. What the app does after that is no news.
func TestConditions_firstSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var config needsapi.Config
		a := newApp(t, func(c *needsapi.Config) { config = *c })
		defer func() { _ = a.set.Close(context.Background()) }()
		found := func() []health.Condition {
			return []health.Condition{condition("disk_low", "", health.LevelWarning, time.Now().UTC().Truncate(time.Second))}
		}
		look := func(n *needsapi.Needs[code]) (since time.Time, muted bool) {
			t.Helper()
			all, _, err := n.Conditions(t.Context())
			if err != nil || len(all) != 1 {
				t.Fatalf("Conditions() = %v, %v, want the one", all, err)
			}
			told, err := n.Judge(t.Context(), "ada", []needsapi.Entry{needsapi.OfCondition(&all[0])})
			if err != nil {
				t.Fatal(err)
			}
			return all[0].Since, told[0].MutedAt != nil
		}
		none := func(n *needsapi.Needs[code]) {
			t.Helper()
			a.wrong = nil
			if all, _, err := n.Conditions(t.Context()); err != nil || len(all) != 0 {
				t.Fatalf("Conditions() = %v, %v, want none", all, err)
			}
		}
		again := func() *needsapi.Needs[code] {
			t.Helper()
			n, err := needsapi.New[code](config)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		same := func(when string, n *needsapi.Needs[code], first time.Time) {
			t.Helper()
			if since, muted := look(n); !since.Equal(first) || !muted {
				t.Errorf("%s: since %v and muted %t, want since %v and still muted", when, since, muted, first)
			}
		}

		a.wrong = found()
		first := a.wrong[0].Since
		if n := a.mute(t, nil, a.marked(t, "")...); len(n) != 0 {
			t.Fatalf("%v refused", n)
		}
		time.Sleep(48 * time.Hour)
		same("two days later", a.needs, first)

		a.wrong = found() // an update has started the app anew
		same("after a restart", again(), first)

		time.Sleep(time.Hour)
		n := again()
		none(n) // it has not looked at the disk yet
		time.Sleep(5 * time.Minute)
		a.wrong = found()
		same("found some minutes after a restart", n, first)

		time.Sleep(time.Hour)
		a.silent = []string{"disk_low"}
		none(n)
		a.silent = nil
		a.wrong = found()
		same("after a look that could not ask", n, first)

		time.Sleep(time.Hour)
		none(n)
		time.Sleep(time.Hour)
		a.wrong = found()
		second := a.wrong[0].Since
		if since, muted := look(n); !since.Equal(second) || muted {
			t.Errorf("after it was over: since %v and muted %t, want since %v and not muted", since, muted, second)
		}
		time.Sleep(time.Hour)
		a.wrong = found() // it was over in between, and nobody has looked
		if since, _ := look(n); !since.Equal(a.wrong[0].Since) {
			t.Errorf("begun anew by its own word: since %v, want %v", since, a.wrong[0].Since)
		}
	})
}

func TestSeen_noKey(t *testing.T) {
	a := newApp(t)
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	a.call(t, http.StatusForbidden, http.MethodPost, "needs/seen", map[string]any{"at": monday}, key...)
	a.call(t, http.StatusOK, http.MethodGet, "needs", nil, key...)
	a.person = ""
	a.call(t, http.StatusInternalServerError, http.MethodPost, "needs/seen", map[string]any{"at": monday})
}

// An app with a list of its own serves that, and asks what is muted and new.
func TestJudge_aListOfItsOwn(t *testing.T) {
	entries := []needsapi.Entry{
		{Code: "review_requested", ID: "acme/app#17", Level: needsapi.Decide, Up: monday},
		{Code: "review_requested", ID: "acme/app#18", Level: needsapi.Decide, Up: monday, Mark: "c1"},
	}
	var a *app
	a = newApp(t, func(c *needsapi.Config) {
		c.Changes = ""
		c.Entries = func(ctx context.Context, tx *sqlitestore.Tx) ([]needsapi.Entry, error) {
			db, err := a.set.DB("app")
			if err == nil && !errors.Is(db.Save(ctx, func(context.Context, *sqlitestore.Tx) error { return nil }), sqlitestore.ErrNested) || tx == nil {
				t.Error("Entries does not run in the save of the mute")
			}
			return entries, err
		}
	})
	for _, ep := range a.needs.Adapter().Endpoints {
		if ep.Name == "needs.list" {
			t.Error("the package serves needs.list, too")
		}
	}
	judge := func() (all []string) {
		t.Helper()
		told, err := a.needs.Judge(t.Context(), a.person, entries)
		if err != nil || len(told) != len(entries) {
			t.Fatal(told, err)
		}
		for _, n := range told {
			all = append(all, fmt.Sprintf("%s muted=%t new=%t", n.ID, n.MutedAt != nil, n.New))
		}
		return all
	}
	row := func(i int) needsapi.Marked {
		e := &entries[i]
		return needsapi.Marked{Code: needsapi.Code(e.Code), ID: needsapi.ID(e.ID), Mark: needsapi.Mark(e.Mark)}
	}
	if n := a.mute(t, nil, row(0), row(1)); len(n) != 0 {
		t.Errorf("%v refused", n)
	}
	a.wrong = []health.Condition{condition("disk_low", "", health.LevelProblem, monday)}
	e := needsapi.OfCondition(&a.wrong[0])
	if n := a.mute(t, nil, needsapi.Marked{Code: needsapi.Code(e.Code), ID: needsapi.ID(e.ID), Mark: needsapi.Mark(e.Mark)}); len(n) != 0 {
		t.Errorf("%v refused of a condition in the app's own list", n)
	}
	entries[1].Mark = "c2"
	if got, want := judge(), []string{"acme/app#17 muted=true new=true", "acme/app#18 muted=false new=true"}; !slices.Equal(got, want) {
		t.Errorf("Judge() = %q, want %q", got, want)
	}
	db, err := a.set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the app's save fails")
	for _, want := range []error{refused, nil} {
		err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			return errors.Join(needsapi.Forget(ctx, tx, "review_requested", "acme/app#17", "never"), want)
		})
		if !errors.Is(err, want) {
			t.Fatal(err)
		}
		if muted := strings.Contains(judge()[0], "muted=true"); muted != (want != nil) {
			t.Errorf("after Forget in a save that ends with %v: muted = %t", want, muted)
		}
	}
}

// Ada is asked for a review. Bob knows its number and its newest commit.
func TestMute_ofOnePersonAlone(t *testing.T) {
	hers := needsapi.Entry{Code: "review", ID: "7", Mark: "c1", Level: needsapi.Decide, Up: monday, Person: "ada"}
	everybodys := needsapi.Entry{Code: "issue", ID: "1", Mark: "c1", Level: needsapi.Decide, Up: monday}
	entries := []needsapi.Entry{hers, everybodys}
	a := newApp(t, func(c *needsapi.Config) {
		c.Entries = func(context.Context, *sqlitestore.Tx) ([]needsapi.Entry, error) { return entries, nil }
	})
	row := needsapi.Marked{Code: "review", ID: "7", Mark: "c1"}
	mutedBy := func(e needsapi.Entry) string {
		t.Helper()
		told, err := a.needs.Judge(t.Context(), e.Person, []needsapi.Entry{e})
		if err != nil {
			t.Fatal(err)
		}
		return told[0].MutedBy
	}
	unmute := func(person string) {
		t.Helper()
		a.person = person
		a.call(t, http.StatusNoContent, http.MethodPost, "needs/unmute", map[string]any{"needs": []needsapi.Which{{Code: "review", ID: "7"}}})
	}

	a.person = "bob"
	if n := a.mute(t, nil, row); len(n) != 1 || mutedBy(hers) != "" {
		t.Errorf("Bob mutes Ada's entry: %v refused, want it, and muted by %q", n, mutedBy(hers))
	}
	if said := a.heard(); len(said) != 0 {
		t.Errorf("a mute that is refused tells %q", said)
	}
	a.person = "ada"
	if n := a.mute(t, nil, row); len(n) != 0 || mutedBy(hers) != "ADA" {
		t.Errorf("Ada mutes her entry: %v refused, and muted by %q", n, mutedBy(hers))
	}
	if said := a.heard(); !slices.Equal(said, []string{"needs ada"}) {
		t.Errorf("a mute of what is hers alone tells %q, want her pages alone", said)
	}
	if n := a.mute(t, nil, row, needsapi.Marked{Code: "issue", ID: "1", Mark: "c1"}); len(n) != 0 {
		t.Errorf("%v refused", n)
	}
	if said := a.heard(); !slices.Equal(said, []string{"needs"}) {
		t.Errorf("a mute with one of everybody's tells %q, want all pages", said)
	}
	unmute("bob")
	if said := a.heard(); !slices.Equal(said, []string{"needs bob"}) {
		t.Errorf("Bob's end of Ada's mute tells %q", said)
	}
	a.call(t, http.StatusNoContent, http.MethodPost, "needs/unmute", map[string]any{"needs": []needsapi.Which{{Code: "issue", ID: "1"}}})
	if said := a.heard(); !slices.Equal(said, []string{"needs"}) {
		t.Errorf("the end of a mute of everybody's tells %q, want all pages", said)
	}
	a.needs.Changed("ada")
	if said := a.heard(); !slices.Equal(said, []string{"needs ada"}) {
		t.Errorf("an entry of hers alone has come up, and that tells %q", said)
	}
	if by := mutedBy(hers); by != "ADA" {
		t.Errorf("after Bob ends the mute it is muted by %q, want ADA", by)
	}
	entries = nil // away for a while
	unmute("bob")
	entries = []needsapi.Entry{hers}
	if by := mutedBy(hers); by != "ADA" {
		t.Errorf("after Bob ends the mute of one that is away it is muted by %q, want ADA", by)
	}
	his := hers
	his.Person = "bob"
	if by := mutedBy(his); by != "" {
		t.Errorf("the review is Bob's now and muted by %q, want nobody", by)
	}
	unmute("ada")
	if by := mutedBy(hers); by != "" {
		t.Errorf("after Ada ends the mute it is muted by %q", by)
	}
}

// The settings leave a repository out, and the app no longer reads what waits there. Its mute
// is still there when the repository comes back a year later.
func TestMutedEntries_handedBackStayMuted(t *testing.T) {
	entry := needsapi.Entry{Code: "review", ID: "7", Mark: "c1", Level: needsapi.Decide, Up: monday, Person: "ada"}
	short := needsapi.Entry{Code: "review", ID: "8", Mark: "c1", Up: monday}
	left := false
	a := newApp(t, func(c *needsapi.Config) {
		c.Entries = func(ctx context.Context, tx *sqlitestore.Tx) ([]needsapi.Entry, error) {
			if left {
				return needsapi.MutedEntries(ctx, tx)
			}
			return []needsapi.Entry{entry, short}, nil
		}
	})
	if n := a.mute(t, nil, needsapi.Marked{Code: "review", ID: "7", Mark: "c1"}); len(n) != 0 {
		t.Fatalf("%v refused", n)
	}
	soon := time.Now().Add(time.Hour)
	if n := a.mute(t, &soon, needsapi.Marked{Code: "review", ID: "8", Mark: "c1"}); len(n) != 0 {
		t.Fatalf("%v refused", n)
	}
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update needs_mutes set until_at = 1 where id = '8'") // its time is over
		return err
	})
	left = true
	var muted []needsapi.Entry
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		muted, err = needsapi.MutedEntries(ctx, tx)
		return err
	})
	if want := []needsapi.Entry{{Code: "review", ID: "7", Mark: "c1", Person: "ada"}, {Code: "review", ID: "8", Mark: "c1"}}; !slices.Equal(muted, want) {
		t.Errorf("muted are %+v, want %+v", muted, want)
	}
	for range 2 { // any mute looks through all of them, and the second one a year later
		a.mute(t, nil, needsapi.Marked{Code: "gone", ID: "1"})
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update needs_mutes set gone_at = gone_at - 31622400000")
			return err
		})
	}
	told, err := a.needs.Judge(t.Context(), "ada", []needsapi.Entry{entry})
	if err != nil || told[0].MutedBy != "ADA" {
		t.Errorf("after a year it is muted by %+v, %v, want ADA", told, err)
	}
}

// The review waits for everybody now, and the app hands back Ada's old mute of it as well.
func TestMute_aMuteThatIsHandedBackIsNoNews(t *testing.T) {
	now := needsapi.Entry{Code: "review", ID: "7", Mark: "c1", Person: "ada", Up: monday}
	a := newApp(t, func(c *needsapi.Config) {
		c.Entries = func(ctx context.Context, tx *sqlitestore.Tx) ([]needsapi.Entry, error) {
			muted, err := needsapi.MutedEntries(ctx, tx)
			return append([]needsapi.Entry{now}, muted...), err
		}
	})
	row := needsapi.Marked{Code: "review", ID: "7", Mark: "c1"}
	if n := a.mute(t, nil, row); len(n) != 0 {
		t.Fatalf("%v refused", n)
	}
	now.Person, a.person = "", "bob"
	if n := a.mute(t, nil, row); len(n) != 0 {
		t.Errorf("Bob cannot mute what waits for everybody: %v refused", n)
	}
}

func TestForgetPersons(t *testing.T) {
	adas, bobs, all := needsapi.Entry{Code: "review", ID: "7@ada", Up: monday, Person: "ada"}, needsapi.Entry{Code: "review", ID: "7@bob", Up: monday, Person: "bob"}, needsapi.Entry{Code: "issue", ID: "1", Up: monday}
	a := newApp(t, func(c *needsapi.Config) {
		c.Entries = func(context.Context, *sqlitestore.Tx) ([]needsapi.Entry, error) {
			return []needsapi.Entry{adas, bobs, all}, nil
		}
	})
	for _, person := range []string{"ada", "bob"} {
		a.person = person
		a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": time.Now()})
		if n := a.mute(t, nil, needsapi.Marked{Code: "review", ID: needsapi.ID("7@" + person)}); len(n) != 0 {
			t.Fatalf("%v refused", n)
		}
	}
	a.person = "ada"
	if n := a.mute(t, nil, needsapi.Marked{Code: "issue", ID: "1"}); len(n) != 0 {
		t.Fatalf("%v refused", n)
	}
	a.person = "eve" // has only looked
	a.call(t, http.StatusNoContent, http.MethodPost, "needs/seen", map[string]any{"at": time.Now()})
	persons := func(want ...string) {
		t.Helper()
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
			got, err := needsapi.Persons(ctx, tx)
			if !slices.Equal(got, want) {
				t.Errorf("something is kept of %q, want %q", got, want)
			}
			return err
		})
	}
	persons("ada", "bob", "eve")
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		return needsapi.ForgetPersons(ctx, tx, "nobody", "", "ada", "eve")
	})
	persons("bob")
	told, err := a.needs.Judge(t.Context(), "ada", []needsapi.Entry{adas, bobs, all})
	if err != nil {
		t.Fatal(err)
	}
	if told[0].MutedBy != "" || told[1].MutedBy != "BOB" || told[2].MutedBy != "ADA" || !told[0].New {
		t.Errorf("after Ada's account is gone: %+v, want Ada's unmuted and new, Bob's and everybody's as they were", told)
	}
	if told, err = a.needs.Judge(t.Context(), "bob", []needsapi.Entry{bobs}); err != nil || told[0].New {
		t.Errorf("what Bob has seen is new to him again: %+v, %v", told, err)
	}
}

func (a *app) inSave(t *testing.T, do func(context.Context, *sqlitestore.Tx) error) {
	t.Helper()
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), do)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The document reads the codes from the type of the answer.
func TestTheListNamesTheCodesOfTheApp(t *testing.T) {
	all := newApp(t).needs.Adapter().Endpoints
	i := slices.IndexFunc(all, func(e httpwire.Endpoint) bool { return e.Name == "needs.list" })
	items, _ := all[i].Response.FieldByName("Items")
	if of, _ := items.Type.Elem().FieldByName("Code"); of.Type != reflect.TypeFor[code]() {
		t.Errorf("an entry has a code of the type %v, want the app's own", of.Type)
	}
}

// short is a type of an app whose codes a page from before could not read.
type short string

func (short) Values() []string    { return []string{"disk_low"} }
func (short) Open() bool          { return true }
func (short) Bytes() (lo, hi int) { return 1, 8 }

func TestNew_refuses(t *testing.T) {
	if _, err := needsapi.New[code](needsapi.Config{}); err == nil {
		t.Error("New() takes a Config with nothing in it")
	}
	c := needsapi.Config{
		File: "app", Open: func() *sqlitestore.Set { return nil }, Caller: func(context.Context) (person, name string) { return "", "" },
		Conditions: func(context.Context) ([]health.Condition, []string, error) { return nil, nil, nil }, See: httpwire.Access{Class: httpwire.Session},
	}
	if _, err := needsapi.New[code](c); err == nil {
		t.Error("New() lets a key say what its person has seen")
	}
	c.See.PersonOnly = true
	if _, err := needsapi.New[code](c); err != nil {
		t.Error(err)
	}
	if _, err := needsapi.New[short](c); err == nil {
		t.Error("New() takes a type that a new code of 9 bytes would not fit")
	}
}
