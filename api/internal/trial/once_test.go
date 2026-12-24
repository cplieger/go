package trial

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

func (e *env) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.orders }

const tea = `{"what":"tea"}`

// The same request again gets the first answer, also while the first still
// runs; another caller, another value and no value are orders of their own.
func TestOnce(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.OrderTakes = 200 * time.Millisecond
	one := "Idempotency-Key: one"
	var same sync.WaitGroup
	for range 3 { // two of them wait, as many as one caller may
		same.Go(func() {
			if a := e.do(t, "POST", "/api/orders", tea, full, one); a.status != 201 || a.body != `{"number":1}` {
				t.Error(a.status, a.body)
			}
		})
	}
	same.Wait()
	for _, c := range []struct {
		what, body string
		heads      []string
		status     int
		says       string
	}{
		{"later again", tea, []string{full, one}, 201, `{"number":1}`},
		{"with the session", tea, []string{"Cookie: session=s1", "Sec-Fetch-Site: same-origin", one}, 201, `{"number":2}`},
		{"another value", tea, []string{full, "Idempotency-Key: two"}, 201, `{"number":3}`},
		{"without a value", tea, []string{full}, 201, `{"number":4}`},
		{"and once more", tea, []string{full}, 201, `{"number":5}`},
		{"another request", `{"what":"milk"}`, []string{full, one}, 422, "repeat_differs"},
		{"an unusable value", tea, []string{full, "Idempotency-Key: a b"}, 400, "header.Idempotency-Key"},
		{"two values", tea, []string{full, one, "Idempotency-Key: two"}, 400, "header.Idempotency-Key"},
		{"a wrong body is not remembered", `{}`, []string{full, "Idempotency-Key: three"}, 400, "invalid_request"},
		{"so it can be corrected", tea, []string{full, "Idempotency-Key: three"}, 201, `{"number":6}`},
		{"nobody", tea, []string{one}, 401, "sign_in_needed"},
	} {
		if a := e.do(t, "POST", "/api/orders", c.body, c.heads...); a.status != c.status || !strings.Contains(a.body, c.says) {
			t.Errorf("%s: %d %s, want %d %s", c.what, a.status, a.body, c.status, c.says)
		}
	}
}

// A phone that loses its line: the work goes on, and the repeat gets its
// result.
func TestOnceAfterTheLineBroke(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.OrderTakes = 400 * time.Millisecond
	ctx, leave := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer leave()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.url+"/api/orders", bytes.NewReader([]byte(tea)))
	for _, h := range []string{full, "Content-Type: application/json", "Idempotency-Key: one"} {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err == nil {
		res.Body.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("the line did not break:", err)
	}
	if a := e.do(t, "POST", "/api/orders", tea, full, "Idempotency-Key: one"); a.status != 201 || a.body != `{"number":1}` || e.count() != 1 {
		t.Error(a.status, a.body, e.count(), "orders")
	}
}

// What went wrong is not tried again behind the caller's back either: nobody
// knows how far it came.
func TestOnceThatFailed(t *testing.T) {
	t.Parallel()
	e := start(t)
	for _, what := range []string{"gold", "poison"} {
		before := e.count()
		for range 2 {
			if a := e.do(t, "POST", "/api/orders", fmt.Sprintf(`{"what":%q}`, what), full, "Idempotency-Key: "+what); a.status != 500 || a.Code != "internal_error" {
				t.Error(what, a.status, a.body)
			}
		}
		if n := e.count() - before; n != 1 {
			t.Error(what, "ran", n, "times")
		}
	}
}

// Nothing is forgotten early to make room: that order would run again. One
// caller's room is not another's.
func TestOnceIsBounded(t *testing.T) {
	t.Parallel()
	e := start(t)
	order := func(value string, who ...string) string {
		return e.do(t, "POST", "/api/orders", tea, append(who, "Idempotency-Key: "+value)...).body
	}
	ann := []string{"Cookie: session=s1", "Sec-Fetch-Site: same-origin"}
	first := order("v0", full)
	var all sync.WaitGroup
	for part := range 10 {
		all.Go(func() {
			for i := part * 100; i < part*100+100; i++ {
				order(fmt.Sprint("v", i), full)
			}
		})
	}
	all.Wait()
	if s := order("one-more", full); !strings.Contains(s, "too_many_repeatable") {
		t.Error("nothing bounds it:", s)
	}
	if order("v0", full) != first || e.count() != 1000 {
		t.Error("forgotten too early:", e.count(), "orders")
	}
	if s := order("hers", ann...); !strings.Contains(s, "number") {
		t.Error("another caller has no room:", s)
	}
}

func TestOnceMistakes(t *testing.T) {
	t.Parallel()
	type with struct{ Repeat api.Once }
	nothing := func(context.Context, with) (api.None, error) { return api.None{}, nil }
	for what, c := range map[string]api.Call{
		"a read":        one("GET", "/a", api.Do(nothing)),
		"a public call": {Name: "x.post", Method: "POST", Path: "/a", Needs: api.Public, About: "x", Handle: api.Do(nothing)},
		"a file":        {Name: "x.post", Method: "POST", Path: "/a", Needs: api.SignedIn, About: "x", Types: []string{"text/csv"}, Handle: api.Do(func(context.Context, with) (api.File, error) { return api.File{}, nil })},
	} {
		if _, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{c}, Guard: func(*http.Request, string) (*api.Who, error) { return nil, nil }}); err == nil || !strings.Contains(err.Error(), "Once") {
			t.Errorf("%s: %v", what, err)
		}
	}
	e := small(t, nil, one("POST", "/a", api.Do(func(ctx context.Context, _ with) (api.None, error) {
		return api.None{}, api.SetCookie(ctx, &http.Cookie{Name: "a", Value: "b"})
	})))
	if a := e.do(t, "POST", "/a", "", key, "Idempotency-Key: one"); a.status != 500 || a.head.Get("Set-Cookie") != "" {
		t.Error("a cookie the repeat would lack:", a.status)
	}
}
