package messages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/settings"
	"github.com/cplieger/go/process/problem"
)

// chat is a service that writes down what it gets.
type chat struct {
	*httptest.Server
	mu     sync.Mutex
	heard  []string
	status int
	after  string        // Retry-After
	hold   chan struct{} // answers only when it is closed
}

func newChat(t *testing.T) *chat {
	t.Helper()
	c := &chat{status: 200}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Errorf("no JSON: %s", raw)
		}
		text, _ := m["m"].(string)
		c.mu.Lock()
		c.heard = append(c.heard, text)
		status, after, hold := c.status, c.after, c.hold
		c.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if after != "" {
			w.Header().Set("Retry-After", after)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *chat) answers(status int, after string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status, c.after = status, after
}

func (c *chat) way(id string) MessageWay {
	return MessageWay{
		ID: id, Name: "Chat " + id, On: true, Address: settings.NewSecret(c.URL + "/hooks/hunter2"), Which: Wish{Choice: "all", Kinds: []string{}}, Over: true,
		Body: `{"m": "{title}|{text}|{level}|{priority}|{link}|{state}"}`,
	}
}

// ways saves the ways out.
func (w *world) ways(all ...MessageWay) {
	w.t.Helper()
	now, err := w.cfg.Ways.Section.Read(w.t.Context(), w.store.DB)
	if err == nil {
		_, err = w.cfg.Ways.Section.Save(w.t.Context(), w.store.DB, settings.Save{By: "ann", Tag: now.Tag}, MessageWays{To: all})
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

// goes lets some time pass, sends what is due and gives what each chat heard
// since the last time.
func (w *world) goes(after time.Duration, want int, all ...*chat) []string {
	w.t.Helper()
	w.later(after)
	for range 3 { // a row that was busy is looked at again
		if _, err := w.outRound(w.t.Context()); err != nil {
			w.t.Fatal(err)
		}
		end := time.Now().Add(5 * time.Second)
		for w.isSending() && time.Now().Before(end) {
			time.Sleep(time.Millisecond)
		}
	}
	var heard []string
	for _, c := range all {
		c.mu.Lock()
		heard = append(heard, c.heard...)
		c.heard = nil
		c.mu.Unlock()
	}
	if len(heard) != want {
		w.t.Fatalf("heard %d, want %d: %q\n%s", len(heard), want, heard, w.logs)
	}
	return heard
}

func (m *Messages) isSending() bool {
	time.Sleep(5 * time.Millisecond) // the rows have begun by then
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sending) > 0
}

func (w *world) settle(kind, subject string) {
	w.t.Helper()
	w.told(w.store.DB.Update(w.t.Context(), func(tx *bolttable.Tx) error { return w.Settle(tx, kind, subject) }))
}

func TestWayHearsBeginAndEnd(t *testing.T) {
	w, c, short := newWorld(t), newChat(t), newChat(t)
	brief := short.way("b")
	brief.Which, brief.Over = Wish{Choice: "own", Kinds: []string{"main_fails"}}, false
	off := c.way("c")
	off.On = false
	w.ways(c.way("a"), brief, off)

	w.raise(fails(1))
	w.raise(fails(1)) // the newest alone
	w.raise(Message{Kind: "chatter", To: "/"})
	w.raise(Message{Kind: "signed_in", To: "/account", Person: ann}) // hers alone
	w.raise(Message{Kind: "added", Subject: "x", To: "/x", Values: map[string]any{"name": "<!channel>", "who": "@everyone"}})
	w.settle("nothing", "at all")
	w.ask(ann, "POST", "/api/messages/seen", map[string]any{"ids": []uint64{w.list(ann).Items[0].ID, w.list(ann).Items[1].ID}}, nil)
	w.goes(wait/2, 0, c, short)
	got := w.goes(wait/2, 2, c)
	slices.Sort(got)
	if got[0] != "A main branch fails.|repo 1 fails on main.|urgent|5|https://app.example.org/items/1|raised" {
		t.Errorf("it says %q", got[0])
	}
	if !strings.HasPrefix(got[1], "Something happened.|\u2039!channel\u203a was added by @\u2060everyone.|ordinary|3|") {
		t.Errorf("it says %q", got[1])
	}
	w.goes(0, 1, short)

	w.settle("main_fails", "repo 1")
	w.settle("main_fails", "repo 1")
	if got := w.goes(0, 1, c, short)[0]; got != "Over: A main branch fails.|Over: repo 1 fails on main.|urgent|3|https://app.example.org/items/1|over" {
		t.Errorf("the end says %q", got)
	}
	w.goes(time.Hour, 0, c, short)

	w.raise(fails(2)) // over before anybody heard of it
	w.settle("main_fails", "repo 2")
	w.goes(time.Hour, 0, c, short)

	w.raise(fails(3)) // it begins again before its end went out
	w.goes(wait, 2, c, short)
	w.settle("main_fails", "repo 3")
	w.raise(fails(3))
	w.goes(wait, 2, c, short)
}

func TestWayIsAskedAgain(t *testing.T) {
	w, c, other := newWorld(t), newChat(t), newChat(t)
	w.ways(c.way("a"), other.way("b"))
	state := func() MessageWayState {
		var all MessageWayStates
		if code := w.ask(ann, "GET", "/api/messages/ways", nil, &all); code != 200 || len(all.Items) != 2 || all.Items[0].Last == nil || len(all.Offered) != 3 {
			t.Fatalf("%d %+v", code, all)
		}
		return all.Items[0]
	}
	c.answers(503, "")
	w.raise(fails(1))
	w.goes(wait, 2, c, other)
	if s := state(); s.Last.Taken || s.Last.Code != "their_fault" || s.Last.Status != 503 || !strings.HasPrefix(s.Host, "127.0.0.1:") || s.Unencrypted {
		t.Errorf("after a fault: %+v %+v", s, s.Last)
	}
	w.goes(9*time.Second, 0, c, other)
	w.goes(time.Second, 1, c, other)
	w.goes(time.Minute, 1, c, other)
	w.goes(10*time.Minute, 1, c, other)
	w.goes(time.Hour, 0, c, other) // it was tried often enough

	c.answers(429, "120")
	w.raise(fails(2))
	w.goes(wait, 2, c, other)
	w.goes(119*time.Second, 0, c, other)
	c.answers(200, "")
	w.goes(time.Second, 1, c, other)
	if s := state(); !s.Last.Taken || s.Last.Code != "" {
		t.Errorf("after all: %+v", s.Last)
	}

	c.answers(401, "")
	w.raise(fails(3))
	w.goes(wait, 2, c, other)
	w.goes(time.Hour, 0, c, other)
	w.settle("main_fails", "repo 3") // c never heard of it
	w.goes(0, 1, other)
	w.goes(0, 0, c)
	if log := w.logs.String(); strings.Contains(log, "hunter2") || !strings.Contains(log, "Chat a") {
		t.Errorf("the log says %s", log)
	}
	if code := w.ask(cat, "GET", "/api/messages/ways", nil, nil); code != 403 {
		t.Errorf("somebody without the right reads the ways: %d", code)
	}
}

// A slow service holds up nobody but itself, and a stop in the middle loses
// neither the message nor its end.
func TestWaySlowAndStopped(t *testing.T) {
	w, slow, quick := newWorld(t), newChat(t), newChat(t)
	slow.hold = make(chan struct{})
	w.ways(slow.way("a"), quick.way("b"))
	w.raise(fails(1))
	w.later(wait)
	ctx, stop := context.WithCancel(t.Context())
	round := func(want int, c *chat) {
		t.Helper()
		if _, err := w.outRound(ctx); err != nil {
			t.Fatal(err)
		}
		end := time.Now().Add(5 * time.Second)
		for got := 0; got < want; {
			if time.Now().After(end) {
				t.Fatalf("heard %d, want %d", got, want)
			}
			time.Sleep(time.Millisecond)
			c.mu.Lock()
			got = len(c.heard)
			c.mu.Unlock()
		}
	}
	round(1, quick)
	round(1, slow)
	w.raise(fails(2))
	w.later(wait)
	round(2, quick) // while the slow one still thinks
	for w.busy("b") {
	}
	stop() // the app ends now
	close(slow.hold)
	for w.isSending() {
	}
	slow.mu.Lock()
	slow.hold, slow.heard, quick.heard = nil, nil, nil
	slow.mu.Unlock()

	w.open(w.kept) // and starts again
	w.goes(time.Minute, 2, slow)
	w.settle("main_fails", "repo 1")
	w.settle("main_fails", "repo 2")
	w.goes(0, 4, slow, quick)
}

func TestWayManyBecomeOne(t *testing.T) {
	w, c := newWorld(t), newChat(t)
	w.ways(c.way("a"))
	for i := range 9 {
		w.raise(fails(i))
	}
	got := w.goes(wait, 6, c)
	if n := len(slices.DeleteFunc(got, func(s string) bool { return !strings.HasPrefix(s, "Trial|There are more.|") })); n != 1 {
		t.Errorf("%d say that there are more: %q", n, got)
	}
}

func TestWaySettings(t *testing.T) {
	w, c := newWorld(t), newChat(t)
	try := func(all ...MessageWay) (faults string) {
		_, err := w.cfg.Ways.Section.Try(t.Context(), w.store.DB, settings.Save{By: "ann"}, MessageWays{To: all})
		if err != nil {
			faults = err.Error()
		}
		return faults
	}
	heard := func(want int) {
		t.Helper()
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.heard) != want || want > 0 && !strings.HasPrefix(c.heard[0], "Trial|It works.|") {
			t.Errorf("heard %q, want %d", c.heard, want)
		}
		c.heard = nil
	}
	a, b := c.way("a"), c.way("b")
	if f := try(a, b); f != "" {
		t.Error(f)
	}
	heard(2)
	w.ways(a, b)
	heard(0) // a save says nothing
	if f := try(a, b); f != "" {
		t.Error(f)
	}
	heard(2) // nothing is new: all of them
	b.Header = "X-Key: 1"
	if f := try(a, b); f != "" {
		t.Error(f)
	}
	heard(1)
	for status, want := range map[int]string{401: "to[1].address way_key_refused", 404: "to[1].address way_not_found", 400: "to[1].body way_refused"} {
		c.answers(status, "")
		if f := try(a, b); !strings.Contains(f, want) {
			t.Errorf("%d: %q, want %s", status, f, want)
		}
		heard(1)
	}
	b.Key, b.Header = settings.NewSecret("hunter2"), "X-Key: {key}"
	c.answers(403, "")
	if f := try(a, b); !strings.Contains(f, "to[1].key way_key_refused") {
		t.Errorf("a key that is refused: %q", f)
	}
	heard(1)
	wrong := c.way("c")
	wrong.Body, wrong.Which = `{"m": "{tittle}"}`, Wish{Choice: "own", Kinds: []string{"signed_in", "main_fails"}}
	if f := try(wrong); !strings.Contains(f, "to[0].body way_unknown_name") || !strings.Contains(f, "to[0].which.kinds[0] not_allowed") || strings.Contains(f, "kinds[1]") {
		t.Errorf("a wrong one: %q", f)
	}
	heard(0)

	// What went wrong with an address is not said of the next one.
	w.raise(fails(1))
	w.goes(wait, 2, c)
	b = c.way("b")
	b.Address = settings.NewSecret(c.URL + "/other")
	w.ways(a, b)
	var all MessageWayStates
	if w.ask(ann, "GET", "/api/messages/ways", nil, &all); all.Items[0].Last == nil || all.Items[1].Last != nil {
		t.Errorf("the last results are %+v, log %s", all.Items, w.logs)
	}
	var ready MessageReadyMade
	if w.ask(ann, "GET", "/api/messages/ready-made", nil, &ready); len(ready.Items) < 8 || !slices.Contains(ready.Names, "{title}") {
		t.Errorf("ready-made: %+v", ready)
	}
}

func TestProblemsAreMessages(t *testing.T) {
	kinds := OfProblems("repos.read", problem.ProblemKind{Code: "key_refused", About: "A site refuses the key.", Grave: true}, problem.ProblemKind{Code: "slow", About: "It is slow."})
	if kinds[0].Name != "problem.key_refused" || kinds[0].Level != Urgent || kinds[1].Level != Important {
		t.Fatalf("%+v", kinds)
	}
	w, c := newWorld(t), newChat(t)
	w.Messages.cfg.Kinds = kinds
	w.ways(c.way("a"))
	open := w.Problem("/problems")
	open(problem.Problem{Code: "key_refused", ID: "7", Values: map[string]string{"site": "nyaa", "by": "ann"}}, true)
	if got := w.goes(wait, 1, c)[0]; got != "A site refuses the key.|A site refuses the key. \u00b7 ann, nyaa|urgent|5|https://app.example.org/problems|raised" {
		t.Errorf("it says %q", got)
	}
	open(problem.Problem{Code: "key_refused", ID: "7"}, false)
	if got := w.goes(0, 1, c)[0]; !strings.HasPrefix(got, "Over: A site refuses the key.|") || w.list(ann).Total != 0 {
		t.Errorf("its end says %q", got)
	}
}

func TestWords(t *testing.T) {
	all, err := readWords([]byte(`{"en": {"a": "{n} is here", "a.name": "Something is here", "other": "Something"}, "de": {"a": "{n} ist da"}, "pt-BR": {"a": "{n} chegou"}, "x": {}}`))
	if err != nil {
		t.Fatal(err)
	}
	same := func(s string) string { return s }
	k := &Kind{Name: "a", About: "About it."}
	for lang, want := range map[string]string{"en": "7 is here", "de-AT": "7 ist da", "pt-br": "7 chegou", "fr": "7 is here", "": "7 is here"} {
		if _, got := say(all.in(lang), k, map[string]any{"n": 7}, same); got != want {
			t.Errorf("%s: %q, want %q", lang, got, want)
		}
	}
	for name, tt := range map[string]struct {
		of          map[string]string
		k           Kind
		values      map[string]any
		bare, whole string
	}{
		"a value is missing":    {all["en"], *k, nil, "Something is here", ""},
		"an unknown kind":       {all["en"], Kind{Name: "b", About: "B."}, nil, "Something", ""},
		"no file":               {nil, *k, map[string]any{"n": 7, "b": "x\ny"}, "About it.", "About it. \u00b7 b: x y, n: 7"},
		"no file and no values": {nil, *k, nil, "About it.", "About it."},
	} {
		if bare, whole := say(tt.of, &tt.k, tt.values, same); bare != tt.bare || whole != tt.whole {
			t.Errorf("%s: %q and %q, want %q and %q", name, bare, whole, tt.bare, tt.whole)
		}
	}
	if _, err := readWords([]byte(`{"en": 7}`)); err == nil {
		t.Error("another file was taken")
	}
}
