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

// app is an app that says what is wrong with it. Ada and Bob sign in, and a key is Ada's.
type app struct {
	wrong  []health.Condition
	set    *sqlitestore.Set
	api    *httpwire.API
	needs  *needsapi.Needs
	person string
	heard  []string
}

func (a *app) Admit(r *http.Request, _ string, access httpwire.Access, _ bool) httpwire.Admission {
	if r.Header.Get("Authorization") == "" {
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:"+a.person, hint, nil), "session")
	}
	p := httpwire.KeyPrincipal("k:1", nil)
	if access.PersonOnly {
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
		Conditions: func(context.Context) ([]health.Condition, error) { return a.wrong, nil },
		Caller:     func(context.Context) (person, name string) { return a.person, strings.ToUpper(a.person) },
		Read:       httpwire.Access{Class: httpwire.Scoped, Schemes: both, Scope: "read"}, Mute: httpwire.Access{Class: httpwire.Scoped, Schemes: both, Scope: "mute"},
	}
	for _, e := range edit {
		e(&c)
	}
	if a.needs, err = needsapi.New(c); err != nil {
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
				a.heard = append(a.heard, strings.Join(append([]string{kind}, persons...), " "))
				moved(kind, persons...)
			})
		}
	}
	var mount []string
	for i := range adapter.Endpoints {
		mount = append(mount, adapter.Endpoints[i].Name)
	}
	a.api, err = httpwire.New(&httpwire.Table{
		Prefix: "/api", Catalog: catalog, Lists: lists,
		Schemes:  []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}},
		Adapters: []httpwire.AdapterUse{{Adapter: adapter, Mount: mount}},
	}, nil, httpwire.WithKeyRate(keys), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(a), httpwire.WithSealer(sealed.New([32]byte{1})),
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

func (a *app) list(t *testing.T, query string) (l needsapi.List) {
	t.Helper()
	if err := json.Unmarshal([]byte(a.call(t, http.StatusOK, http.MethodGet, "needs"+query, nil)), &l); err != nil {
		t.Fatal(err)
	}
	return l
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

func (a *app) mute(t *testing.T, until *time.Time, rows ...needsapi.Row) (refused int) {
	t.Helper()
	var all []needsapi.Marked
	for _, r := range rows {
		all = append(all, needsapi.Marked{Code: r.Code, ID: r.ID, Mark: r.Mark})
	}
	body := map[string]any{"needs": all}
	if until != nil {
		body["until"] = until
	}
	var m needsapi.Muted
	if err := json.Unmarshal([]byte(a.call(t, http.StatusOK, http.MethodPost, "needs/mute", body)), &m); err != nil || m.Refused == nil {
		t.Fatalf("needs.mute = %+v, %v", m, err)
	}
	return len(m.Refused)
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
	seen := a.list(t, "").Items
	if n := a.mute(t, nil, seen...); n != 0 || a.names(t, "") != "" {
		t.Fatalf("%d refused, still there: %s", n, a.names(t, ""))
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
	if n := a.mute(t, nil, seen[0], needsapi.Row{Code: "gone", Mark: "1"}); n != 2 || a.names(t, "") != "key_refused/sonarr" {
		t.Errorf("%d refused of an old mark and one that is gone, want 2", n)
	}
	a.call(t, http.StatusNoContent, http.MethodPost, "needs/unmute", map[string]any{"needs": []needsapi.Which{{Code: "disk_low"}, {Code: "never_muted"}}})
	if got := a.names(t, ""); got != "key_refused/sonarr disk_low" {
		t.Errorf("after the end of the mute: %s", got)
	}
	if want := []string{"needs", "needs"}; !slices.Equal(a.heard, want) {
		t.Errorf("the open pages heard %q, want %q: a refused mute changes nothing", a.heard, want)
	}
	if a.needs.Changed(); len(a.heard) != 3 {
		t.Errorf("the open pages heard %q after Changed()", a.heard)
	}
}

func TestMute_untilATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t)
		a.wrong = []health.Condition{condition("disk_low", "", health.LevelWarning, time.Now())}
		friday := time.Now().Add(72 * time.Hour)
		a.mute(t, &friday, a.list(t, "").Items...)
		if m := a.list(t, "?muted=true").Items; len(m) != 1 || !m[0].MutedUntil.Equal(friday) {
			t.Errorf("muted = %+v, want until %v", m, friday)
		}
		time.Sleep(72 * time.Hour)
		if got := a.names(t, ""); got != "disk_low" {
			t.Errorf("on Friday: %q", got)
		}
		row := a.list(t, "").Items[0]
		body := map[string]any{"until": friday, "needs": []needsapi.Marked{{Code: row.Code, Mark: row.Mark}}}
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
		a.mute(t, nil, a.list(t, "").Items...)
		for i, tt := range []struct {
			away time.Duration
			want string
		}{{24 * time.Hour, ""}, {29 * 24 * time.Hour, ""}, {31 * 24 * time.Hour, "disk_low"}} {
			time.Sleep(60 * 24 * time.Hour) // it is there, and nobody mutes anything
			for j, wait := range []time.Duration{0, 0, tt.away} {
				a.wrong = []health.Condition{other(10*i + j)}
				if j == 0 {
					a.wrong = append(a.wrong, waits)
				}
				time.Sleep(wait)
				a.mute(t, nil, a.list(t, "?code=other").Items...) // whoever mutes clears away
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
		if want := []string{"needs ada"}; !slices.Equal(a.heard, want) {
			t.Errorf("the open pages heard %q, want %q", a.heard, want)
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
	a := newApp(t, func(c *needsapi.Config) {
		c.Changes = ""
		c.Entries = func(context.Context, *sqlitestore.Tx) ([]needsapi.Entry, error) { return entries, nil }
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
	row := func(i int) needsapi.Row {
		e := &entries[i]
		return needsapi.Row{Code: needsapi.Code(e.Code), ID: needsapi.ID(e.ID), Mark: needsapi.Mark(e.Mark)}
	}
	if n := a.mute(t, nil, row(0), row(1)); n != 0 {
		t.Errorf("%d refused", n)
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

func TestNew_refuses(t *testing.T) {
	if _, err := needsapi.New(needsapi.Config{}); err == nil {
		t.Error("New() takes a Config with nothing in it")
	}
}
