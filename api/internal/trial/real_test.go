package trial

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

// What the calls of real apps showed.

type seen struct {
	Name string `query:"name,optional"`
	Seen api.IfMatch
}

// A part from an embedded struct counts as much as one written out. It was
// left out in silence once, and a save that must be guarded was not.
func TestEmbeddedParts(t *testing.T) {
	t.Parallel()
	type listed struct{ api.Page }
	e := small(t, nil,
		one("PUT", "/a", api.Do(func(_ context.Context, in struct{ seen }) (plain, error) { return plain{string(in.Seen)}, nil })),
		one("GET", "/a", api.Do(func(context.Context, none) (Title, error) { return Title{Revision: 7}, nil })),
		one("DELETE", "/a", api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil })),
	)
	want(t, e.do(t, "PUT", "/a", "", key), 428, "tag_needed")
	if a := e.do(t, "PUT", "/a", "", key, `If-Match: "7"`); a.body != `{"v":"7"}` {
		t.Error(a.status, a.body)
	}
	e = small(t, nil, one("GET", "/a", api.Do(func(_ context.Context, in struct{ listed }) (api.List[int], error) {
		next := "p"
		return api.List[int]{Items: make([]int, in.Limit), Next: &next}, nil
	})))
	if a := e.do(t, "GET", "/a", "", key); a.status != 200 || strings.Count(a.body, "0,") != 49 {
		t.Error(a.status, a.body)
	}
}

// Types that write and read themselves stand in an address, in one spelling;
// an address has no null.
func TestTextTypesInAddresses(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("GET", "/a/{ip}", api.Do(func(_ context.Context, in struct {
		IP     netip.Addr   `path:"ip"`
		More   []netip.Addr `query:"more,optional"`
		Locked *bool        `query:"locked,optional"`
	},
	) (plain, error) {
		s := in.IP.String()
		for _, m := range in.More {
			s += " " + m.String()
		}
		if in.Locked != nil {
			s += map[bool]string{true: " locked", false: " open"}[*in.Locked]
		}
		return plain{s}, nil
	})))
	if a := e.do(t, "GET", "/a/10.0.0.1?more=::1&more=10.0.0.2&locked=false", "", key); a.body != `{"v":"10.0.0.1 ::1 10.0.0.2 open"}` {
		t.Error(a.status, a.body)
	}
	want(t, e.do(t, "GET", "/a/10.0.0", "", key), 400, "invalid_request", "path.ip malformed")
	want(t, e.do(t, "GET", "/a/10.0.0.1?more=0:0:0:0:0:0:0:1", "", key), 400, "invalid_request", "query.more[0] malformed") // ::1 is its one spelling
	want(t, e.do(t, "GET", "/a/10.0.0.1?locked=null", "", key), 400, "invalid_request", "query.locked not_boolean")
	if d := string(e.api.Describe()); !strings.Contains(d, `"name":"locked","required":false,"schema":{"type":"boolean"}`) {
		t.Error("the description offers null in an address:", d)
	}
	_, page, err := e.api.Generate()
	if err != nil || !strings.Contains(string(page), `"locked"?: boolean;`) {
		t.Error("so does the page code:", err)
	}
}

// The handler's own fault has the form of every other, and its word is
// described.
func TestFaultyField(t *testing.T) {
	t.Parallel()
	word := "twice"
	e := small(t, func(c *api.Config) { c.FieldCodes = map[string]string{"twice": "Another entry has this value."} },
		one("GET", "/a", api.Do(func(context.Context, none) (api.None, error) { return api.None{}, api.Faulty("sites[2].url", word) })))
	want(t, e.do(t, "GET", "/a", "", key), 400, "invalid_request", "sites[2].url twice")
	if _, page, err := e.api.Generate(); err != nil || !strings.Contains(string(page), `"twice":"Another entry has this value."`) || !strings.Contains(string(e.api.Describe()), "Another entry has this value.") {
		t.Error("nobody could look the word up:", err)
	}
	if strings.Contains(e.log.String(), "FieldCodes") {
		t.Error(e.log)
	}
	word = "thrice"
	want(t, e.do(t, "GET", "/a", "", key), 400, "invalid_request", "sites[2].url thrice")
	if !strings.Contains(e.log.String(), "word=thrice") {
		t.Error("nobody hears of a word without a meaning")
	}
	if _, err := api.New(api.Config{Title: "t", Version: "1.0", FieldCodes: map[string]string{"missing": "It is gone."}}); err == nil {
		t.Error("a word means two things")
	}
}

// A refusal's values are what the description says, a list too.
func TestValuesOfARefusal(t *testing.T) {
	t.Parallel()
	pick := api.Code{Name: "pick_one", Status: 409, About: "Choose a source.", Values: map[string]string{"sources": "strings", "since": "time"}}
	var detail map[string]any
	c := one("GET", "/a", api.Do(func(context.Context, none) (api.None, error) {
		e := api.Refuse(pick, "")
		e.Detail = detail
		return api.None{}, e
	}))
	c.Codes = []api.Code{pick}
	e := small(t, nil, c)
	detail = map[string]any{"sources": []string{"a", "b"}, "since": time.Unix(0, 0).UTC()}
	if a := e.do(t, "GET", "/a", "", key); a.status != 409 || !strings.Contains(a.body, `"sources":["a","b"]`) {
		t.Error(a.status, a.body)
	}
	detail = map[string]any{"sources": "a"}
	want(t, e.do(t, "GET", "/a", "", key), 500, "internal_error")
	c.Codes = []api.Code{{Name: "pick_one", Status: 409, About: "x", Values: map[string]string{"sources": "banana"}}}
	if _, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{c}, Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }}); err == nil || !strings.Contains(err.Error(), "banana") {
		t.Error(err)
	}
}

// A wait that ran out is no fault of the server.
func TestHoldRunsOut(t *testing.T) {
	t.Parallel()
	c := one("GET", "/a", api.Do(func(ctx context.Context, _ none) (api.None, error) { <-ctx.Done(); return api.None{}, ctx.Err() }))
	c.Hold = 50 * time.Millisecond
	e := small(t, nil, c)
	want(t, e.do(t, "GET", "/a", "", key), 504, "took_too_long")
}

type counted struct {
	n     *atomic.Int64
	fails bool
}

func (c counted) Read(b []byte) (int, error) {
	if c.n.Add(1) > 3 {
		if c.fails {
			return 0, errors.New("the disk is gone")
		}
		return 0, io.EOF
	}
	return len(b), nil
}

// A file made while it is read: asked for its headers alone it is not made,
// and when it breaks off the log says why.
func TestFileFromASource(t *testing.T) {
	t.Parallel()
	var n atomic.Int64
	c := one("GET", "/a", api.Do(func(context.Context, none) (api.File, error) { return api.File{Content: counted{&n, true}}, nil }))
	c.Types = []string{"video/mp4"}
	e := small(t, nil, c)
	if a := e.do(t, "HEAD", "/a", "", key); a.status != 200 || a.head.Get("Content-Type") != "video/mp4" || n.Load() != 0 {
		t.Error(a.status, a.head, n.Load(), "reads for nothing")
	}
	req, _ := http.NewRequest(http.MethodGet, e.url+"/a", nil)
	req.Header.Set("Authorization", "Bearer k")
	if res, err := http.DefaultClient.Do(req); err == nil {
		if _, err = io.ReadAll(res.Body); err == nil {
			t.Error("half a file looks whole")
		}
		res.Body.Close()
	}
	for range 100 {
		if strings.Contains(e.log.String(), "the disk is gone") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the log does not say why:", e.log)
}

type level uint8

func (level) Values() []string { return []string{"low", "high"} }

func TestWordsOfANumber(t *testing.T) {
	t.Parallel()
	c := one("GET", "/a", api.Do(func(context.Context, none) (struct {
		L level `json:"l"`
	}, error,
	) {
		panic("")
	}))
	if _, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{c}, Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }}); err == nil || !strings.Contains(err.Error(), "no string type") {
		t.Error(err)
	}
}

// Progress is told each second although it never rests.
func TestWithin(t *testing.T) {
	t.Parallel()
	changes := api.NewChanges("1")
	work := changes.Kind("work", api.SignedIn).Within(500 * time.Millisecond)
	e := small(t, func(c *api.Config) { c.Changes = changes })
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				work.Changed()
			}
		}
	}()
	began := time.Now()
	e.events(t, "/api/changes", 6, key)
	if took := time.Since(began); took > 3*time.Second { // else 0.25 + 0.5 + 1 + 2 + 4
		t.Error("five changes took", took)
	}
}

// A refusal is forgotten: nothing was done, and "again in a second" must not
// stay the answer for ten minutes. What came out otherwise is kept.
func TestOnceForgetsRefusals(t *testing.T) {
	t.Parallel()
	full := api.Code{Name: "full", Status: 409, About: "No room."}
	n := 0
	c := one("POST", "/a", api.Do(func(context.Context, struct{ Repeat api.Once }) (plain, error) {
		if n++; n == 1 {
			return plain{}, api.Refuse(full, "")
		}
		return plain{"in"}, nil
	}))
	c.Codes = []api.Code{full}
	e := small(t, nil, c)
	want(t, e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1"), 409, "full")
	for _, value := range []string{"1", `"1"`} { // with and without quotes, as the draft standard has it
		if a := e.do(t, "POST", "/a", "", key, "Idempotency-Key: "+value); a.body != `{"v":"in"}` || n != 2 {
			t.Error(value, a.status, a.body, n)
		}
	}
}

// With Hold the work ends in time and with the key, also when it may be
// repeated.
func TestHoldWithOnce(t *testing.T) {
	t.Parallel()
	ctx, withdraw := context.WithCancel(t.Context())
	c := one("POST", "/a", api.Do(func(ctx context.Context, _ struct{ Repeat api.Once }) (api.None, error) {
		<-ctx.Done()
		return api.None{}, ctx.Err()
	}))
	c.Hold = 300 * time.Millisecond
	e := small(t, func(c *api.Config) {
		c.Guard = func(*http.Request, string) (*api.Who, error) { return &api.Who{Context: ctx, ID: "1", Name: "a"}, nil }
	}, c)
	want(t, e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1"), 504, "took_too_long")
	time.AfterFunc(50*time.Millisecond, withdraw)
	want(t, e.do(t, "POST", "/a", "", key, "Idempotency-Key: 2"), 401, "sign_in_needed")
}

// A grave permission is not used unencrypted, even where a Guard forgot it.
func TestGraveIsNeverUnencrypted(t *testing.T) {
	t.Parallel()
	c := one("POST", "/a", api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil }))
	may := one("GET", "/a", api.Do(func(ctx context.Context, _ none) (api.None, error) { return api.None{}, api.May(ctx, "wipe") }))
	c.Needs, may.MayNeed = "wipe", []string{"wipe"}
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0", Calls: []api.Call{c, may}, Permissions: []api.Permission{{Name: "wipe", About: "x", Grave: true}},
		Guard: func(*http.Request, string) (*api.Who, error) {
			return &api.Who{Context: context.Background(), ID: "1", Name: "a"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	plain := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Bare().ServeHTTP(w, api.WithUnencrypted(r)) })
	for _, method := range []string{"POST", "GET"} {
		if w := ask(h.Bare(), method, "/a", "", nil); w.Code != 204 {
			t.Error(method, w.Code, w.Body)
		}
		if w := ask(plain, method, "/a", "", nil); w.Code != 403 || !strings.Contains(w.Body.String(), "encryption_needed") {
			t.Error(method, "unencrypted:", w.Code, w.Body)
		}
	}
}

func TestOtherVersionSaysWhereToGetIt(t *testing.T) {
	t.Parallel()
	e := small(t, func(c *api.Config) { c.Update = "Run: app update" }, one("GET", "/a", give[plain]()))
	if a := e.do(t, "GET", "/a", "", key, "Api-Version: 9.0"); a.status != 409 || !strings.Contains(a.body, "detail names both. Run: app update") {
		t.Error(a.status, a.body)
	}
}

// Whoever knew a shorter wait gives up before the answer comes.
func TestCompareWaits(t *testing.T) {
	t.Parallel()
	with := func(d time.Duration) []byte {
		c := one("GET", "/a", give[plain]())
		c.Hold = d
		h, err := api.New(api.Config{Title: "t", Version: "1.0", Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }, Calls: []api.Call{c}})
		if err != nil {
			t.Fatal(err)
		}
		return h.Describe()
	}
	if d, err := api.Compare(with(time.Minute), with(2*time.Minute)); err != nil || len(d.Breaks) != 1 {
		t.Error("longer:", d, err)
	}
	if d, err := api.Compare(with(2*time.Minute), with(time.Minute)); err != nil || len(d.Breaks) != 0 || len(d.Adds) != 1 {
		t.Error("shorter:", d, err)
	}
}

type picky struct {
	Body api.Upload
}

func (picky) Check(context.Context) error { return api.Faulty("", "other_type") }
func (picky) Codes() []api.Code           { return nil }

// What the cleaning up for the linter showed on 24 December 2026.

// A caller whose upload is refused by Check is not waited for.
func TestCheckRefusesAnUpload(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("PUT", "/a", api.Do(func(context.Context, picky) (api.None, error) { return api.None{}, nil })))
	c, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	began := time.Now()
	_ = c.SetDeadline(began.Add(8 * time.Second))
	_, _ = io.WriteString(c, "PUT /a HTTP/1.1\r\nHost: x\r\n"+key+"\r\nContent-Type: text/csv\r\nContent-Length: 50000\r\n\r\nabc")
	b, _ := io.ReadAll(c)
	if took := time.Since(began); took > 3*time.Second || !strings.HasPrefix(string(b), "HTTP/1.1 400 ") {
		t.Errorf("%v, %.80q", took, b)
	}
}

// A mistake beside another one is named too, never a crash.
func TestMistakesTogether(t *testing.T) {
	t.Parallel()
	blind := one("PUT", "/a", api.Do(func(context.Context, struct{ Read api.IfMatch }) (api.None, error) { return api.None{}, nil }))
	empty := api.Call{Name: "x.get", Method: "GET", Path: "/a", Needs: api.SignedIn, About: "x"}
	_, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{blind, empty}, Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }})
	if err == nil || !strings.Contains(err.Error(), "no handler") || !strings.Contains(err.Error(), "nobody can know its IfMatch") {
		t.Error(err)
	}
}

// A file that is no description of ours is refused or read as far as it goes.
func TestForeignDescriptions(t *testing.T) {
	t.Parallel()
	for _, s := range []string{`{"paths":{"/a":1}}`, `{"paths":{"/a":{"get":1}}}`, `{"paths":1,"components":1,"x-codes":1}`, `{"paths":{"/a":{"get":{"parameters":[1],"responses":{"200":1},"x-codes":1}}}}`, `{"components":{"schemas":{"A":1}},"x-permissions":{"a":1}}`, `[]`, `1`, `{`} {
		_, _ = api.Reference([]byte(s))
		_, _ = api.Compare([]byte(s), []byte(s))
		_, _ = api.Compare([]byte(`{}`), []byte(s))
	}
}

type entries struct {
	Body struct {
		M map[string]int `json:"m" max:"9"`
	}
}

func TestReferenceNamesEntries(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("POST", "/a", api.Do(func(context.Context, entries) (api.None, error) { return api.None{}, nil })))
	if r, err := api.Reference(e.api.Describe()); err != nil || !strings.Contains(string(r), "{m: map of integer, up to 9 entries}") {
		t.Errorf("%v %s", err, r)
	}
}

// A copy of somebody else's data says how old it is and what it lacks, and
// says nothing of either when there is nothing to say.
func TestFreshness(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	give := func(f api.Freshness) string {
		e := small(t, nil, one("GET", "/a", api.Do(func(context.Context, struct{ api.Page }) (api.List[plain], error) {
			return api.List[plain]{Items: []plain{}, Freshness: f}, nil
		})))
		return e.do(t, "GET", "/a", "", key).body
	}
	if got := give(api.Freshness{AsOf: &at, Missing: []string{"sonarr"}}); got != `{"items":[],"next":null,"as_of":"2026-12-25T10:00:00Z","missing_sources":["sonarr"]}` {
		t.Error(got)
	}
	if got := give(api.Freshness{}); got != `{"items":[],"next":null}` {
		t.Error(got)
	}
}
