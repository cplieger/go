package trial

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/api"
)

func decode(t *testing.T, events []string) (out []api.ChangeMessage) {
	t.Helper()
	for _, e := range events {
		var m api.ChangeMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(e)), &m); err != nil {
			t.Fatal(e, err)
		}
		out = append(out, m)
	}
	return out
}

func TestChanges(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.first = func() {
		e.Staff.Changed("7") // nothing for this caller
		if a := e.do(t, "PUT", "/api/titles/3", good, full, `If-Match: "1"`); a.status != 200 {
			t.Error(a.status, a.body)
		}
		e.Titles.Changed("3", "4") // 3 is told once
	}
	got := decode(t, e.events(t, "/api/changes", 3, read))
	want := []api.ChangeMessage{{What: "ready", App: "v0.9", API: "1.3"}, {What: "changed", Kind: "titles", ID: "3"}, {What: "changed", Kind: "titles", ID: "4"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%v\nwant %v", got, want)
	}
	if a := e.do(t, "GET", "/api/changes", ""); a.status != 401 {
		t.Error("a stranger listens:", a.status)
	}
}

// Many things at once are one message, and a kind that never comes to rest is
// told less and less often: a first scan must not make an open page read its
// list four times a second. The clock is not the real one, so a busy machine
// changes nothing.
func TestManyChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := NewApp(1)
		a.Keys = map[string]*api.Who{"read": {ID: "key:2", Name: "reader", Holds: []string{"titles.read"}}}
		h, err := api.New(a.Config())
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var sender sync.WaitGroup
		defer sender.Wait()
		defer stop()
		sender.Go(func() {
			for i := 0; ctx.Err() == nil; i++ {
				time.Sleep(2 * time.Millisecond)
				a.Titles.Changed(strconv.Itoa(i))
			}
		})
		w := &listening{ResponseRecorder: httptest.NewRecorder(), began: time.Now(), want: 5, stop: stop}
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/changes", http.NoBody)
		r.Header.Set("Authorization", "Bearer read")
		h.Bare().ServeHTTP(w, r)
		got := decode(t, w.events)
		for i, least := range []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second} {
			if i >= len(got) || w.at[i] < least || w.at[i] > least+100*time.Millisecond || i > 0 && (got[i].ID != "" || got[i].Kind != "titles") {
				t.Fatalf("%v at %v", got, w.at)
			}
		}
	})
}

// listening notes when each message comes, and leaves after some.
type listening struct {
	*httptest.ResponseRecorder
	began  time.Time
	events []string
	at     []time.Duration
	want   int
	stop   func()
}

func (l *listening) Write(b []byte) (int, error) {
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			l.events, l.at = append(l.events, v), append(l.at, time.Since(l.began))
		}
	}
	if len(l.events) >= l.want {
		l.stop()
	}
	return len(b), nil
}

// After Restart, and after every break, ready comes again.
func TestReadyAfterRestart(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.first = e.Changes.Restart
	began := time.Now()
	if got := e.events(t, "/api/changes", 2, read); len(got) != 1 || time.Since(began) > 2*time.Second {
		t.Errorf("the line did not end: %v after %v", got, time.Since(began))
	}
	if got := decode(t, e.events(t, "/api/changes", 1, read)); got[0].What != "ready" {
		t.Error(got)
	}
}

func TestMistakesWithChanges(t *testing.T) {
	t.Parallel()
	for what, change := range map[string]func(*App, *api.Config){
		"a call that shows an unknown kind": func(_ *App, c *api.Config) { c.Calls[0].Shows = []string{"films"} },
		"a kind twice":                      func(a *App, _ *api.Config) { a.Changes.Kind("titles", "titles.read") },
		"a kind with an unknown permission": func(a *App, _ *api.Config) { a.Changes.Kind("films", "films.read") },
		"fresh for every key": func(_ *App, c *api.Config) {
			c.Permissions = append(c.Permissions, api.Permission{Name: "x", About: "x", Fresh: true})
		},
	} {
		a := NewApp(0)
		cfg := a.Config()
		change(a, &cfg)
		if _, err := api.New(cfg); err == nil {
			t.Error("it starts with", what)
		}
	}
}
