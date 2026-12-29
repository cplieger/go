package httpwiretest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// noteFault is one mistake an app can make with a repeated save.
type noteFault string

const (
	forgetsTheMark     noteFault = "the handler hands over no mark"
	marksByContent     noteFault = "the store compares the content and asks for no mark"
	marksAnyOld        noteFault = "the store knows any earlier change, not only the newest"
	losesTheKey        noteFault = "the app starts with another sealing key"
	keepsTheTag        noteFault = "a save with nothing new keeps the tag"
	tagsByContent      noteFault = "the tag is made of the content"
	tagsFromOne        noteFault = "each new thing's tags count from one"
	savesTheRestAgain  noteFault = "the handler saves its own part again on a repeat"
	answersTheFirstTag noteFault = "a repeat answers another tag than the thing has"
	answersNoTag       noteFault = "a repeat answers no tag"
	staleBeforeRight   noteFault = "a stale tag is refused before the caller's right is looked at"
	repeatBeforeRight  noteFault = "a repeat is known before the caller's right is looked at"
	deletesAnyTag      noteFault = "a DELETE compares no tag"
	goneIsStale        noteFault = "a DELETE of what is not there is stale_version"
	keepsNothing       noteFault = "a write under a key keeps no answer"
	keepsInMemory      noteFault = "the kept answers end with the app"
	findsNothing       noteFault = "the store finds no kept answer before a run"
)

type (
	noteParams struct {
		ID jobID `json:"id"`
	}
	noteBody struct {
		Text  jobID `json:"text"`
		Label jobID `json:"label"`
	}
	noteAnswer struct {
		Text jobID `json:"text"`
		Tag  jobID `json:"tag"`
	}
	noteMade struct {
		Tag jobID `json:"tag"`
	}
	labelBody struct {
		Label jobID `json:"label"`
	}

	note struct {
		text, tag  string
		from, mark string
		n          int
		past       map[string]string
	}

	// notes is an app's data: notes under a tag, and a label beside each
	// that another call writes too.
	notes struct {
		note   map[string]*note
		label  map[string]string
		added  int
		kept   *memStore
		gone   map[string]bool // accounts that lost their right
		fault  noteFault
		starts byte
		n      int
		mu     sync.Mutex
	}
)

func newNotes(fault noteFault) *notes {
	return &notes{note: map[string]*note{"a": {text: "old", tag: "t0"}}, label: map[string]string{"a": "old"}, gone: map[string]bool{}, kept: newMemStore(), fault: fault}
}

func (s *notes) nextTag(n *note, text string) string {
	s.n++
	n.n++
	switch {
	case s.fault == keepsTheTag && text == n.text:
		return n.tag
	case s.fault == tagsByContent:
		return "c-" + text
	case s.fault == tagsFromOne:
		return "v" + strconv.Itoa(n.n)
	}
	return "t" + strconv.Itoa(s.n)
}

func (s *notes) save(ctx context.Context, c httpwire.Call[noteParams, none, noteBody, none]) (noteMade, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, text, mark := string(c.Params.ID), string(c.Body.Text), httpwire.Attempt(ctx)
	lost := s.gone[account(ctx)]
	if lost && s.fault == staleBeforeRight {
		return noteMade{}, &httpwire.Error{Code: "stale_version", Message: "changed since"}
	}
	if lost && s.fault != repeatBeforeRight {
		return noteMade{}, &httpwire.Error{Code: "note_forbidden", Message: "not yours"}
	}
	n := s.note[id]
	if n == nil {
		return noteMade{}, &httpwire.Error{Code: "note_missing", Message: "no such note"}
	}
	if s.fault == forgetsTheMark {
		mark = ""
	}
	if c.IfMatch != n.tag {
		known := mark != "" && n.from == c.IfMatch && n.mark == mark
		switch s.fault {
		case marksByContent:
			known = n.from == c.IfMatch && n.text == text
		case marksAnyOld:
			known = n.past[c.IfMatch] == mark
		}
		if !known {
			return noteMade{}, &httpwire.Error{Code: "stale_version", Message: "changed since"}
		}
		if s.fault == savesTheRestAgain {
			s.label[id] = string(c.Body.Label)
		}
		switch s.fault {
		case answersTheFirstTag:
			return noteMade{Tag: "t-first"}, nil
		case answersNoTag:
			return noteMade{}, nil
		}
		return noteMade{Tag: jobID(n.tag)}, nil
	}
	if n.past == nil {
		n.past = map[string]string{}
	}
	n.past[n.tag] = mark
	n.from, n.mark = n.tag, mark
	n.tag, n.text = s.nextTag(n, text), text
	s.label[id] = string(c.Body.Label)
	return noteMade{Tag: jobID(n.tag)}, nil
}

// add is a write under a key, which keeps its answer as it takes effect.
func (s *notes) add(ctx context.Context, _ httpwire.Call[none, none, labelBody, none]) (labelBody, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.added++
	made := labelBody{Label: jobID("n" + strconv.Itoa(s.added))}
	if c, ok := httpwire.Idempotency(ctx); ok && s.fault != keepsNothing {
		if ans, kept, _ := httpwire.KeepAnswer(ctx, made, nil); kept {
			_, _, _ = s.kept.Confirm(ctx, c.Key, ans, true)
		}
	}
	return made, nil
}

func (s *notes) remove(_ context.Context, c httpwire.Call[noteParams, none, none, none]) (httpwire.None, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := string(c.Params.ID)
	n := s.note[id]
	switch {
	case n == nil && s.fault == goneIsStale:
		return httpwire.None{}, &httpwire.Error{Code: "stale_version", Message: "changed since"}
	case n == nil:
		return httpwire.None{}, &httpwire.Error{Code: "note_missing", Message: "no such note"}
	case n.tag != c.IfMatch && s.fault != deletesAnyTag:
		return httpwire.None{}, &httpwire.Error{Code: "stale_version", Message: "changed since"}
	}
	delete(s.note, id)
	return httpwire.None{}, nil
}

func (*notes) table(t testing.TB) *httpwire.Table {
	session := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
	row := func(name, method, path, summary string, codes ...errcode.Code) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: method, Path: path, Summary: summary, Description: summary + ".", Access: session, Params: reflect.TypeFor[noteParams](), Codes: codes}
	}
	get := row("notes.get", http.MethodGet, "/notes/{id}", "Read a note", "note_missing")
	get.Response = reflect.TypeFor[noteAnswer]()
	save := row("notes.save", http.MethodPut, "/notes/{id}", "Save a note", "note_missing", "note_forbidden")
	save.Request, save.Response, save.IfMatch = reflect.TypeFor[noteBody](), reflect.TypeFor[noteMade](), true
	remove := row("notes.delete", http.MethodDelete, "/notes/{id}", "Delete a note", "note_missing")
	remove.IfMatch, remove.Gone = true, "note_missing"
	restore := row("notes.remake", http.MethodPost, "/notes/{id}/remake", "Make a note anew")
	label := row("labels.get", http.MethodGet, "/labels/{id}", "Read a label")
	label.Response = reflect.TypeFor[labelBody]()
	setLabel := row("labels.write", http.MethodPost, "/labels/{id}/write", "Write a label")
	setLabel.Request = reflect.TypeFor[labelBody]()
	add := row("notes.add", http.MethodPost, "/notes/add", "Add a note")
	add.Params, add.Request, add.Response, add.Keyed = nil, reflect.TypeFor[labelBody](), reflect.TypeFor[labelBody](), true
	count := row("notes.count", http.MethodGet, "/count", "Count the notes")
	count.Params, count.Response = nil, reflect.TypeFor[labelBody]()
	return &httpwire.Table{
		Prefix: "/api", Catalog: newCatalog(t, map[errcode.Code]httpwire.Spec{
			"auth_required":  {Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true, PreLookup: true},
			"note_missing":   {Status: http.StatusNotFound, Remediation: "Read the notes.", NoEffect: true},
			"note_forbidden": {Status: http.StatusForbidden, Remediation: "Ask its owner.", NoEffect: true},
		}),
		Schemes:   []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		Endpoints: []httpwire.Endpoint{get, save, remove, restore, label, setLabel, add, count},
	}
}

// blind finds no kept answer before a run.
type blind struct{ *memStore }

func (blind) Load(context.Context, httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
}

func (s *notes) start(t testing.TB) *httpwire.API {
	t.Helper()
	if s.fault == keepsInMemory {
		s.kept = newMemStore()
	}
	var store httpwire.IdempotencyStore = s.kept
	if s.fault == findsNothing {
		store = blind{s.kept}
	}
	key := [32]byte{1}
	if s.starts++; s.fault == losesTheKey {
		key[0] = s.starts
	}
	tb := s.table(t)
	locked := func(f func()) (httpwire.None, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		f()
		return httpwire.None{}, nil
	}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("notes.get", func(_ context.Context, c httpwire.Call[noteParams, none, none, none]) (noteAnswer, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if n := s.note[string(c.Params.ID)]; n != nil {
				return noteAnswer{Text: jobID(n.text), Tag: jobID(n.tag)}, nil
			}
			return noteAnswer{}, &httpwire.Error{Code: "note_missing", Message: "no such note"}
		}),
		httpwire.Bind("notes.save", s.save),
		httpwire.Bind("notes.delete", s.remove),
		httpwire.Bind("notes.add", s.add),
		httpwire.Bind("notes.count", func(context.Context, httpwire.Call[none, none, none, none]) (labelBody, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return labelBody{Label: jobID(strconv.Itoa(s.added))}, nil
		}),
		httpwire.Bind("notes.remake", func(_ context.Context, c httpwire.Call[noteParams, none, none, none]) (httpwire.None, error) {
			return locked(func() {
				n := &note{text: "new"}
				n.tag = s.nextTag(n, "new")
				s.note[string(c.Params.ID)] = n
			})
		}),
		httpwire.Bind("labels.get", func(_ context.Context, c httpwire.Call[noteParams, none, none, none]) (labelBody, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return labelBody{Label: jobID(s.label[string(c.Params.ID)])}, nil
		}),
		httpwire.Bind("labels.write", func(_ context.Context, c httpwire.Call[noteParams, none, labelBody, none]) (httpwire.None, error) {
			return locked(func() { s.label[string(c.Params.ID)] = string(c.Body.Label) })
		}),
	}, httpwire.WithSchema(tableDoc(t, tb)), httpwire.WithGuard(fixtureGuard{}), httpwire.WithCursorOwner(fixtureOwner), httpwire.WithSealer(sealed.New(key)),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: store}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// rewrite is s's save of a note, or its DELETE, as Resend takes it.
func (s *notes) rewrite(t testing.TB, method string) *httpwiretest.Rewrite {
	send := func(method, target, body string) *http.Request {
		r := request(t, method, target, "session alice")
		if body != "" {
			b := httptest.NewRequestWithContext(r.Context(), method, target, strings.NewReader(body))
			b.Header = r.Header
			b.Header.Set("Content-Type", "application/json")
			r = b
		}
		return r
	}
	w := &httpwiretest.Rewrite{
		Start:  func() *httpwire.API { return s.start(t) },
		Write:  send(http.MethodPut, "/api/notes/a", `{"text":"x","label":"x"}`),
		Change: send(http.MethodPut, "/api/notes/a", `{"text":"y","label":"y"}`),
		Other:  as("session bob"),
		Reads:  []*http.Request{send(http.MethodGet, "/api/notes/a", ""), send(http.MethodGet, "/api/labels/a", "")},
		Beside: []*http.Request{send(http.MethodPost, "/api/labels/a/write", `{"label":"theirs"}`)},
		Remake: send(http.MethodPost, "/api/notes/a/remake", ""),
		Revoke: func() { s.gone["alice"] = true },
	}
	if method == http.MethodPost {
		w.Write, w.Change = send(method, "/api/notes/add", `{"label":"x"}`), send(method, "/api/notes/add", `{"label":"y"}`)
		w.Reads = append(w.Reads, send(http.MethodGet, "/api/count", ""))
	}
	if method == http.MethodDelete {
		s.n, s.note["a"].n = 7, 7 // the thing was saved before
		w.Write = send(http.MethodDelete, "/api/notes/a", "")
	}
	return w
}

func TestResendPassesAnAppThatKnowsARepeat(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			s := newNotes("")
			r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, s.rewrite(t, method)) })
			if len(r.failures) != 0 {
				t.Errorf("Resend failed: %q", r.failures)
			}
		})
	}
}

func TestResendFailsAnAppThatMistakesARepeat(t *testing.T) {
	for _, tc := range []struct {
		fault  noteFault
		method string
		want   []string
	}{
		{forgetsTheMark, http.MethodPut, []string{"sent again: the write answered 412", "the first one's success"}},
		{marksByContent, http.MethodPut, []string{"another caller who guesses what was saved"}},
		{marksAnyOld, http.MethodPut, []string{"after the caller's own change: the write answered 200", "want stale_version"}},
		{losesTheKey, http.MethodPut, []string{"after a restart: the write answered 412"}},
		{keepsTheTag, http.MethodPut, []string{"nothing new in it landed and the tag is still"}},
		{tagsByContent, http.MethodPut, []string{"a tag never comes back"}},
		{savesTheRestAgain, http.MethodPut, []string{"after a write of another row: the write changed"}},
		{answersTheFirstTag, http.MethodPut, []string{`answered the tag "t-first"`}},
		{answersNoTag, http.MethodPut, []string{"sent again: the write answered 200", "the thing's tag as the first one answered"}},
		{staleBeforeRight, http.MethodPut, []string{"after the caller lost the right to it: the write answered 412"}},
		{repeatBeforeRight, http.MethodPut, []string{"after the caller lost the right to it: the write answered 200"}},
		{deletesAnyTag, http.MethodDelete, []string{"under the tag before a change: the write changed"}},
		{goneIsStale, http.MethodDelete, []string{"sent again: the write answered 412", "want note_missing"}},
		{tagsFromOne, http.MethodDelete, []string{"a tag never comes back"}},
	} {
		t.Run(string(tc.fault), func(t *testing.T) {
			s := newNotes(tc.fault)
			r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, s.rewrite(t, tc.method)) })
			if !r.failed(tc.want...) {
				t.Errorf("Resend failed with %q, want one failure holding %q", r.failures, tc.want)
			}
		})
	}
}

func TestResendOfAWriteUnderAKey(t *testing.T) {
	for fault, want := range map[noteFault][]string{
		"":            nil,
		keepsNothing:  {"the write answered 502", "so there is nothing to repeat"},
		keepsInMemory: {"sent again after a restart: the write changed"},
		findsNothing:  {"sent again: the write changed"},
	} {
		t.Run(string(fault), func(t *testing.T) {
			s := newNotes(fault)
			w := s.rewrite(t, http.MethodPost)
			r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, w) })
			if want == nil && len(r.failures) != 0 || want != nil && !r.failed(want...) {
				t.Errorf("Resend failed with %q, want one failure holding %q", r.failures, want)
			}
		})
	}
	s := newNotes("")
	w := s.rewrite(t, http.MethodPost)
	w.Reads = w.Reads[:1]
	if r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, w) }); !r.fatal || !r.failed("they would not show a second effect") {
		t.Errorf("Resend with a read that shows nothing of the write: %q, want it refused", r.failures)
	}
}

// One person with no API key is the only caller there is.
func TestResendTakesARowWithOneCaller(t *testing.T) {
	s := newNotes("")
	w := s.rewrite(t, http.MethodPut)
	w.Other = nil
	if r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, w) }); len(r.failures) != 0 {
		t.Errorf("Resend failed: %q", r.failures)
	}
}

func TestResendRefusesWhatNoClientRepeats(t *testing.T) {
	s := newNotes("")
	w := s.rewrite(t, http.MethodPut)
	w.Write = w.Beside[0]
	if r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, w) }); !r.fatal || !r.failed("no write a client repeats by itself") {
		t.Errorf("Resend of a write with no tag: %q, want it refused", r.failures)
	}
	w = s.rewrite(t, http.MethodPut)
	w.Reads = w.Reads[1:]
	if r := record(t, func(tb testing.TB) { httpwiretest.Resend(tb, w) }); !r.fatal || !r.failed("answers no tag") {
		t.Errorf("Resend with a read that holds no tag: %q, want it refused", r.failures)
	}
}

// The connection breaks once, before the write ran or after it. The client
// sends the same bytes again: one effect, and one success.
func TestAWriteSurvivesACutConnection(t *testing.T) {
	writes := map[string]struct {
		method, path, body, header, value string
		times                             func(*notes) int
	}{
		"under a tag": {http.MethodPut, "/api/notes/a", `{"text":"x","label":"x"}`, "If-Match", `"t0"`, func(s *notes) int { return s.note["a"].n }},
		"under a key": {http.MethodPost, "/api/notes/add", `{"label":"x"}`, "Idempotency-Key", `"` + strings.Repeat("k", 22) + `"`, func(s *notes) int { return s.added }},
	}
	for name, w := range writes {
		for _, ran := range []bool{false, true} {
			t.Run(name+", ran "+strconv.FormatBool(ran), func(t *testing.T) {
				s := newNotes("")
				api := s.start(t)
				var cut atomic.Bool
				cut.Store(true)
				srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					r = r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}))
					if cut.Swap(false) {
						if ran {
							api.ServeHTTP(httptest.NewRecorder(), r)
						}
						panic(http.ErrAbortHandler)
					}
					api.ServeHTTP(rw, r)
				}))
				defer srv.Close()
				// Go's own transport sends a request with a key again by itself.
				client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
				send := func() (*http.Response, error) {
					r, err := http.NewRequestWithContext(t.Context(), w.method, srv.URL+w.path, strings.NewReader(w.body))
					if err != nil {
						t.Fatal(err)
					}
					if w.body != "" {
						r.Header.Set("Content-Type", "application/json")
					}
					r.Header.Set("Wire-Version", "1.0")
					r.Header.Set(w.header, w.value)
					setPrincipal(r, "session alice")
					return client.Do(r)
				}
				if res, err := send(); err == nil {
					res.Body.Close()
					t.Fatalf("the first sending got %d, want no answer", res.StatusCode)
				}
				res, err := send()
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				s.mu.Lock()
				defer s.mu.Unlock()
				if n := w.times(s); res.StatusCode != http.StatusOK || n != 1 {
					t.Errorf("the second sending got %d and the write took effect %d times, want 200 and once", res.StatusCode, n)
				}
			})
		}
	}
}
