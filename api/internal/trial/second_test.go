package trial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

// What a second outside reader found on 24 December 2026.

func guarded(c *api.Config) {
	c.Guard = func(*http.Request, string) (*api.Who, error) {
		return &api.Who{Context: context.Background(), ID: "1", Name: "a"}, nil
	}
}

// starts reports the mistake New finds in one call.
func starts(calls ...api.Call) error {
	cfg := api.Config{Title: "t", Version: "1.0", Calls: calls}
	guarded(&cfg)
	_, err := api.New(cfg)
	return err
}

type repeatable struct{ Repeat api.Once }

// An app's translator is never asked about nothing, and with nothing locked:
// one that breaks took the whole API with it.
func TestTranslatorCannotBlock(t *testing.T) {
	t.Parallel()
	n := 0
	e := small(t, func(c *api.Config) {
		c.Translate = []func(error) *api.Error{func(err error) *api.Error {
			if err.Error() == "break" {
				panic("the translator breaks")
			}
			return nil
		}}
	}, one("POST", "/a", api.Do(func(context.Context, repeatable) (plain, error) {
		if n++; n == 2 {
			return plain{}, errors.New("break")
		}
		return plain{fmt.Sprint(n)}, nil
	})))
	if a := e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1"); a.status != 200 {
		t.Error(a.status, a.body)
	}
	if w := ask(e.api.Bare(), "POST", "/a", "", map[string]string{"Authorization": "x", "Idempotency-Key": "2"}); w.Code < 500 {
		t.Error(w.Code, w.Body)
	}
	done := make(chan answer, 1)
	go func() { done <- e.do(t, "POST", "/a", "", key, "Idempotency-Key: 3") }()
	select {
	case a := <-done:
		if a.body != `{"v":"3"}` {
			t.Error(a.status, a.body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nobody gets an answer any more")
	}
}

type once struct{ repeatable }

var nameTaken bool

func (once) Check(context.Context) error {
	if nameTaken {
		return api.Faulty("name", "repeated")
	}
	return nil
}
func (once) Codes() []api.Code { return nil }

// What the first try changed does not refuse its repeat, and a repeat needs no
// second place among the waiting.
func TestRepeatGetsTheFirstAnswer(t *testing.T) {
	t.Parallel()
	nameTaken = false // the test may run again
	c := one("POST", "/a", api.Do(func(context.Context, once) (plain, error) { nameTaken = true; return plain{"made"}, nil }))
	c.Hold = time.Second
	e := small(t, func(c *api.Config) { c.HoldsPerCaller = 1 }, c)
	for range 2 {
		if a := e.do(t, "POST", "/a", "", key, "Idempotency-Key: 1"); a.body != `{"v":"made"}` {
			t.Error(a.status, a.body)
		}
	}
	want(t, e.do(t, "POST", "/a", "", key, "Idempotency-Key: 2"), 400, "invalid_request", "name repeated")
}

type tagless struct {
	N int `json:"n"`
}

func (tagless) Tag() string { panic("no tag") }

// A panic after the handler returned sends no cookie of the answer that did
// not come about; one after the answer began breaks it off.
func TestLatePanics(t *testing.T) {
	t.Parallel()
	e := small(t, nil,
		one("GET", "/a", api.Do(func(ctx context.Context, _ none) (tagless, error) {
			return tagless{}, api.SetCookie(ctx, &http.Cookie{Name: "a", Value: "b"})
		})),
		api.Call{Name: "x.shell", Method: "GET", Path: "/b", Needs: api.SignedIn, About: "x", Handle: api.Do(func(context.Context, none) (api.Socket, error) {
			return func(w http.ResponseWriter, _ *http.Request) {
				_ = http.NewResponseController(w).Flush()
				panic("the app's library breaks")
			}, nil
		})})
	if a := e.do(t, "GET", "/a", "", key); a.status != 500 || a.head.Get("Set-Cookie") != "" {
		t.Error(a.status, a.head)
	}
	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Error("the answer that had begun was not broken off:", p)
		}
	}()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/b", http.NoBody)
	r.Header.Set("Authorization", "x")
	r.Header.Set("Connection", "Upgrade")
	e.api.Bare().ServeHTTP(w, r)
	t.Error("a second answer behind the first:", w.Body)
}

type (
	judgeA struct{}
	judgeB struct{}
	both   struct {
		judgeA
		judgeB
	}
	left    struct{ Repeat api.Once }
	right   struct{ Repeat api.Once }
	pointed string
	oddName struct {
		V string `json:"'v'"`
	}
	unixTime struct {
		At time.Time `json:"at,format:unix"`
	}
)

func (judgeA) Check(context.Context) error { return api.Faulty("a", "malformed") }
func (judgeA) Codes() []api.Code           { return nil }
func (judgeB) Check(context.Context) error { return api.Faulty("b", "malformed") }
func (judgeB) Codes() []api.Code           { return nil }

func (b both) Check(ctx context.Context) error {
	if err := b.judgeB.Check(ctx); err != nil {
		return err
	}
	return b.judgeA.Check(ctx)
}
func (both) Codes() []api.Code { return nil }

func (p *pointed) MarshalText() ([]byte, error) { return []byte(*p), nil }
func (p *pointed) UnmarshalText(b []byte) error { *p = pointed(b); return nil }

func nothing[In any](context.Context, In) (api.None, error) { return api.None{}, nil }

// Whatever would be left out in silence, or be another thing than described,
// stops the start.
func TestStartRefusesWhatWouldBeIgnored(t *testing.T) {
	t.Parallel()
	stream := one("GET", "/a", api.Do(func(context.Context, none) (api.Stream[int], error) { return nil, nil }))
	stream.Status = 201
	k1 := api.Code{Name: "k", Status: 409, About: "x", Values: map[string]string{"v": "string"}}
	k2 := k1
	k2.Values = map[string]string{"v": "integer"}
	first, second := one("GET", "/a", api.Do(nothing[none])), one("POST", "/a", api.Do(nothing[none]))
	first.Codes, second.Codes = []api.Code{k1}, []api.Code{k2}
	type after struct {
		At api.After `query:"after,optional"`
	}
	for what, calls := range map[string][]api.Call{
		"two checks, of which none runs": {one("POST", "/a", api.Do(nothing[struct {
			judgeA
			judgeB
		}]))},
		"two parts, of which none counts": {one("POST", "/a", api.Do(nothing[struct {
			left
			right
		}]))},
		"text only through a pointer": {one("POST", "/a", api.Do(nothing[struct {
			V pointed `query:"v"`
		}]))},
		"a pointer to a pointer": {one("POST", "/a", api.Do(nothing[struct {
			V **int `query:"v"`
		}]))},
		"a limit on a time": {one("POST", "/a", api.Do(nothing[struct {
			V time.Time `query:"v" max:"20"`
		}]))},
		"a limit on a word": {one("POST", "/a", api.Do(nothing[struct {
			V Language `query:"v" max:"2"`
		}]))},
		"a name in quotes":                 {one("POST", "/a", api.Do(nothing[struct{ Body oddName }]))},
		"a form nobody describes":          {one("POST", "/a", api.Do(nothing[struct{ Body unixTime }]))},
		"a status the stream never has":    {stream},
		"one code with two kinds of value": {first, second},
		"two places for one part":          {one("GET", "/a", api.Do(func(context.Context, after) (api.Stream[int], error) { return nil, nil }))},
	} {
		if starts(calls...) == nil {
			t.Error("it starts with", what)
		}
	}
	e := small(t, nil, one("POST", "/a", api.Do(nothing[struct{ both }])))
	want(t, e.do(t, "POST", "/a", "", key), 400, "invalid_request", "b malformed")
}

type shutter struct {
	io.Reader
	shut bool
}

func (s *shutter) Close() error { s.shut = true; return nil }

// A file nobody gets any more is closed.
func TestRefusedFileIsClosed(t *testing.T) {
	t.Parallel()
	ctx, end := context.WithCancel(t.Context())
	content := &shutter{Reader: strings.NewReader("a")}
	c := one("GET", "/a", api.Do(func(context.Context, none) (api.File, error) { end(); return api.File{Content: content}, nil }))
	c.Types = []string{"text/csv"}
	e := small(t, func(c *api.Config) {
		c.Guard = func(*http.Request, string) (*api.Who, error) { return &api.Who{Context: ctx, ID: "1", Name: "a"}, nil }
	}, c)
	if a := e.do(t, "GET", "/a", "", key); a.status != 401 || !content.shut {
		t.Error(a.status, "closed:", content.shut)
	}
}

// A hundred faults are enough, also when the handler finds them.
func TestHandlersFaultsAreBounded(t *testing.T) {
	t.Parallel()
	e := small(t, nil, one("GET", "/a", api.Do(func(context.Context, none) (api.None, error) {
		err := api.Faulty("x", "malformed")
		for range 500 {
			err.Fields = append(err.Fields, err.Fields[0])
		}
		return api.None{}, err
	})))
	if a := e.do(t, "GET", "/a", "", key); len(a.Fields) != 100 {
		t.Error(len(a.Fields), "faults")
	}
}

// When the server stops, work without a caller gets a last moment and no ten
// minutes.
func TestOnceEndsWithTheServer(t *testing.T) {
	t.Parallel()
	began, ended := make(chan struct{}), make(chan struct{})
	e := small(t, nil, one("POST", "/a", api.Do(func(ctx context.Context, _ repeatable) (api.None, error) {
		close(began)
		<-ctx.Done()
		close(ended)
		return api.None{}, ctx.Err()
	})))
	go func() {
		_ = ask(e.api.Bare(), "POST", "/a", "", map[string]string{"Authorization": "x", "Idempotency-Key": "1"})
	}()
	<-began
	stopped := time.Now()
	e.api.Stop()
	select {
	case <-ended:
		if took := time.Since(stopped); took < 3*time.Second {
			t.Error("cut off after", took)
		}
	case <-time.After(15 * time.Second):
		t.Error("it goes on")
	}
}

func TestCompareWordsAndQueries(t *testing.T) {
	t.Parallel()
	text := describe(t, 0, api.Do(nothing[struct {
		V string `query:"v"`
	}]))
	words := describe(t, 0, api.Do(nothing[struct {
		V Language `query:"v"`
	}]))
	if d, err := api.Compare(text, words); err != nil || len(d.Breaks) == 0 {
		t.Error("from any text to some words:", d, err)
	}
	if d, err := api.Compare(words, text); err != nil || len(d.Breaks) != 0 || len(d.Adds) == 0 {
		t.Error("from some words to any text:", d, err)
	}
	visit := func(h api.Handler) []byte {
		a, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{{Name: "x.back", Method: "GET", Path: "/a", Needs: api.Public, About: "x", Handle: h}}})
		if err != nil {
			t.Fatal(err)
		}
		return a.Describe()
	}
	open := visit(api.Do(func(context.Context, struct{ Q api.AnyQuery }) (api.Redirect, error) { return "/", nil }))
	strict := visit(api.Do(func(context.Context, none) (api.Redirect, error) { return "/", nil }))
	if d, err := api.Compare(open, strict); err != nil || len(d.Breaks) == 0 {
		t.Error("from any query to none:", d, err)
	}
	if r, err := api.Reference(open); err != nil || !strings.Contains(string(r), "- takes any query") {
		t.Error("the reference does not say it:", err)
	}
}

// Every answer says whose it is, and a request meant for somebody else is
// refused before anything is done. Without the header nothing changes.
func TestMeantForSomebodyElse(t *testing.T) {
	t.Parallel()
	e := start(t)
	ann, bob := "Cookie: session=s1", "Cookie: session=s2"
	a := e.do(t, "GET", "/api/me", "", ann)
	if a.head.Get("Api-Caller") != "person:1" {
		t.Error(a.head)
	}
	order := func(heads ...string) answer {
		return e.do(t, "POST", "/api/orders", tea, append(heads, "Sec-Fetch-Site: same-origin")...)
	}
	want(t, order(bob, "Api-Caller: person:1"), 409, "other_caller")
	want(t, order(ann, "Api-Caller: person:1", "Api-Caller: person:2"), 409, "other_caller")
	if e.count() != 0 {
		t.Error(e.count(), "orders in the wrong name")
	}
	for _, heads := range [][]string{{ann, "Api-Caller: person:1"}, {bob}, {full}} {
		if a := order(heads...); a.status != 201 {
			t.Error(heads, a.status, a.body)
		}
	}
	if a := e.do(t, "GET", "/api/health", "", ann); a.head.Get("Api-Caller") != "" {
		t.Error("an open call says who asks:", a.head)
	}
	bad := small(t, func(c *api.Config) {
		c.Guard = func(*http.Request, string) (*api.Who, error) {
			return &api.Who{Context: context.Background(), ID: "a\r\nb", Name: "x"}, nil
		}
	}, one("GET", "/a", api.Do(nothing[none])))
	want(t, bad.do(t, "GET", "/a", "", key), 500, "internal_error")
}
