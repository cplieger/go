package trial

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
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
	time.AfterFunc(300*time.Millisecond, func() {
		e.Staff.Changed("7") // nothing for this caller
		if a := e.do(t, "PUT", "/api/titles/3", good, full, `If-Match: "1"`); a.status != 200 {
			t.Error(a.status, a.body)
		}
		e.Titles.Changed("3", "4") // 3 is told once
	})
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
// list four times a second.
func TestManyChanges(t *testing.T) {
	t.Parallel()
	e := start(t)
	stop := make(chan struct{})
	time.AfterFunc(200*time.Millisecond, func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
				e.Titles.Changed(strconv.Itoa(i))
			}
		}
	})
	began := time.Now()
	got := decode(t, e.events(t, "/api/changes", 5, read))
	close(stop)
	took := time.Since(began)
	for _, m := range got[1:] {
		if m.ID != "" || m.Kind != "titles" {
			t.Errorf("%v", got)
			break
		}
	}
	if took < 2*time.Second { // 0.2 + 0.25 + 0.5 + 1 + ...
		t.Errorf("four messages in %v", took)
	}
}

// After Restart, and after every break, ready comes again.
func TestReadyAfterRestart(t *testing.T) {
	t.Parallel()
	e := start(t)
	time.AfterFunc(200*time.Millisecond, e.Changes.Restart)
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
