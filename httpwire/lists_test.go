package httpwire_test

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// listGuard is the fixture's guard, whose answer to MayRead a test changes.
type listGuard struct {
	fixtureGuard
	err   error
	never string // the scope nobody holds
	asked int
	mu    sync.Mutex
}

func (g *listGuard) set(never string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.never, g.err = never, err
}

func (g *listGuard) MayRead(_ context.Context, _ httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked++
	yes := make([]bool, len(reads))
	for i, r := range reads {
		yes[i] = r.Scope == "" || r.Scope != g.never
	}
	return yes, g.err
}

// listsCase is a table with a list for everybody (tasks), one that needs a scope
// (plans), one that is one person's (inbox) and one that anybody may read
// (news).
type listsCase struct {
	guard *listGuard
	api   *httpwire.API
	log   *logSink
}

func newLists(t *testing.T, edit func(*httpwire.Table), opts ...httpwire.Option) *listsCase {
	t.Helper()
	c := &listsCase{guard: &listGuard{}, log: &logSink{}}
	read := func(kind string, a httpwire.Access, personal bool) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: kind + ".get", Method: http.MethodGet, Path: "/" + kind, Summary: "Read " + kind, Description: "Reads " + kind + ".",
			Response: reflect.TypeFor[job](), Access: a, Changes: []string{kind}, Personal: personal,
		}
	}
	scoped := session
	scoped.Scope = "plan"
	tb := &httpwire.Table{
		Prefix: "/api", Catalog: fixtureCatalog(t), Lists: session,
		Schemes:   []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		Endpoints: []httpwire.Endpoint{read("tasks", session, false), read("plans", scoped, false), read("inbox", session, true), read("news", public, false)},
	}
	if edit != nil {
		edit(tb)
	}
	var bs []httpwire.Binding
	for _, ep := range tb.Endpoints {
		bs = append(bs, httpwire.Bind(ep.Name, func(context.Context, httpwire.NoParts) (job, error) { return job{}, nil }))
	}
	api, err := httpwire.New(described(tb), bs, append([]httpwire.Option{
		httpwire.WithSchema([]byte("{}")), httpwire.WithGuard(c.guard), httpwire.WithLogger(slog.New(c.log)),
		httpwire.WithCursorOwner(func(p httpwire.Principal) string { return cmp.Or(p.Credential(), "nobody") }),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
	}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.api = api
	return c
}

// line is one open stream: the words it was told.
type line struct {
	header http.Header
	end    context.CancelFunc
	over   chan struct{}
	broken error           // what a write answers from now on
	limit  time.Time       // of the next write
	limits []time.Duration // what each word had
	words  []map[string]string
	status int
	mu     sync.Mutex
}

func (l *line) Header() http.Header    { return l.header }
func (l *line) WriteHeader(status int) { l.status = status }
func (*line) Flush()                   {}

func (l *line) SetWriteDeadline(at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = at
	return nil
}

var oneWord = regexp.MustCompile(`^event: lists\ndata: (\{"at":\{.*\}\})\n\n$`)

func (l *line) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.broken != nil {
		return 0, l.broken
	}
	m := oneWord.FindSubmatch(b)
	var word struct{ At map[string]string }
	if m == nil || json.Unmarshal(m[1], &word) != nil {
		word.At = map[string]string{"no word": string(b)}
	}
	l.words, l.limits = append(l.words, word.At), append(l.limits, time.Until(l.limit))
	return len(b), nil
}

// told are the words since the last call, once every goroutine waits.
func (l *line) told() []map[string]string {
	synctest.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.words
	l.words = nil
	return w
}

func (l *line) ended() bool {
	synctest.Wait()
	select {
	case <-l.over:
		return true
	default:
		return false
	}
}

// open opens a line for the credential who, inside a synctest bubble.
func (c *listsCase) open(t *testing.T, who string, kinds ...string) *line {
	t.Helper()
	ctx, end := context.WithCancel(t.Context())
	l := &line{header: http.Header{}, end: end, over: make(chan struct{})}
	r := request(http.MethodGet, "/api/lists/live?kind="+strings.Join(kinds, "&kind="), "", "Credential", who).WithContext(ctx)
	go func() {
		defer close(l.over)
		c.api.ServeHTTP(l, r)
	}()
	t.Cleanup(end)
	return l
}

func kindsOf(word map[string]string) string {
	var ks []string
	for k := range word {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return strings.Join(ks, " ")
}

func TestLiveListsSayWhereTheListsAre(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil)
		l := c.open(t, "ann", "tasks", "plans", "news", "unknown", "tasks")
		first := l.told()
		if len(first) != 1 || kindsOf(first[0]) != "news plans tasks" {
			t.Fatalf("the line opens with %v, want one word with the three lists there are", first)
		}
		if ct := l.header.Get("Content-Type"); l.status != http.StatusOK || ct != "text/event-stream" || l.header.Get("X-Accel-Buffering") != "no" {
			t.Errorf("answer %d %q, X-Accel-Buffering %q", l.status, ct, l.header.Get("X-Accel-Buffering"))
		}
		time.Sleep(5 * time.Second)
		c.api.Moved("tasks")
		c.api.Moved("unknown")
		moved := l.told()
		if len(moved) != 1 || moved[0]["tasks"] == first[0]["tasks"] || moved[0]["plans"] != first[0]["plans"] || kindsOf(moved[0]) != "news plans tasks" {
			t.Errorf("after a move the line says %v, want every list again, tasks at another version than %v", moved, first)
		}
		for range 5 {
			time.Sleep(15 * time.Millisecond)
			c.api.Moved("tasks")
		}
		time.Sleep(time.Second)
		if words := l.told(); len(words) != 1 {
			t.Errorf("five moves within 100 ms of a word made %d words, want one", len(words))
		}
		time.Sleep(time.Minute)
		if words := l.told(); len(words) != 4 || !reflect.DeepEqual(words[0], words[3]) {
			t.Errorf("a minute with no move made %d words, want the same one every 15 seconds", len(words))
		}
		c.api.Moved("unknown")
		if words := l.told(); len(words) != 0 {
			t.Errorf("a move of a kind no read names made the words %v", words)
		}
	})
}

// A version said is the one a read made now carries, so a page that has read
// does not read again.
func TestLiveListsAgreeWithAReadsVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil)
		c.api.Moved("inbox", "ann")
		l := c.open(t, "ann", "tasks", "inbox")
		word := l.told()[0]
		now := answer(c.api, request(http.MethodGet, "/api/lists/now?kind=inbox&kind=tasks", "", "Credential", "ann"))
		var said httpwire.ListsWord
		if err := json.Unmarshal(now.Body.Bytes(), &said); err != nil || now.Code != http.StatusOK {
			t.Fatalf("lists.now answers %d %s", now.Code, now.Body)
		}
		for _, k := range []string{"tasks", "inbox"} {
			read := answer(c.api, request(http.MethodGet, "/api/"+k, "", "Credential", "ann")).Header().Get("List-Version")
			if want := k + `="` + word[k] + `"`; read != want || string(said.At[k]) != word[k] {
				t.Errorf("a read says %s and lists.now %q, the line says %s", read, said.At[k], want)
			}
		}
	})
}

// What Moved does, by the kind of list and whether persons are named.
func TestMovedOfAPersonsList(t *testing.T) {
	for name, tc := range map[string]struct {
		kind     string
		persons  []string
		ann, bob bool // who hears of it
	}{
		"a shared list":                        {"tasks", nil, true, true},
		"a shared list with keys":              {"tasks", []string{"42"}, true, true},
		"a person's list, nobody named":        {"inbox", nil, true, true},
		"a person's list, ann named":           {"inbox", []string{"ann"}, true, false},
		"a person's list, both named":          {"inbox", []string{"ann", "bob"}, true, true},
		"a person's list, somebody else named": {"inbox", []string{"eve"}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newLists(t, nil)
				ann, bob := c.open(t, "ann", "tasks", "inbox"), c.open(t, "bob", "tasks", "inbox")
				ann.told()
				bob.told()
				time.Sleep(time.Second)
				c.api.Moved(tc.kind, tc.persons...)
				if a, b := len(ann.told()) == 1, len(bob.told()) == 1; a != tc.ann || b != tc.bob {
					t.Errorf("ann hears %v and bob %v, want %v and %v", a, b, tc.ann, tc.bob)
				}
			})
		})
	}
}

// Somebody hears of a list as long as they could read it, and a list the guard
// cannot speak of is not spoken of.
func TestLiveListsAskTheGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil)
		c.guard.set("plan", nil)
		l := c.open(t, "ann", "tasks", "plans", "news")
		if w := l.told(); kindsOf(w[0]) != "news tasks" {
			t.Fatalf("the line opens with %v, want no word of plans", w)
		}
		var now httpwire.ListsWord
		rec := answer(c.api, request(http.MethodGet, "/api/lists/now?kind=tasks&kind=plans", "", "Credential", "ann"))
		if err := json.Unmarshal(rec.Body.Bytes(), &now); err != nil || len(now.At) != 1 || now.At["tasks"] == "" {
			t.Errorf("lists.now answers %s, want tasks and no word of plans", rec.Body)
		}
		time.Sleep(time.Second)
		c.api.Moved("plans")
		if w := l.told(); len(w) != 0 {
			t.Errorf("a list the caller may not read moved, and the line says %v", w)
		}
		c.guard.set("", nil)
		time.Sleep(15 * time.Second)
		if w := l.told(); len(w) != 1 || kindsOf(w[0]) != "news plans tasks" {
			t.Errorf("15 seconds after the right came the line says %v, want plans too", w)
		}
		c.guard.set("plan", nil)
		time.Sleep(15 * time.Second)
		if w := l.told(); len(w) != 1 || kindsOf(w[0]) != "news tasks" {
			t.Errorf("15 seconds after the right went the line says %v, want no plans", w)
		}
		c.guard.set("", errors.New("the file is locked"))
		time.Sleep(20 * time.Second)
		c.api.Moved("tasks")
		if w := l.told(); len(w) != 0 {
			t.Errorf("while the guard cannot say, the line says %v", w)
		}
		c.guard.set("", nil)
		time.Sleep(time.Second)
		if w := l.told(); len(w) != 1 || kindsOf(w[0]) != "news plans tasks" {
			t.Errorf("a second after the guard can say again the line says %v", w)
		}
	})
}

func TestListsRefuseWhileTheGuardCannotSay(t *testing.T) {
	c := newLists(t, nil)
	c.guard.set("", errors.New("the file is locked"))
	for _, path := range []string{"/api/lists/live?kind=tasks", "/api/lists/now?kind=tasks"} {
		rec := answer(c.api, request(http.MethodGet, path, ""))
		if env := envelopeOf(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != "accounts_unavailable" {
			t.Errorf("%s answers %d %s, want 503 accounts_unavailable", path, rec.Code, env.Code)
		}
	}
	for _, name := range []string{"lists.live", "lists.now"} {
		if ep := row(c.api.Table(), name); !slices.Contains(ep.Errors, "accounts_unavailable") {
			t.Errorf("%s does not publish accounts_unavailable: %v", name, ep.Errors)
		}
	}
	if rec := answer(c.api, request(http.MethodGet, "/api/lists/now?kind=news", "")); rec.Code != http.StatusOK {
		t.Errorf("a list anybody may read answers %d, want 200, since no guard is asked", rec.Code)
	}
}

// A guard that answers fewer reads than it was asked has said nothing.
type shortGuard struct{ fixtureGuard }

func (shortGuard) MayRead(context.Context, httpwire.Principal, []httpwire.Access) ([]bool, error) {
	return nil, nil
}

// slowGuard answers when its context ends.
type slowGuard struct{ fixtureGuard }

func (slowGuard) MayRead(ctx context.Context, _ httpwire.Principal, _ []httpwire.Access) ([]bool, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestListsWaitFiveSecondsForTheGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil, httpwire.WithGuard(slowGuard{}))
		start := time.Now()
		rec := answer(c.api, request(http.MethodGet, "/api/lists/now?kind=tasks", ""))
		if took := time.Since(start); rec.Code != http.StatusServiceUnavailable || took != 5*time.Second {
			t.Errorf("answer %d after %v, want 503 after 5 seconds", rec.Code, took)
		}
	})
}

func TestListsRefuseAShortAnswerOfTheGuard(t *testing.T) {
	c := newLists(t, nil, httpwire.WithGuard(shortGuard{}))
	if rec := answer(c.api, request(http.MethodGet, "/api/lists/now?kind=tasks", "")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("answer %d %s, want 503", rec.Code, rec.Body)
	}
}

// A key hears only of what a key may read, and a session not of a key's.
func TestLiveListsKeepTheClassesApart(t *testing.T) {
	c := newLists(t, func(tb *httpwire.Table) {
		tb.Schemes = append(tb.Schemes, keyScheme)
		both := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
		tb.Lists = both
		row(tb, "plans.get").Access = both
		row(tb, "news.get").Access = httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}}
	}, httpwire.WithKeyRate(fixtureLimiter(t)))
	for scheme, want := range map[string]string{"session": "plans tasks", "key": "news plans"} {
		rec := answer(c.api, request(http.MethodGet, "/api/lists/now?kind=tasks&kind=plans&kind=news", "", "Credential", "c:1", "Scheme", scheme))
		var said struct{ At map[string]string }
		if err := json.Unmarshal(rec.Body.Bytes(), &said); err != nil || kindsOf(said.At) != want {
			t.Errorf("a %s hears %s, want %s", scheme, rec.Body, want)
		}
	}
}

// A page that goes while the guard is asked is no fault of the guard's.
func TestAPageThatGoesIsNoFaultOfTheGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil, httpwire.WithGuard(slowGuard{}))
		l := c.open(t, "ann", "tasks")
		synctest.Wait()
		l.end()
		if !l.ended() {
			t.Fatal("the line goes on")
		}
		if c.log.has("ERROR", "httpwire.lists.guard_failed") {
			t.Errorf("logged %q", c.log.all())
		}
	})
}

func TestDeriveRefusesListsThatReachNobody(t *testing.T) {
	key := httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}}
	for name, tc := range map[string]struct {
		lists, read httpwire.Access
		refused     bool
	}{
		"a Public line, a session's read":       {public, session, true},
		"a session's line, a key's read":        {session, key, true},
		"a key's line, a session's read":        {key, session, true},
		"a session's line, a session's read":    {session, session, false},
		"a session's line, a Public read":       {session, public, false},
		"a Public line, a Public read":          {public, public, false},
		"a line for both, a key's read":         {httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}, key, false},
		"a session's line, a read for both":     {session, httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}, false},
		"a session's line, a key's scoped read": {session, httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"key"}, Scope: "read"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tb.Schemes = append(tb.Schemes, keyScheme)
			tb.Lists = tc.lists
			row(tb, "jobs.list").Access, row(tb, "job.get").Changes = tc.read, nil
			row(tb, "jobs.list").Changes = []string{"jobs"}
			_, err := httpwire.Derive(described(tb), guardCodes)
			if got := err != nil && strings.Contains(err.Error(), `the table's Lists admits nobody who could make a read of "jobs"`); got != tc.refused {
				t.Errorf("Derive = %v, want a refusal: %v", err, tc.refused)
			}
		})
	}
}

func TestListsQuery(t *testing.T) {
	c := newLists(t, nil)
	for name, query := range map[string]string{
		"no kind":       "",
		"an empty kind": "?kind=",
		"too long":      "?kind=" + strings.Repeat("k", 33),
		"too many":      "?kind=" + strings.Repeat("a&kind=", 64) + "a",
	} {
		t.Run(name, func(t *testing.T) {
			for _, row := range []string{"live", "now"} {
				rec := answer(c.api, request(http.MethodGet, "/api/lists/"+row+query, ""))
				if env := envelopeOf(t, rec); rec.Code != http.StatusBadRequest || env.Code != "bad_query" {
					t.Errorf("lists.%s answers %d %s, want 400 bad_query", row, rec.Code, env.Code)
				}
			}
		})
	}
}

// Each word has ten seconds to go out, and between two words there is no limit:
// HTTP/2 would end the stream when one runs out.
func TestAWordsLimitIsItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil)
		l := c.open(t, "ann", "tasks")
		for range 2 {
			n := len(l.told())
			l.mu.Lock()
			if n != 1 || l.limits[len(l.limits)-1] != 10*time.Second || !l.limit.IsZero() {
				t.Errorf("%d words with the limits %v, and then %v until the next", n, l.limits, l.limit)
			}
			l.mu.Unlock()
			time.Sleep(15 * time.Second)
		}
	})
}

// A thousand moves of a list that a page did not ask for cost it ten looks a
// second, and it says nothing.
func TestMovesOfOtherListsSayNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil)
		l := c.open(t, "ann", "tasks")
		l.told()
		for range 1000 {
			c.api.Moved("news")
			time.Sleep(time.Millisecond)
		}
		if w := l.told(); len(w) != 0 {
			t.Errorf("the line says %v", w)
		}
	})
}

func TestDeriveBoundsTheLists(t *testing.T) {
	for n, want := range map[int]string{64: "", 65: "the reads name 65 lists in their Changes, and one line tells of at most 64"} {
		tb := fixtureTable(t)
		row(tb, "job.get").Changes = nil
		row(tb, "jobs.list").Changes = nil
		for i := range n {
			row(tb, "jobs.list").Changes = append(row(tb, "jobs.list").Changes, fmt.Sprint("list_", i))
		}
		if _, err := httpwire.Derive(described(tb), guardCodes); (err != nil) != (want != "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("Derive of %d lists = %v, want %q", n, err, want)
		}
	}
}

func TestLiveListsEnd(t *testing.T) {
	t.Run("before its first word, when the credential ends meanwhile", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			opened, goOn := make(chan struct{}), make(chan struct{})
			c := newLists(t, func(tb *httpwire.Table) {
				tb.Adapters = []httpwire.AdapterUse{{Adapter: &httpwire.Adapter{Name: "toasts", PageOpen: func(string) func() {
					close(opened)
					<-goOn
					return func() {}
				}}}}
			})
			l := c.open(t, "ann", "tasks")
			<-opened
			l.end()
			close(goOn)
			if w := l.told(); len(w) != 0 || !l.ended() {
				t.Errorf("a line whose credential has ended says %v", w)
			}
		})
	})
	t.Run("with the credential", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLists(t, nil).open(t, "ann", "tasks")
			if l.ended() {
				t.Fatal("the line ended by itself")
			}
			l.end()
			if !l.ended() {
				t.Error("the line goes on after its credential ended")
			}
		})
	})
	t.Run("when nobody reads it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newLists(t, nil)
			l := c.open(t, "ann", "tasks")
			l.told()
			l.mu.Lock()
			l.broken = errors.New("broken pipe")
			l.mu.Unlock()
			time.Sleep(15 * time.Second)
			if !l.ended() {
				t.Error("the line goes on after a write failed")
			}
		})
	})
	t.Run("at Shutdown, which waits for it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newLists(t, nil)
			l := c.open(t, "ann", "tasks")
			l.told()
			if err := c.api.Shutdown(t.Context()); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
			if !l.ended() {
				t.Error("the line goes on after Shutdown")
			}
		})
	})
}

// A server's own time limits end no line.
func TestLiveListsOutliveTheServersLimits(t *testing.T) {
	c := newLists(t, nil)
	srv := httptest.NewUnstartedServer(c.api)
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 200*time.Millisecond, 200*time.Millisecond
	srv.Start()
	defer srv.Close()
	res, err := srv.Client().Get(srv.URL + "/api/lists/live?kind=tasks")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	words := bufio.NewScanner(res.Body)
	next := func() bool {
		for words.Scan() {
			if strings.HasPrefix(words.Text(), "data: ") {
				return true
			}
		}
		return false
	}
	if !next() {
		t.Fatal("the line says nothing")
	}
	time.Sleep(500 * time.Millisecond)
	c.api.Moved("tasks")
	if !next() {
		t.Errorf("the line ended with the server's limits: %v", words.Err())
	}
}

func TestAdapterPageOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var open []string
		change := func(f func()) { mu.Lock(); defer mu.Unlock(); f() }
		now := func() string { synctest.Wait(); mu.Lock(); defer mu.Unlock(); return strings.Join(open, " ") }
		opened := 0
		c := newLists(t, func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, keyScheme)
			tb.Lists = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
			tb.Adapters = []httpwire.AdapterUse{{Adapter: &httpwire.Adapter{Name: "toasts", PageOpen: func(person string) func() {
				change(func() { open, opened = append(open, person), opened+1 })
				return func() { change(func() { open = slices.DeleteFunc(open, func(p string) bool { return p == person }) }) }
			}}}}
		}, httpwire.WithKeyRate(fixtureLimiter(t)))
		l := c.open(t, "ann", "tasks")
		if got := now(); got != "ann" {
			t.Errorf("with ann's line open, the people with a page are %q", got)
		}
		l.end()
		if got := now(); got != "" {
			t.Errorf("after it ended they are %q", got)
		}
		answer(c.api, request(http.MethodGet, "/api/lists/now?kind=tasks", "", "Credential", "bob"))
		if got := now(); got != "" || opened != 2 {
			t.Errorf("after lists.now they are %q and %d opened, want bob's page opened and ended", got, opened)
		}
		answer(c.api, request(http.MethodGet, "/api/lists/now?kind=news", "", "Credential", "k:1", "Scheme", "key"))
		if opened != 2 {
			t.Error("a key counts as a page")
		}
	})
}

// An adapter that waits for its last page when it stops gets that: the lines end
// first.
func TestShutdownEndsTheLinesBeforeTheAdapters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		closed := make(chan struct{})
		a := &httpwire.Adapter{
			Name:     "runs",
			PageOpen: func(string) func() { return func() { close(closed) } },
			Watch:    func(func(string, ...string)) func() { return func() { <-closed } },
		}
		c := newLists(t, func(tb *httpwire.Table) { tb.Adapters = []httpwire.AdapterUse{{Adapter: a}} })
		c.open(t, "ann", "tasks").told()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := c.api.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
}

// A stop that never comes back costs Shutdown its time and no more.
func TestShutdownDoesNotWaitForeverForAnAdapter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		goOn := make(chan struct{})
		a := &httpwire.Adapter{Name: "runs", Watch: func(func(string, ...string)) func() { return func() { <-goOn } }}
		c := newLists(t, func(tb *httpwire.Table) { tb.Adapters = []httpwire.AdapterUse{{Adapter: a}} })
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := c.api.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Shutdown = %v, want the end of its context", err)
		}
		close(goOn)
	})
}

func TestAdapterWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var moved func(string, ...string)
		stopped := 0
		a := &httpwire.Adapter{Name: "runs", Watch: func(m func(string, ...string)) func() {
			moved = m
			return func() { stopped++ }
		}}
		c := newLists(t, func(tb *httpwire.Table) { tb.Adapters = []httpwire.AdapterUse{{Adapter: a}} })
		l := c.open(t, "ann", "tasks")
		l.told()
		time.Sleep(time.Second)
		moved("tasks")
		if w := l.told(); len(w) != 1 {
			t.Errorf("a move the adapter tells of made %d words, want one", len(w))
		}
		for range 2 {
			if err := c.api.Shutdown(t.Context()); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
		}
		if stopped != 1 {
			t.Errorf("two calls of Shutdown ended the adapter's watch %d times, want once", stopped)
		}
	})
}

// A thousand pages hear of a move at once.
func TestLiveListsOfAThousandPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newLists(t, nil)
		lines := make([]*line, 1000)
		for i := range lines {
			lines[i] = c.open(t, fmt.Sprint("p", i), "tasks", "inbox")
		}
		synctest.Wait()
		time.Sleep(time.Second)
		c.api.Moved("tasks")
		synctest.Wait()
		for i, l := range lines {
			if w := l.told(); len(w) != 2 || w[0]["tasks"] == w[1]["tasks"] {
				t.Fatalf("page %d was told %v", i, w)
			}
		}
	})
}

// The rows Derive makes are held, passive, and in an area of their own.
func TestDeriveMakesTheRowsOfTheLiveLists(t *testing.T) {
	tb := fixtureTable(t)
	d, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	live, now := row(d, "lists.live"), row(d, "lists.now")
	if live.Kind != httpwire.Stream || !live.Access.Passive || !now.Access.Passive || live.Path != "/lists/live" || now.Path != "/lists/now" {
		t.Errorf("the rows are %+v and %+v", live, now)
	}
	if !slices.ContainsFunc(live.Errors, func(c errcode.Code) bool { return c == "held_limit" }) {
		t.Errorf("lists.live answers %v, want held_limit among them", live.Errors)
	}
	if !slices.ContainsFunc(d.Areas, func(a httpwire.Area) bool { return a.Name == "lists" && a.Description != "" }) {
		t.Errorf("no area describes the rows: %+v", d.Areas)
	}
	if slices.ContainsFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return strings.HasPrefix(ep.Name, "lists.") }) {
		t.Error("Derive added the rows to the caller's table")
	}
}
