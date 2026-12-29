package httpwiretest

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// Rewrite is a write that a client repeats by itself, under its tag or its key
// (httpwire.ResendOf), with what Resend needs to see what a repeat does.
// Its requests carry their own principal, and Resend gives each the If-Match,
// or the Idempotency-Key and the Wire-Version, its row takes.
type Rewrite struct {
	// Start serves the app over the data of this test, where the thing is
	// there. A second call is a restart: the API before it gets no request
	// any more.
	Start func() *httpwire.API
	// Write is the write.
	Write *http.Request
	// Change is another write to the thing by the same caller, with other
	// content: of the same row, or for a DELETE of the row that saves. Nil for
	// a write under a key that carries nothing.
	Change *http.Request
	// Other answers a copy of a request as another caller who may do the
	// same: another account, or an API key. Nil where the row admits one
	// caller alone.
	Other func(*http.Request) *http.Request
	// Reads read everything Write saves, and answer the same until something
	// is written. For a write under a tag the first reads the thing, with its
	// tag in the answer's tag field.
	Reads []*http.Request
	// Beside are writes of other rows to what Write saves and no tag covers.
	Beside []*http.Request
	// Remake makes a new thing at the place of the one a DELETE removed. Nil
	// where no name comes back.
	Remake *http.Request
	// Revoke takes the right to the thing from Write's caller. Nil where the
	// row's Access alone says who may write it. A DELETE has no use for it.
	Revoke func()
}

// Resend serves w's write again as a client does that got no answer, and
// fails t where the repeat does more than the first or answers another
// success, or where a write that is no repeat passes for one. It sends the
// write twice, after a restart, several times at once, and again after each
// change that may have come in between; docs/testing.md has the list. It
// leaves the thing changed, or removed.
func Resend(t testing.TB, w *Rewrite) {
	t.Helper()
	s := resender{t: t, w: w, tags: map[string]bool{}}
	for _, r := range append(append([]*http.Request{w.Write, w.Change, w.Remake}, w.Reads...), w.Beside...) {
		s.keep(r)
	}
	s.start()
	row := s.row(w.Write)
	if row == nil || httpwire.ResendOf(row) == httpwire.ResendNever {
		t.Fatalf("httpwiretest: Resend: %s %s is no write a client repeats by itself", w.Write.Method, w.Write.URL.Path)
		return
	}
	if a, b := s.now(), s.now(); !reflect.DeepEqual(a, b) {
		t.Fatalf("httpwiretest: Resend: Reads answer %v and then %v with no write between, so they cannot show what a write changed", a.answers, b.answers)
		return
	}
	if row.Keyed {
		s.keyed()
		return
	}
	s.gone = row.Gone
	switch {
	case len(w.Reads) == 0 || s.now().tag == "":
		t.Fatalf("httpwiretest: Resend: the first of Reads answers no tag, so no write can name one")
	case row.Method == http.MethodDelete:
		s.remove()
	default:
		s.save()
	}
}

// atOnce is how many times Resend sends one write at the same moment.
const atOnce = 4

type resender struct {
	t    testing.TB
	w    *Rewrite
	c    *checker
	tags map[string]bool // every tag the thing had
	made string          // the last one a write gave
	key  string          // the key of every write under one, "" for a new one each time
	gone errcode.Code
}

// keep reads r's body once, so r can be sent more than once.
func (s *resender) keep(r *http.Request) {
	s.t.Helper()
	if r == nil || r.Body == nil {
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Fatalf("httpwiretest: Resend: reading the body of %s %s: %v", r.Method, r.URL.Path, err)
	}
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
}

func (s *resender) start() { s.c = newChecker(s.t, s.w.Start()) }

func (s *resender) row(r *http.Request) *httpwire.Endpoint {
	for _, ep := range s.c.order {
		if s.c.reaches(ep, r) {
			return ep
		}
	}
	return nil
}

func (s *resender) send(r *http.Request, tag string) *httptest.ResponseRecorder {
	r = r.Clone(r.Context())
	if r.GetBody != nil {
		r.Body, _ = r.GetBody()
	}
	ep := s.row(r)
	if ep != nil && ep.IfMatch {
		r.Header.Set("If-Match", `"`+tag+`"`)
	}
	if ep != nil && ep.Keyed {
		r.Header.Set("Idempotency-Key", `"`+cmp.Or(s.key, rand.Text())+`"`)
		if r.Header.Get("Wire-Version") == "" {
			r.Header.Set("Wire-Version", wirelink.Inspect(s.c.api).Version)
		}
	}
	rec := httptest.NewRecorder()
	s.c.api.ServeHTTP(rec, r)
	return rec
}

// state is what the Reads answer: the thing's tag and every answer.
type state struct {
	tag     string
	answers []any
}

func (s *resender) now() state {
	var st state
	for i, r := range s.w.Reads {
		rec := s.send(r, "")
		if i == 0 {
			st.tag = tagOf(rec)
		}
		st.answers = append(st.answers, said(rec))
	}
	return st
}

// said is an answer without what differs between two that say the same.
func said(rec *httptest.ResponseRecorder) any {
	v, err := jsonValue(rec.Body.Bytes(), false)
	if err != nil {
		v = rec.Body.String()
	}
	if m, ok := v.(map[string]any); ok && rec.Code >= http.StatusBadRequest {
		delete(m, "request_id")
	}
	return []any{rec.Code, v}
}

func tagOf(rec *httptest.ResponseRecorder) string {
	var v struct {
		Tag string `json:"tag"`
	}
	if rec.Code >= http.StatusMultipleChoices || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
		return ""
	}
	return v.Tag
}

func landed(rec *httptest.ResponseRecorder) bool { return rec.Code/100 == 2 }

func (s *resender) wrong(when string, rec *httptest.ResponseRecorder, want string) {
	s.t.Helper()
	s.t.Errorf("httpwiretest: Resend: %s: the write answered %d %s, want %s", when, rec.Code, clip(rec.Body.Bytes()), want)
}

// lands sends r under the thing's tag, and answers that tag and the answer.
// A write that the thing's tag covers has to leave another one, which the
// thing never had.
func (s *resender) lands(what string, r *http.Request, covered bool) (string, *httptest.ResponseRecorder) {
	s.t.Helper()
	before := s.now().tag
	s.tags[before] = true
	rec := s.send(r, before)
	after := s.now().tag
	if after != "" {
		s.made = after
	}
	switch {
	case !landed(rec):
		s.t.Fatalf("httpwiretest: Resend: %s answered %d %s, so there is nothing to repeat", what, rec.Code, clip(rec.Body.Bytes()))
	case covered && after == "":
		s.t.Errorf("httpwiretest: Resend: %s landed, and the first of Reads answers no tag after it", what)
	case covered && after == before:
		s.t.Errorf("httpwiretest: Resend: %s landed and the tag is still %q, so its repeat runs once more over what came after it: every save that lands gives a new tag", what, after)
	case covered && s.tags[after]:
		s.t.Errorf("httpwiretest: Resend: %s gave the thing the tag %q again, so an old write under it lands: a tag never comes back", what, after)
	}
	if covered {
		s.answersTag(what, rec, after)
	}
	return before, rec
}

func (s *resender) answersTag(when string, rec *httptest.ResponseRecorder, now string) {
	s.t.Helper()
	if got := tagOf(rec); got != "" && now != "" && got != now {
		s.t.Errorf("httpwiretest: Resend: %s: the write answered the tag %q, and the thing's tag is %q", when, got, now)
	}
}

// still sends r under tag and fails where it changed anything.
func (s *resender) still(when string, r *http.Request, tag string) *httptest.ResponseRecorder {
	s.t.Helper()
	before := s.now()
	rec := s.send(r, tag)
	if after := s.now(); !reflect.DeepEqual(after, before) {
		s.t.Errorf("httpwiretest: Resend: %s: the write changed %v to %v, want nothing changed", when, before.answers, after.answers)
	}
	return rec
}

// here wants the write that landed as first known again.
func (s *resender) here(when, tag string, first *httptest.ResponseRecorder) {
	s.t.Helper()
	rec := s.still(when, s.w.Write, tag)
	switch {
	case rec.Code != first.Code:
		s.wrong(when, rec, "the first one's success, as httpwire.Attempt says it was here already")
	case tagOf(first) != "" && tagOf(rec) == "":
		s.wrong(when, rec, "the thing's tag as the first one answered")
	}
	s.answersTag(when, rec, s.now().tag)
}

func (s *resender) refused(when string, r *http.Request, tag string, want errcode.Code) *httptest.ResponseRecorder {
	s.t.Helper()
	rec := s.still(when, r, tag)
	if answerCode(rec) != want {
		s.wrong(when, rec, string(want))
	}
	return rec
}

// keyed sends the write under one key: several times at once, again, after a
// restart, and as what is no repeat.
func (s *resender) keyed() {
	s.t.Helper()
	w, before := s.w, s.now()
	s.key = rand.Text()
	var first *httptest.ResponseRecorder
	for _, rec := range s.together("") {
		switch {
		case !landed(rec) && answerCode(rec) != httpwire.CodeIdempotencyInFlight:
			s.t.Fatalf("httpwiretest: Resend: the write answered %d %s, so there is nothing to repeat", rec.Code, clip(rec.Body.Bytes()))
			return
		case landed(rec) && first == nil:
			first = rec
		case landed(rec):
			s.sameAs("sent several times at once", rec, first)
		}
	}
	if first == nil || reflect.DeepEqual(s.now(), before) {
		s.t.Fatalf("httpwiretest: Resend: the write landed and Reads answer what they did before, so they would not show a second effect")
		return
	}
	s.sameAs("sent again", s.still("sent again", w.Write, ""), first)
	if w.Change != nil {
		s.refused("sent with other content under the same key", w.Change, "", httpwire.CodeIdempotencyKeyReused)
	}
	if w.Other != nil {
		s.refused("another caller's under the same key", w.Other(w.Write), "", httpwire.CodeIdempotencyCredentialChanged)
	}
	s.start()
	s.sameAs("sent again after a restart", s.still("sent again after a restart", w.Write, ""), first)
}

func (s *resender) sameAs(when string, rec, first *httptest.ResponseRecorder) {
	s.t.Helper()
	if !reflect.DeepEqual(said(rec), said(first)) {
		s.wrong(when, rec, "the first one's answer, "+clip(first.Body.Bytes()))
	}
}

func (s *resender) save() {
	s.t.Helper()
	w, stale := s.w, httpwire.CodeStaleVersion
	tag, first := s.lands("the write", w.Write, true)
	s.here("sent again", tag, first)
	s.refused("sent again with other content", w.Change, tag, stale)
	if w.Other != nil {
		right := s.refused("another caller's with the same content", w.Other(w.Write), tag, stale)
		wrong := s.refused("another caller's with other content", w.Other(w.Change), tag, stale)
		if !reflect.DeepEqual(said(right), said(wrong)) {
			s.t.Errorf("httpwiretest: Resend: another caller who guesses what was saved gets %s, and one who guesses wrong %s, want one answer", clip(right.Body.Bytes()), clip(wrong.Body.Bytes()))
		}
	}
	s.start()
	s.here("sent again after a restart", tag, first)

	s.lands("the caller's own change", w.Change, true)
	s.refused("sent again after the caller's own change", w.Write, tag, stale)
	back, _ := s.lands("the write once more", w.Write, true)
	s.refused("sent again after the content was changed and changed back", w.Write, tag, stale)
	if w.Other != nil {
		s.lands("another caller's change", w.Other(w.Change), true)
		s.refused("sent again after another caller's change", w.Write, back, stale)
	}

	s.lands("the write", w.Write, true)
	tag, _ = s.lands("the write with nothing new in it", w.Write, true)
	for _, r := range w.Beside {
		s.lands(r.Method+" "+r.URL.Path, r, false)
	}
	if rec := s.still("sent again after a write of another row", w.Write, tag); !landed(rec) && answerCode(rec) != stale {
		s.wrong("sent again after a write of another row", rec, "its success or stale_version")
	}

	tag = s.now().tag
	for _, rec := range s.together(tag) {
		if rec.Code != first.Code {
			s.wrong("sent several times at once", rec, "the first one's success")
		}
		s.answersTag("sent several times at once", rec, s.now().tag)
	}
	if w.Revoke != nil {
		w.Revoke()
		if rec := s.send(w.Write, tag); landed(rec) || answerCode(rec) == stale {
			s.wrong("sent again after the caller lost the right to it", rec, "the refusal: look at who may write the thing before you look for a repeat")
		}
	}
}

func (s *resender) remove() {
	s.t.Helper()
	w, stale := s.w, httpwire.CodeStaleVersion
	tag, _ := s.lands("the change before the DELETE", w.Change, true)
	s.refused("under the tag before a change", w.Write, tag, stale)

	tag = s.now().tag
	var done int
	for _, rec := range s.together(tag) {
		switch {
		case landed(rec):
			done++
		case answerCode(rec) != s.gone:
			s.wrong("sent several times at once", rec, "one success, and "+string(s.gone)+" for the others")
		}
	}
	if done != 1 {
		s.t.Errorf("httpwiretest: Resend: a DELETE sent %d times at once answered %d successes, want one", atOnce, done)
	}
	s.refused("sent again", w.Write, tag, s.gone)
	s.start()
	s.refused("sent again after a restart", w.Write, tag, s.gone)
	if w.Remake != nil {
		s.lands("the new thing at the old one's place", w.Remake, true)
		s.refused("sent again after a new thing has the old one's place", w.Write, tag, stale)
		// Tags that count from one for each thing show only on a second one.
		s.lands("the DELETE of the new thing", w.Write, false)
		s.tags[s.made] = true
		s.lands("one more new thing at that place", w.Remake, true)
	}
}

func (s *resender) together(tag string) []*httptest.ResponseRecorder {
	s.tags[tag] = true
	recs := make([]*httptest.ResponseRecorder, atOnce)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Go(func() { recs[i] = s.send(s.w.Write, tag) })
	}
	wg.Wait()
	return recs
}
