package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

// Faults that happened once in other libraries for the same job, each with
// the smallest input that shows it.

// small starts an API of a few calls, all of them open to one key.
func small(t *testing.T, change func(*api.Config), calls ...api.Call) *env {
	t.Helper()
	log := &lines{}
	cfg := api.Config{
		Title: "t", Version: "1.0", Log: slog.New(slog.NewTextHandler(log, nil)), Calls: calls,
		Guard: func(r *http.Request, _ string) (*api.Who, error) {
			if r.Header.Get("Authorization") == "" {
				return nil, api.Refuse(api.SignInNeeded, "")
			}
			return &api.Who{Context: context.Background(), ID: "key:1", Name: "k"}, nil
		},
	}
	if change != nil {
		change(&cfg)
	}
	h, err := api.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h.Bare())
	t.Cleanup(func() { h.Stop(); s.Close() })
	return &env{api: h, url: s.URL, log: log}
}

func one(method, path string, h api.Handler) api.Call {
	return api.Call{Name: "x." + strings.ToLower(method), Method: method, Path: path, Needs: api.SignedIn, About: "x", Handle: h}
}

const key = "Authorization: Bearer k"

type plain struct {
	V string `json:"v"`
}

func TestFailedSignInSignsNobodyIn(t *testing.T) {
	t.Parallel()
	for what, end := range map[string]func() error{
		"an error": func() error { return errors.New("the store is gone") },
		"a panic":  func() error { panic("x") },
	} {
		c := one("POST", "/a", api.Do(func(ctx context.Context, _ none) (api.None, error) {
			for _, k := range []*http.Cookie{{Name: "session", Value: "good"}, {Name: "half", Value: "", MaxAge: -1}} {
				if err := api.SetCookie(ctx, k); err != nil {
					t.Error(err)
				}
			}
			return api.None{}, end()
		}))
		a := small(t, nil, c).do(t, "POST", "/a", "", key)
		if set := strings.Join(a.head.Values("Set-Cookie"), "|"); a.status != 500 || strings.Contains(set, "good") || !strings.Contains(set, "half=") {
			t.Errorf("%s: %d, cookies %q", what, a.status, set)
		}
	}
}

func TestGuardWithoutAnEnd(t *testing.T) {
	t.Parallel()
	e := small(t, func(c *api.Config) {
		c.Guard = func(*http.Request, string) (*api.Who, error) { return &api.Who{ID: "k"}, nil }
	}, one("GET", "/a", api.Do(func(context.Context, none) (plain, error) { return plain{}, nil })))
	want(t, e.do(t, "GET", "/a", "", key), 500, "internal_error")
}

// A handler that calls a second API with its context hands on neither its
// guard nor its caller.
func TestApiInsideApi(t *testing.T) {
	t.Parallel()
	inner := small(t, func(c *api.Config) { c.Calls[1].Needs = api.Public },
		one("GET", "/closed", api.Do(func(context.Context, none) (plain, error) { return plain{"in"}, nil })),
		api.Call{Name: "x.open", Method: "GET", Path: "/open", About: "x", Handle: api.Do(func(ctx context.Context, _ none) (plain, error) {
			if api.Caller(ctx) != nil {
				return plain{"somebody"}, nil
			}
			return plain{"nobody"}, nil
		})})
	outer := small(t, nil, one("GET", "/a", api.Do(func(ctx context.Context, _ none) (plain, error) {
		out := ""
		for _, path := range []string{"/closed", "/open"} {
			w := httptest.NewRecorder()
			inner.api.Bare().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
			out += w.Body.String()
		}
		return plain{out}, nil
	})))
	s := httptest.NewServer(outer.api.For(func(*http.Request, string) (*api.Who, error) {
		return &api.Who{Context: context.Background(), ID: "everybody"}, nil
	}))
	defer s.Close()
	a := (&env{url: s.URL}).do(t, "GET", "/a", "")
	if a.status != 200 || !strings.Contains(a.body, "sign_in_needed") || !strings.Contains(a.body, "nobody") {
		t.Error(a.status, a.body)
	}
}

// An old browser says nothing about where a write comes from.
func TestMuteBrowser(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("POST", "/a", api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil })))
	want(t, e.do(t, "POST", "/a", "", key, "Cookie: a=b"), 403, "other_site")
	if a := e.do(t, "POST", "/a", "", key); a.status != 204 {
		t.Error("a program:", a.status)
	}
}

func TestHandlerSeesNoKey(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("GET", "/a", api.Do(func(ctx context.Context, _ none) (plain, error) {
		r := api.Request(ctx)
		return plain{r.Header.Get("Authorization") + r.Header.Get("X-Seen")}, nil
	})))
	if a := e.do(t, "GET", "/a", "", key, "X-Seen: yes"); a.body != `{"v":"yes"}` {
		t.Error(a.body)
	}
}

// HEAD must not use up a sign-in code or start a stream.
func TestHeadRunsNoVisit(t *testing.T) {
	t.Parallel()
	ran := false
	e := small(t, nil, one("GET", "/a", api.Do(func(context.Context, none) (api.Redirect, error) { ran = true; return "/b", nil })))
	req, _ := http.NewRequest(http.MethodHead, e.url+"/a", nil)
	req.Header.Set("Authorization", "Bearer k")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed || ran {
		t.Error(res.StatusCode, "ran:", ran)
	}
}

func TestForeignTextIsNotRepeated(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "GET", "/api/me", "", full, "Api-Version: hunter2")
	want(t, a, 409, "other_version")
	if strings.Contains(a.body, "hunter2") {
		t.Error(a.body)
	}
}

// Checking a list costs nothing per entry beside the entry: a long name above
// it must not be copied for each.
func TestLongNameLongList(t *testing.T) { // it counts allocations, so nothing may run beside it
	type in struct {
		Body map[string][]int
	}
	e := small(t, nil, one("PUT", "/a", api.Do(func(context.Context, in) (api.None, error) { return api.None{}, nil })))
	body := `{"` + strings.Repeat("n", 32<<10) + `":[1` + strings.Repeat(",1", 15<<10) + `]}`
	if n := testing.AllocsPerRun(1, func() {}); n > 1 {
		t.Skip("allocations cannot be counted here")
	}
	before := time.Now()
	if a := e.do(t, "PUT", "/a", body, key); a.status != 204 {
		t.Error(a.status, a.body[:min(200, len(a.body))])
	}
	if d := time.Since(before); d > 2*time.Second {
		t.Error("it took", d)
	}
}

type everyKind struct {
	S  string    `query:"s,optional"`
	B  *bool     `query:"b,optional"`
	N  *int      `query:"n,optional" min:"1"`
	F  float64   `query:"f,optional" min:"0" max:"1"`
	T  time.Time `query:"t,optional"`
	I8 int8      `query:"i8,optional"`
}

func TestValuesInAnAddress(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("GET", "/a", api.Do(func(_ context.Context, in everyKind) (plain, error) {
		b, err := json.Marshal(in)
		return plain{string(b)}, err
	})))
	a := e.do(t, "GET", "/a?b=false&n=3&f=0.5&t=2026-12-24T10:00:00Z", "", key)
	for _, s := range []string{`\"B\":false`, `\"N\":3`, `\"F\":0.5`, `\"T\":\"2026-12-24T10:00:00Z\"`} {
		if !strings.Contains(a.body, s) {
			t.Errorf("%s is missing: %d %s", s, a.status, a.body)
		}
	}
	if a = e.do(t, "GET", "/a", "", key); !strings.Contains(a.body, `\"B\":null`) {
		t.Error("left out is not told from false:", a.body)
	}
	for ask, fault := range map[string]string{
		"s=%ff": "s malformed", "f=7": "f out_of_range", "f=NaN": "f not_number", "t=today": "t not_time",
		"i8=200": "i8 out_of_range", "n=007": "n not_integer", "n=%2B5": "n not_integer", "n=0": "n out_of_range",
	} {
		want(t, e.do(t, "GET", "/a?"+ask, "", key), 400, "invalid_request", "query."+fault)
	}
}

type tree struct {
	Name string           `json:"name"`
	Next *tree            `json:"next,omitempty"`
	Rate float64          `json:"rate,omitempty" min:"0" max:"1"`
	Raw  json.RawMessage  `json:"raw,omitempty"`
	Per  map[Language]int `json:"per,omitempty" max:"2"`
	Data []byte           `json:"data,omitempty"`
}

func TestValuesInABody(t *testing.T) {
	t.Parallel()
	type in struct{ Body tree }
	e := small(t, nil, one("PUT", "/a", api.Do(func(_ context.Context, in in) (tree, error) { return in.Body, nil })))
	good := `{"name":"a","next":{"name":"b","next":{"name":"c"}},"raw":{"any":[1]},"per":{"en":1},"data":"AQI="}`
	if a := e.do(t, "PUT", "/a", good, key); a.status != 200 || a.body != good {
		t.Errorf("%d\n%s\n%s", a.status, a.body, good)
	}
	for body, fault := range map[string]string{
		`{"name":"a","next":{"name":"b","next":{"name":7}}}`: "next.next.name not_string",
		`{"name":"a","rate":7}`:                              "rate out_of_range",
		`{"name":"a","per":{"xx":1}}`:                        "per.xx not_allowed",
		`{"name":"a","per":{"en":1,"fr":1,"de":1}}`:          "per out_of_range",
		"{\"name\":\"\xff\"}":                                "name malformed",
	} {
		want(t, e.do(t, "PUT", "/a", body, key), 400, "invalid_request", fault)
	}
}

// A handler that overlooks a read error must not store half a file and say
// that all is well.
func TestOverlookedUploadFault(t *testing.T) {
	t.Parallel()
	type in struct{ Body api.Upload }
	c := one("PUT", "/a", api.Do(func(_ context.Context, in in) (plain, error) {
		_, _ = io.ReadAll(in.Body)
		return plain{"stored"}, nil
	}))
	c.MaxBody = 10
	e := small(t, nil, c)
	req, _ := http.NewRequest(http.MethodPut, e.url+"/a", io.LimitReader(endless{}, 1000)) // sent without a length
	req.Header = http.Header{"Authorization": {"Bearer k"}, "Content-Type": {"text/plain"}}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Error(res.StatusCode)
	}
	want(t, e.do(t, "PUT", "/a", "", key, "Content-Type: text/plain"), 400, "invalid_request", " missing")
}

func TestPanicInTheMiddle(t *testing.T) {
	t.Parallel()
	for what, h := range map[string]api.Handler{
		"stream": api.Do(func(context.Context, none) (api.Stream[plain], error) {
			return func(_ context.Context, send func(string, plain) error) error { _ = send("", plain{"1"}); panic("x") }, nil
		}),
		"file": api.Do(func(context.Context, none) (api.File, error) {
			return api.File{Content: io.MultiReader(strings.NewReader("first"), panics{})}, nil
		}),
	} {
		c := one("GET", "/a", h)
		if what == "file" {
			c.Types = []string{"text/plain"}
		}
		req, _ := http.NewRequest(http.MethodGet, small(t, nil, c).url+"/a", nil)
		req.Header.Set("Authorization", "Bearer k")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err == nil || bytes.Contains(b, []byte("internal_error")) {
			t.Errorf("%s: a cut answer looks whole: %v %q", what, err, b)
		}
	}
}

type panics struct{}

func (panics) Read([]byte) (int, error) { panic("x") }

// A file that cannot be opened after all must leave nothing of itself on the
// refusal, or a browser keeps the refusal as the file.
func TestFileThatFailsAtOnce(t *testing.T) {
	t.Parallel()
	c := one("GET", "/a", api.Do(func(context.Context, none) (api.File, error) {
		return api.File{Content: broken{}, Name: "a.txt", Tag: "7"}, nil
	}))
	c.Types = []string{"text/plain"}
	a := small(t, nil, c).do(t, "GET", "/a", "", key)
	want(t, a, 500, "internal_error")
	if a.head.Get("ETag")+a.head.Get("Content-Disposition") != "" || a.head.Get("Cache-Control") != "no-store" || a.head.Get("Content-Type") != "application/json" {
		t.Error(a.head)
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("gone") }

// A write that was done is answered as done, also when the server stops at
// that moment: "try again" would do it twice.
func TestDoneIsDone(t *testing.T) {
	t.Parallel()
	var e *env
	c := one("POST", "/a", api.Do(func(context.Context, none) (plain, error) { e.api.Stop(); return plain{"done"}, nil }))
	c.Hold = time.Second
	e = small(t, nil, c)
	if a := e.do(t, "POST", "/a", "", key); a.status != 200 {
		t.Error(a.status, a.body)
	}
}

func TestListsThatNeverEnd(t *testing.T) {
	t.Parallel()
	type in struct {
		api.Page
		Team string `header:"X-Team,optional"`
	}
	next := func(s string) *string { return &s }
	for what, l := range map[string]api.List[plain]{
		"more than asked": {Items: make([]plain, 3)}, "an empty position": {Next: next("")}, "too long to come back": {Next: next(strings.Repeat("n", 3000))},
	} {
		e := small(t, nil, one("GET", "/a", api.Do(func(context.Context, in) (api.List[plain], error) { return l, nil })))
		if a := e.do(t, "GET", "/a?limit=2", "", key); a.status != 500 {
			t.Errorf("%s: %d %s", what, a.status, a.body)
		}
	}
	e := small(t, nil, one("GET", "/a", api.Do(func(_ context.Context, in in) (api.List[plain], error) {
		return api.List[plain]{Next: next(in.Position + "x")}, nil
	})))
	var l struct{ Next string }
	_ = json.Unmarshal([]byte(e.do(t, "GET", "/a", "", key, "X-Team: a").body), &l)
	if a := e.do(t, "GET", "/a?next="+l.Next, "", key, "X-Team: a"); a.status != 200 {
		t.Error(a.status, a.body)
	}
	want(t, e.do(t, "GET", "/a?next="+l.Next, "", key, "X-Team: b"), 400, "invalid_next")
}

func TestClosedTabIsNoFault(t *testing.T) {
	t.Parallel()
	in := make(chan struct{})
	c := one("GET", "/a", api.Do(func(ctx context.Context, _ none) (api.None, error) {
		close(in)
		<-ctx.Done()
		return api.None{}, ctx.Err()
	}))
	c.Hold = 5 * time.Second
	e := small(t, nil, c)
	ctx, leave := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.url+"/a", nil)
	req.Header.Set("Authorization", "Bearer k")
	go func() { <-in; leave() }()
	if res, err := http.DefaultClient.Do(req); err == nil {
		res.Body.Close()
	}
	for range 100 {
		if strings.Contains(e.log.String(), "the caller left") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if l := e.log.String(); strings.Contains(l, "ERROR") || !strings.Contains(l, "the caller left") {
		t.Error(l)
	}
}

type tagged struct {
	V string `json:"v"`
}

func (t tagged) Tag() string { return t.V }

func TestTagNobodyCanSend(t *testing.T) {
	t.Parallel()
	type in struct {
		V string `query:"v,optional"`
	}
	e := small(t, nil, one("GET", "/a", api.Do(func(_ context.Context, in in) (tagged, error) { return tagged(in), nil })))
	for v, status := range map[string]int{"3": 200, "": 500, "a%20b": 500, "%22": 500, "%C3%A9": 500} {
		if a := e.do(t, "GET", "/a?v="+v, "", key); a.status != status {
			t.Errorf("%q: %d %v", v, a.status, a.head["Etag"])
		}
	}
}

// A proxy that compresses turns "1" into W/"1".
func TestWeakTag(t *testing.T) {
	t.Parallel()
	e := start(t)
	if a := e.do(t, "PUT", "/api/titles/1", good, full, `If-Match: W/"1"`); a.status != 200 {
		t.Error(a.status, a.body)
	}
	want(t, e.do(t, "PUT", "/api/titles/1", good, full, `If-Match: ""`), 428, "tag_needed")
	want(t, e.do(t, "PUT", "/api/titles/1", good, full, `If-Match: "1", "2"`), 428, "tag_needed")
}

func TestTwoContentTypes(t *testing.T) {
	t.Parallel()
	e := start(t)
	req, _ := http.NewRequest(http.MethodPut, e.url+"/api/titles/1", strings.NewReader(good))
	req.Header = http.Header{"Authorization": {"Bearer full"}, "If-Match": {`"1"`}, "Content-Type": {"application/json", "text/plain"}}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Error(res.StatusCode)
	}
}

func TestCrookedAddresses(t *testing.T) {
	t.Parallel()
	e := start(t)
	for _, path := range []string{"//api/me", "/api//me", "/api/%2e%2e/api/me", "/api/me/", "/api/x/%2E%2E/me"} {
		if a := e.do(t, "GET", path, "", full); a.status != 404 || a.Code != "not_found" {
			t.Errorf("%s: %d %s", path, a.status, a.body)
		}
	}
}

func TestNoForeignRedirect(t *testing.T) {
	t.Parallel()
	for _, to := range []api.Redirect{"//evil.example", "https://evil.example", `/\evil.example`, "/\t/evil.example", "evil"} {
		e := small(t, nil, one("GET", "/a", api.Do(func(context.Context, none) (api.Redirect, error) { return to, nil })))
		if a := e.do(t, "GET", "/a", "", key); a.status != 500 {
			t.Errorf("%q: %d %s", to, a.status, a.head.Get("Location"))
		}
	}
}

type twice struct {
	inner
	ID int `json:"id"`
}
type inner struct {
	ID string `json:"id"`
}
type pointsIn struct{ *Inner }

// Inner is embedded by a pointer below.
type Inner struct {
	ID string `json:"id"`
}

func give[T any]() api.Handler {
	return api.Do(func(context.Context, none) (T, error) { var v T; return v, nil })
}

func TestMoreMistakesStopTheStart(t *testing.T) {
	t.Parallel()
	type wrongField struct {
		ID string `path:"ID"`
	}
	type tooWide struct {
		N int8 `query:"n" max:"300"`
	}
	type listInHeader struct {
		L []string `header:"L"`
	}
	type Error struct {
		X int `json:"x"`
	}
	type asText struct {
		N int `json:"n,string"`
	}
	type lasts struct {
		D time.Duration `json:"d"`
	}
	ok := give[plain]()
	for what, calls := range map[string][]api.Call{
		"an address and its field differ":   {one("GET", "/a/{id}", api.Do(func(context.Context, wrongField) (plain, error) { return plain{}, nil }))},
		"a limit wider than its type":       {one("GET", "/a", api.Do(func(context.Context, tooWide) (plain, error) { return plain{}, nil }))},
		"a list in a header":                {one("GET", "/a", api.Do(func(context.Context, listInHeader) (plain, error) { return plain{}, nil }))},
		"an input that is no struct":        {one("GET", "/a", api.Do(func(context.Context, int) (plain, error) { return plain{}, nil }))},
		"a name twice through embedding":    {one("GET", "/a", give[twice]())},
		"an embedded pointer":               {one("GET", "/a", give[pointsIn]())},
		"a number sent as text":             {one("GET", "/a", give[asText]())},
		"a duration":                        {one("GET", "/a", give[lasts]())},
		"a type the page code calls so":     {one("GET", "/a", give[Error]())},
		"an answer with the status 204":     {{Name: "x.y", Method: "GET", Path: "/a", Needs: api.SignedIn, About: "x", Status: 204, Handle: ok}},
		"a refusal with the status 200":     {{Name: "x.y", Method: "GET", Path: "/a", Needs: api.SignedIn, About: "x", Codes: []api.Code{{Name: "fine", Status: 200, About: "x"}}, Handle: ok}},
		"one address for two calls":         {one("GET", "/a", ok), {Name: "x.z", Method: "GET", Path: "/a", Needs: api.SignedIn, About: "x", Handle: ok}},
		"two spellings of one address":      {one("GET", "/a/{id}", api.Do(func(context.Context, titleRef) (plain, error) { return plain{}, nil })), {Name: "x.z", Method: "PUT", Path: "/a/{name}", Needs: api.SignedIn, About: "x", Handle: ok}},
		"two types but for a capital":       {one("GET", "/a", give[plain]()), {Name: "x.z", Method: "GET", Path: "/b", Needs: api.SignedIn, About: "x", Handle: give[Plain]()}},
		"two types of one name (List page)": {one("GET", "/a", give[api.List[plain]]()), {Name: "x.z", Method: "GET", Path: "/b", Needs: api.SignedIn, About: "x", Handle: give[PlainList]()}},
	} {
		if _, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: calls, Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }}); err == nil {
			t.Error("it starts with", what)
		} else {
			t.Logf("%s: %v", what, err)
		}
	}
}

// The name List[plain] gets, too.
// Plain differs from plain only in its capital, which nobody outside sees.
type Plain struct {
	A int `json:"a"`
}

type PlainList struct {
	X int `json:"x"`
}

func TestDescriptionSaysWhoMay(t *testing.T) {
	t.Parallel()
	e := small(t, func(c *api.Config) {
		c.Permissions = []api.Permission{{Name: "own.password", About: "Change your own password.", PeopleOnly: true}}
		c.Calls[0].Needs = "own.password"
	}, one("GET", "/a", give[plain]()))
	b, _, err := e.api.Generate()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Security []map[string]any `json:"security"`
		} `json:"paths"`
		Codes []string `json:"x-common-codes"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/a"]["get"]
	if len(op.Security) != 1 || op.Security[0]["sessionCookie"] == nil {
		t.Error("it says that a key opens a call for people only:", op.Security)
	}
	if !strings.Contains(strings.Join(doc.Codes, " "), "home_unproven") {
		t.Error("the refusals in front of the calls are not described:", doc.Codes)
	}
}
