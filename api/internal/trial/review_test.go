package trial

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

// What an outside reader of the code found on 24 December 2026.

// Whoever says who sent a request touches nothing of its body.
func TestGuardSeesNoBody(t *testing.T) {
	t.Parallel()
	var read atomic.Int64
	look := func(r *http.Request) { b, _ := io.ReadAll(r.Body); read.Add(int64(len(b))) }
	e := small(t, func(c *api.Config) {
		guard := c.Guard
		c.Guard = func(r *http.Request, need string) (*api.Who, error) { look(r); return guard(r, need) }
	}, one("POST", "/a", api.Do(func(_ context.Context, in struct{ Body plain }) (plain, error) { return in.Body, nil })))
	if a := e.do(t, "POST", "/a", `{"v":"x"}`, key); a.body != `{"v":"x"}` || read.Load() != 0 {
		t.Error(a.status, a.body, read.Load(), "bytes read too early")
	}
}

// A repeat asks again for what the work was allowed only for this request.
func TestOnceAsksAgain(t *testing.T) {
	t.Parallel()
	var gone atomic.Bool
	type in struct {
		Repeat api.Once
		Store  string `header:"X-Store,optional"`
	}
	e := small(t, func(c *api.Config) {
		c.Permissions = []api.Permission{{Name: "more", About: "More."}}
		c.Calls[0].MayNeed = []string{"more"}
		guard := c.Guard
		c.Guard = func(r *http.Request, need string) (*api.Who, error) {
			if need == "more" && gone.Load() {
				return nil, api.Refuse(api.FreshSignInNeeded, "")
			}
			return guard(r, need)
		}
	}, one("POST", "/a", api.Do(func(ctx context.Context, in in) (plain, error) {
		return plain{"done in " + in.Store}, api.May(ctx, "more")
	})))
	if a := e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1", "X-Store: north"); a.body != `{"v":"done in north"}` {
		t.Fatal(a.status, a.body)
	}
	want(t, e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1", "X-Store: south"), 422, "repeat_differs")
	gone.Store(true)
	want(t, e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1", "X-Store: north"), 403, "fresh_sign_in_needed")
}

// Behind another guard the same ID is somebody else.
func TestOnceBehindAnotherGuard(t *testing.T) {
	t.Parallel()
	n := 0
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0",
		Guard: func(*http.Request, string) (*api.Who, error) {
			return &api.Who{Context: context.Background(), ID: "1", Name: "a"}, nil
		},
		Calls: []api.Call{one("POST", "/a", api.Do(func(context.Context, struct{ Repeat api.Once }) (plain, error) { n++; return plain{fmt.Sprint(n)}, nil }))},
	})
	if err != nil {
		t.Fatal(err)
	}
	other := h.For(func(*http.Request, string) (*api.Who, error) {
		return &api.Who{Context: context.Background(), ID: "1", Name: "b"}, nil
	})
	heads := map[string]string{"Authorization": "Bearer k", "Idempotency-Key": "1"}
	for _, c := range []struct {
		h    http.Handler
		want string
	}{{h.Bare(), "1"}, {other, "2"}, {h.Bare(), "1"}, {other, "2"}} {
		if w := ask(c.h, "POST", "/a", "", heads); !strings.Contains(w.Body.String(), `"`+c.want+`"`) {
			t.Error(w.Code, w.Body, "want", c.want)
		}
	}
}

// A shared refusal is written by many at once and stays as it is; run with
// -race.
func TestSharedRefusal(t *testing.T) {
	t.Parallel()
	busy := api.Code{Name: "busy", Status: 429, About: "Later."}
	shared := api.Refuse(busy, "")
	c := one("GET", "/a", api.Do(func(context.Context, none) (api.None, error) { return api.None{}, shared }))
	c.Codes = []api.Code{busy}
	e := small(t, nil, c)
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			if a := e.do(t, "GET", "/a", "", key); a.status != 429 || a.head.Get("Retry-After") != "1" {
				t.Error(a.status, a.head)
			}
		})
	}
	all.Wait()
	if shared.RetryAfter != 0 {
		t.Error("the refusal was changed")
	}
}

// News of a kind end with the right to them, not only with the sign-in.
func TestChangesEndWithTheGrant(t *testing.T) {
	t.Parallel()
	changes := api.NewChanges("1")
	secret := changes.Kind("secrets", "secrets.read")
	short, withdraw := context.WithCancel(t.Context())
	e := small(t, func(c *api.Config) {
		c.Changes, c.Permissions = changes, []api.Permission{{Name: "secrets.read", About: "x"}}
		c.Guard = func(_ *http.Request, need string) (*api.Who, error) {
			who := &api.Who{Context: context.Background(), ID: "1", Name: "a"}
			if need == "secrets.read" {
				who.Context = short
			}
			return who, nil
		}
	})
	time.AfterFunc(200*time.Millisecond, func() { withdraw(); secret.Changed("7") })
	if got := e.events(t, "/api/changes", 2, key); len(got) != 1 {
		t.Error("heard after the right was gone:", got)
	}
}

// Many ids at once are everything, found out before anybody walks them.
func TestManyIDsAtOnce(t *testing.T) {
	t.Parallel()
	e := start(t)
	ids := make([]string, 200_000)
	for i := range ids {
		ids[i] = fmt.Sprint(i)
	}
	time.AfterFunc(200*time.Millisecond, func() {
		e.Titles.Changed("1")
		began := time.Now()
		e.Titles.Changed(ids...)
		if took := time.Since(began); took > 100*time.Millisecond {
			t.Error("everybody waited", took)
		}
	})
	if got := decode(t, e.events(t, "/api/changes", 2, read)); got[1].ID != "" {
		t.Error(got)
	}
}

// What was read while the credential ended is no longer theirs; a write that
// was done is told.
func TestAnswerAfterWithdrawal(t *testing.T) {
	t.Parallel()
	for method, status := range map[string]int{"GET": 401, "POST": 200} {
		ctx, withdraw := context.WithCancel(t.Context())
		c := one(method, "/a", api.Do(func(context.Context, none) (plain, error) { withdraw(); return plain{"secret"}, nil }))
		c.Hold = time.Second
		e := small(t, func(c *api.Config) {
			c.Guard = func(*http.Request, string) (*api.Who, error) { return &api.Who{Context: ctx, ID: "1", Name: "a"}, nil }
		}, c)
		if a := e.do(t, method, "/a", "", key); a.status != status {
			t.Error(method, a.status, a.body)
		}
	}
}

type waiting struct {
	io.Reader
	shut chan struct{}
	once sync.Once
}

func (w *waiting) Read([]byte) (int, error) { <-w.shut; return 0, errors.New("closed") }
func (w *waiting) Close() error             { w.once.Do(func() { close(w.shut) }); return nil }

// A file whose source is silent ends with the credential all the same.
func TestSilentSource(t *testing.T) {
	t.Parallel()
	ctx, withdraw := context.WithCancel(t.Context())
	c := one("GET", "/a", api.Do(func(context.Context, none) (api.File, error) {
		time.AfterFunc(100*time.Millisecond, withdraw)
		return api.File{Content: &waiting{shut: make(chan struct{})}}, nil
	}))
	c.Types = []string{"text/csv"}
	e := small(t, func(c *api.Config) {
		c.Guard = func(*http.Request, string) (*api.Who, error) { return &api.Who{Context: ctx, ID: "1", Name: "a"}, nil }
	}, c)
	began := time.Now()
	e.do(t, "GET", "/a", "", key)
	if took := time.Since(began); took > 2*time.Second {
		t.Error("it stayed open for", took)
	}
}

func TestFileRefusals(t *testing.T) {
	t.Parallel()
	c := one("GET", "/a", api.Do(func(ctx context.Context, _ none) (api.File, error) {
		return api.File{Content: strings.NewReader("abcd"), Tag: "t"}, api.SetCookie(ctx, &http.Cookie{Name: "a", Value: "b"})
	}))
	c.Types = []string{"text/csv"}
	e := small(t, nil, c)
	for head, code := range map[string]string{"Range: bytes=20-": "wrong_range", `If-Match: "old"`: "changed"} {
		if a := e.do(t, "GET", "/a", "", key, head); a.Code != code || a.head.Get("Set-Cookie") != "" {
			t.Errorf("%s: %d %s, cookie %q", head, a.status, a.Code, a.head.Get("Set-Cookie"))
		}
	}
	if a := e.do(t, "GET", "/a", "", key); a.status != 200 || a.head.Get("Set-Cookie") == "" {
		t.Error("the good answer:", a.status, a.head)
	}
}

// A stream that fails breaks off, so that a reader can tell it from the end.
func TestFailedStreamBreaks(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("GET", "/a", api.Do(func(context.Context, none) (api.Stream[int], error) {
		return func(_ context.Context, send func(string, int) error) error {
			return errors.Join(send("", 1), errors.New("the source is gone"))
		}, nil
	})))
	req, _ := http.NewRequest(http.MethodGet, e.url+"/a", nil)
	req.Header.Set("Authorization", "Bearer k")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	s := bufio.NewScanner(res.Body)
	for s.Scan() {
	}
	if s.Err() == nil {
		t.Error("it ends like a complete one")
	}
}

func TestPointerToList(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("GET", "/a", api.Do(func(_ context.Context, in struct{ api.Page }) (*api.List[string], error) {
		l := &api.List[string]{Items: []string{"from " + in.Position}}
		if in.Position == "" {
			next := "b"
			l.Next = &next
		}
		return l, nil
	})))
	var l api.List[string]
	if a := e.do(t, "GET", "/a", "", key); json.Unmarshal([]byte(a.body), &l) != nil || l.Next == nil {
		t.Fatal(a.status, a.body)
	}
	if a := e.do(t, "GET", "/a?next="+*l.Next, "", key); a.status != 200 || !strings.Contains(a.body, "from b") {
		t.Error("the next page:", a.status, a.body)
	}
}

func TestOnePlaceToGoOn(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "GET", "/api/titles/1/notes?after=7&after=1", "", read), 400, "invalid_request", "query.after repeated")
	want(t, e.do(t, "GET", "/api/titles/1/notes", "", read, "Last-Event-ID: 7", "Last-Event-ID: 1"), 400, "invalid_request", "query.after repeated")
	if a := e.do(t, "POST", "/api/changes", "", full); a.head.Get("Allow") != "GET" {
		t.Error("it offers", a.head.Get("Allow"))
	}
	if a := e.do(t, "POST", "/api/titles", "", full); a.head.Get("Allow") != "GET, HEAD" {
		t.Error("it offers", a.head.Get("Allow"))
	}
}

type deeper struct {
	Next *deeper `json:"next,omitempty"`
	V    int     `json:"v,omitempty"`
}

// Naming a fault thousands of levels down costs about as much as the request
// is long, not that times its depth.
func TestDeepFault(t *testing.T) { // it counts what is allocated, so nothing may run beside it
	e := small(t, nil, one("POST", "/a", api.Do(func(context.Context, struct{ Body deeper }) (api.None, error) { return api.None{}, nil })))
	const deep = 6000
	body := strings.Repeat(`{"next":`, deep) + `{"v":"x"}` + strings.Repeat("}", deep)
	heads := map[string]string{"Authorization": "Bearer k", "Content-Type": "application/json"}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	w := ask(e.api.Bare(), "POST", "/a", body, heads)
	runtime.ReadMemStats(&after)
	var a answer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || len(a.Fields) != 1 || a.Fields[0].Code != "not_integer" || len(a.Fields[0].Path) > 210 {
		t.Errorf("%d %.300s", w.Code, w.Body)
	}
	if took := (after.TotalAlloc - before.TotalAlloc) >> 20; took > 20 {
		t.Error("it copied", took, "MB for a request of", len(body)>>10, "KB")
	}
}

type doubles int

func (d *doubles) UnmarshalJSON(b []byte) error {
	_, err := fmt.Sscan(string(b), (*int)(d))
	*d *= 2
	return err
}

// What would reach the handler otherwise than it was checked stops the start.
func TestTypesThatChangeWhatWasChecked(t *testing.T) {
	t.Parallel()
	for what, h := range map[string]api.Handler{
		"a rounded number": api.Do(func(context.Context, struct {
			Body struct {
				X float32 `json:"x"`
			}
		},
		) (api.None, error) {
			return api.None{}, nil
		}),
		"a reader of its own": api.Do(func(context.Context, struct {
			Body struct {
				X doubles `json:"x"`
			}
		},
		) (api.None, error) {
			return api.None{}, nil
		}),
		"anything": api.Do(func(context.Context, struct{ Body map[string]any }) (api.None, error) { return api.None{}, nil }),
		"anything, further in": api.Do(func(context.Context, struct {
			Body struct {
				X []any `json:"x"`
			}
		},
		) (api.None, error) {
			return api.None{}, nil
		}),
		"any query elsewhere": api.Do(func(context.Context, struct{ Q api.AnyQuery }) (api.None, error) { return api.None{}, nil }),
		"a pointer to a list": api.Do(func(context.Context, struct {
			X *[]string `query:"x,optional"`
		},
		) (api.None, error) {
			return api.None{}, nil
		}),
	} {
		if _, err := api.New(api.Config{Title: "t", Version: "1.0", Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }, Calls: []api.Call{one("POST", "/a", h)}}); err == nil {
			t.Error("it starts with", what)
		}
	}
	greek := one("POST", "/a/{λ}", api.Do(func(context.Context, struct {
		L string `path:"λ"`
	},
	) (api.None, error) {
		return api.None{}, nil
	}))
	if _, err := api.New(api.Config{Title: "t", Version: "1.0", Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }, Calls: []api.Call{greek}}); err == nil {
		t.Error("it starts with a part the page code cannot find")
	}
	e := small(t, nil, one("POST", "/a", api.Do(func(_ context.Context, in struct {
		Body struct {
			X json.RawMessage `json:"x"`
		}
	},
	) (json.RawMessage, error) {
		return in.Body.X, nil
	})))
	if a := e.do(t, "POST", "/a", `{"x":9007199254740993}`, key); a.body != "9007199254740993" {
		t.Error("RawMessage must stay as it came:", a.status, a.body)
	}
}

// A type without a name is described with its fields.
func TestNamelessType(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("POST", "/a", api.Do(func(context.Context, struct {
		Body struct {
			Inner *struct {
				Depth int `json:"depth" max:"3"`
			} `json:"inner"`
		}
	},
	) (api.None, error) {
		return api.None{}, nil
	})))
	d := string(e.api.Describe())
	if !strings.Contains(d, `"depth":{"maximum":3`) || !strings.Contains(d, `"type":["object","null"]`) || !strings.Contains(d, `"x-max-bytes":65536`) {
		t.Error(d)
	}
	if _, page, err := e.api.Generate(); err != nil || !strings.Contains(string(page), `body: { "inner": { "depth": number; } | null; }`) {
		t.Error("the page code lacks its fields:", err)
	}
	if r, err := api.Reference(e.api.Describe()); err != nil || !strings.Contains(string(r), "- body: {inner: {depth: integer, up to 3} or null}, up to 65536 bytes") {
		t.Errorf("%v\n%s", err, r)
	}
}

type point struct {
	X int `json:"x"`
}

func describe(t *testing.T, max int64, h api.Handler) []byte {
	t.Helper()
	a, err := api.New(api.Config{Title: "t", Version: "1.0", MaxBody: max, Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }, Calls: []api.Call{one("POST", "/a", h)}})
	if err != nil {
		t.Fatal(err)
	}
	return a.Describe()
}

// Breaks that Compare once called harmless.
func TestCompareMissesNothing(t *testing.T) {
	t.Parallel()
	empty := api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil })
	body := api.Do(func(context.Context, struct{ Body plain }) (api.None, error) { return api.None{}, nil })
	for what, c := range map[string]struct{ before, after []byte }{
		"an upload is needed now": {describe(t, 0, empty), describe(t, 0, api.Do(func(context.Context, struct{ Body api.Upload }) (api.None, error) { return api.None{}, nil }))},
		"the second field of a type can be null": {
			describe(t, 0, api.Do(func(context.Context, none) (struct {
				A point `json:"a"`
				B point `json:"b"`
			}, error,
			) {
				panic("")
			})),
			describe(t, 0, api.Do(func(context.Context, none) (struct {
				A point  `json:"a"`
				B *point `json:"b"`
			}, error,
			) {
				panic("")
			})),
		},
		"fewer entries in a map": {
			describe(t, 0, api.Do(func(context.Context, struct {
				Body struct {
					M map[string]int `json:"m" max:"9"`
				}
			},
			) (api.None, error) {
				panic("")
			})),
			describe(t, 0, api.Do(func(context.Context, struct {
				Body struct {
					M map[string]int `json:"m" max:"3"`
				}
			},
			) (api.None, error) {
				panic("")
			})),
		},
		"a smaller body for all": {describe(t, 5000, body), describe(t, 500, body)},
	} {
		if d, err := api.Compare(c.before, c.after); err != nil || len(d.Breaks) == 0 {
			t.Errorf("%s: %+v %v", what, d, err)
		}
	}
}
