package httpwire_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sealed/v2"
)

type (
	entryKind  string
	entryQuery struct {
		httpwire.Page
		Kind entryKind `json:"kind,omitempty"`
	}
	entry struct {
		Key uint64 `json:"key"`
	}
	archivedPage struct {
		httpwire.List[entry]
		State string `json:"state"`
	}
	// entryList is an alias of the List archivedPage embeds, so a struct
	// may embed both under two names.
	entryList = httpwire.List[entry]
	// chainedPage is a page whose next page rides inside it.
	chainedPage struct {
		httpwire.List[entry]
		Next *chainedPage `json:"next,omitempty"`
	}
	sealedHandle struct {
		Value string `json:"value"`
	}
	groupParams struct {
		Group entryKind `json:"group"`
	}
	scopeHeaders struct {
		Scope entryKind `header:"X-Scope,omitempty"`
	}
	listCall   = httpwire.Call[noP, entryQuery, noB, noH]
	handleCall = httpwire.Call[noP, noQ, noB, noH]
)

func (entryKind) Bytes() (lo, hi int) { return 0, 16 }

func pageDoc(t testing.TB) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/page.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pageTable holds a session List row, one whose answer embeds List, a
// Public List row, a List row under a path wildcard and one taking a
// header, and a session and a Public row that seal handles.
func pageTable(t testing.TB) *httpwire.Table {
	t.Helper()
	listRow := func(name, path, summary string, access httpwire.Access, resp reflect.Type) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Summary: summary, Description: summary + ".",
			Query: reflect.TypeFor[entryQuery](), Response: resp, Access: access, List: true,
		}
	}
	handleRow := func(name, path, summary string, access httpwire.Access) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Summary: summary, Description: summary + ".",
			Response: reflect.TypeFor[sealedHandle](), Access: access,
		}
	}
	groupRow := listRow("groups.items", "/groups/{group}/items", "List a group's items", session, reflect.TypeFor[httpwire.List[entry]]())
	groupRow.Params = reflect.TypeFor[groupParams]()
	scopedRow := listRow("items.scoped", "/items/scoped", "List a scope's items", session, reflect.TypeFor[httpwire.List[entry]]())
	scopedRow.Headers = reflect.TypeFor[scopeHeaders]()
	return &httpwire.Table{
		Schemes: fixtureSchemes(),
		Prefix:  "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{
			listRow("items.list", "/items", "List items", session, reflect.TypeFor[httpwire.List[entry]]()),
			listRow("items.archived", "/items/archived", "List archived items", session, reflect.TypeFor[archivedPage]()),
			listRow("items.public", "/items/public", "List public items", public, reflect.TypeFor[httpwire.List[entry]]()),
			groupRow,
			scopedRow,
			handleRow("handles.seal", "/handles/seal", "Seal a handle", session),
			handleRow("handles.public", "/handles/public", "Seal a public handle", public),
		},
	}
}

// principalOf reads the fixture's Principal header, "session <account>
// <id>", "key <account> <id>" or "socket", into the credential and the
// cursor owner access's gate gives each.
func principalOf(r *http.Request) (credential, owner string) {
	f := strings.Fields(r.Header.Get("Principal"))
	switch {
	case len(f) == 3 && f[0] == "session":
		return "s:" + f[2], "u:" + f[1]
	case len(f) == 3 && f[0] == "key":
		return "k:" + f[2], "k:" + f[2]
	case len(f) == 1 && f[0] == "socket":
		return "o:admin-socket", "o:admin-socket"
	}
	return "", ""
}

// pageGuard admits the Principal header's principal as a session carrying
// principalOf's credential, with its cursor owner as the guard's own
// value, refuses a request with none on a protected row, and admits
// Anonymous on a Public row.
type pageGuard struct{ fixtureGuard }

func (pageGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	cred, owner := principalOf(r)
	switch {
	case a.Class == httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case cred == "":
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required"}, `Cookie realm="fixture"`)
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(cred, hintA, owner), "session")
}

// pageOwner is the cursor owner pageGuard put in its principal.
func pageOwner(p httpwire.Principal) string {
	owner, _ := p.Ext().(string)
	return owner
}

const (
	sessionA = "session acct1 a"
	sessionB = "session acct1 b"
	otherAcc = "session acct2 c"
	keyOne   = "key acct1 k1"
	socket   = "socket"
)

// pageSealer is the app's sealer, which every pageStore build shares, as
// a key file's Sealer outlives a restart.
var pageSealer = sealed.New([32]byte{1, 2, 3})

// pageStore is a set of keys listed in ascending order, its List handlers
// paging it both ways with the reference keyset scan. items.list and its
// siblings open each request's cursor under bind and record what OpenCursor
// answered in opens.
type pageStore struct {
	api    *httpwire.API
	keys   map[uint64]bool
	answer func(listCall) (httpwire.List[entry], error)
	handle func(context.Context, handleCall) (sealedHandle, error)
	bind   []byte
	calls  []listCall
	opens  []opening
	mu     sync.Mutex
}

// opening is what one OpenCursor call answered.
type opening struct {
	pos  []byte
	back bool
	err  error
}

// newPageStore holds keys 1 to n under an API with pageSealer.
func newPageStore(t testing.TB, n int, opts ...httpwire.Option) *pageStore {
	t.Helper()
	s := &pageStore{keys: map[uint64]bool{}}
	for k := range n {
		s.keys[uint64(k+1)] = true
	}
	s.api = s.build(t, append([]httpwire.Option{httpwire.WithSealer(pageSealer)}, opts...)...)
	return s
}

func (s *pageStore) build(t testing.TB, opts ...httpwire.Option) *httpwire.API {
	t.Helper()
	api, err := s.newAPI(t, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

func (s *pageStore) newAPI(t testing.TB, opts ...httpwire.Option) (*httpwire.API, error) {
	t.Helper()
	return httpwire.New(described(pageTable(t)), s.bindings(), append([]httpwire.Option{
		httpwire.WithSchema(pageDoc(t)),
		httpwire.WithGuard(pageGuard{}),
		httpwire.WithCursorOwner(pageOwner),
	}, opts...)...)
}

func (s *pageStore) bindings() []httpwire.Binding {
	return slices.Collect(maps.Values(s.bindingsByRow()))
}

func (s *pageStore) bindingsByRow() map[string]httpwire.Binding {
	return map[string]httpwire.Binding{
		"items.list": httpwire.Bind("items.list", s.list),
		"items.archived": httpwire.Bind("items.archived", func(ctx context.Context, c listCall) (archivedPage, error) {
			l, err := s.list(ctx, c)
			return archivedPage{List: l, State: "fresh"}, err
		}),
		"items.public": httpwire.Bind("items.public", s.list),
		"groups.items": httpwire.Bind("groups.items", func(_ context.Context, c httpwire.Call[groupParams, entryQuery, noB, noH]) (httpwire.List[entry], error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return scanPage(s.sortedLocked(), c)
		}),
		"items.scoped": httpwire.Bind("items.scoped", func(_ context.Context, c httpwire.Call[noP, entryQuery, noB, scopeHeaders]) (httpwire.List[entry], error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return scanPage(s.sortedLocked(), c)
		}),
		"handles.seal":   httpwire.Bind("handles.seal", s.sealHandle),
		"handles.public": httpwire.Bind("handles.public", s.sealHandle),
	}
}

func (s *pageStore) list(_ context.Context, c listCall) (httpwire.List[entry], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	if s.answer != nil {
		return s.answer(c)
	}
	pos, back, err := c.OpenCursor(s.bind)
	s.opens = append(s.opens, opening{pos, back, err})
	if err != nil {
		return httpwire.List[entry]{}, err
	}
	return scanFrom(s.sortedLocked(), c, pos, back)
}

func (s *pageStore) sealHandle(ctx context.Context, c handleCall) (sealedHandle, error) {
	if s.handle == nil {
		return sealedHandle{}, errors.New("no handle function")
	}
	return s.handle(ctx, c)
}

func (s *pageStore) sortedLocked() []uint64 {
	keys := make([]uint64, 0, len(s.keys))
	for k := range s.keys {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (s *pageStore) sorted() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedLocked()
}

func (s *pageStore) set(present bool, keys ...uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		if present {
			s.keys[k] = true
		} else {
			delete(s.keys, k)
		}
	}
}

func (s *pageStore) ran() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *pageStore) last() listCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[len(s.calls)-1]
}

func (s *pageStore) setBind(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bind = b
}

func (s *pageStore) lastOpen() opening {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens[len(s.opens)-1]
}

func position(k uint64) []byte { return binary.BigEndian.AppendUint64(nil, k) }

// scanPage opens c's cursor under the nil bind and answers scanFrom's page.
func scanPage[P, Q, H any](keys []uint64, c httpwire.Call[P, Q, noB, H]) (httpwire.List[entry], error) {
	pos, back, err := c.OpenCursor(nil)
	if err != nil {
		return httpwire.List[entry]{}, err
	}
	return scanFrom(keys, c, pos, back)
}

// scanFrom is the both-ways keyset page over keys, ascending: forward
// after from, backward the Limit keys before it, and the first page when
// from is nil or a backward scan reaches the start. Offset counts the keys
// before the page in the same read as Total.
func scanFrom[P, Q, H any](keys []uint64, c httpwire.Call[P, Q, noB, H], from []byte, back bool) (httpwire.List[entry], error) {
	start := 0
	if from != nil {
		pos := binary.BigEndian.Uint64(from)
		at, found := slices.BinarySearch(keys, pos)
		switch {
		case back:
			start = max(at-c.Limit, 0)
		case found:
			start = at + 1
		default:
			start = at
		}
	}
	end := min(start+c.Limit, len(keys))
	page := httpwire.List[entry]{Offset: int64(start), Total: int64(len(keys))}
	for _, k := range keys[start:end] {
		page.Items = append(page.Items, entry{Key: k})
	}
	var err error
	switch {
	case start > 0 && start < end:
		page.PrevCursor, err = c.SealPrev(position(keys[start]))
	case start > 0:
		page.PrevCursor, err = c.SealPrev(position(keys[start-1] + 1))
	}
	if err == nil && end < len(keys) {
		page.NextCursor, err = c.SealNext(position(keys[end-1]))
	}
	return page, err
}

func (s *pageStore) get(target, principal string) *httptest.ResponseRecorder {
	r := gatedRequest(http.MethodGet, target, nil)
	if principal != "" {
		r.Header.Set("Principal", principal)
	}
	return answer(s.api, r)
}

func withCursor(path, cursor string, query ...string) string {
	v := url.Values{"cursor": {cursor}}
	for i := 0; i+1 < len(query); i += 2 {
		v.Set(query[i], query[i+1])
	}
	return path + "?" + v.Encode()
}

func pageOf(t testing.TB, rec *httptest.ResponseRecorder) httpwire.List[entry] {
	t.Helper()
	var l httpwire.List[entry]
	if err := json.Unmarshal(rec.Body.Bytes(), &l); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("answered %d %q (%v), want 200 with a page", rec.Code, rec.Body.String(), err)
	}
	return l
}

func keysOf(l httpwire.List[entry]) []uint64 {
	var out []uint64
	for _, e := range l.Items {
		out = append(out, e.Key)
	}
	return out
}

func span(from, to uint64) []uint64 {
	var out []uint64
	for k := from; k <= to; k++ {
		out = append(out, k)
	}
	return out
}

func wantPage(t *testing.T, l httpwire.List[entry], keys []uint64, offset, total int64) {
	t.Helper()
	if !slices.Equal(keysOf(l), keys) || l.Offset != offset || l.Total != total {
		t.Errorf("page = %v offset %d of %d, want %v offset %d of %d", keysOf(l), l.Offset, l.Total, keys, offset, total)
	}
}

// wantCursorInvalid holds rec to the answer a cursor that does not open
// gets: 400 cursor_invalid.
func wantCursorInvalid(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if env := envelopeOf(t, rec); rec.Code != http.StatusBadRequest || env.Code != "cursor_invalid" {
		t.Errorf("answered %d %q, want 400 cursor_invalid", rec.Code, env.Code)
	}
}

// wantOpenRefused holds rec to OpenCursor's refusal in items.list's
// handler, which ran once since ranBefore and returned it: 400
// cursor_invalid.
func wantOpenRefused(t *testing.T, s *pageStore, rec *httptest.ResponseRecorder, ranBefore int) {
	t.Helper()
	wantCursorInvalid(t, rec)
	if n := s.ran(); n != ranBefore+1 {
		t.Fatalf("the handler ran %d times, want once", n-ranBefore)
	}
	if e, ok := errors.AsType[*httpwire.Error](s.lastOpen().err); !ok || e.Code != "cursor_invalid" {
		t.Errorf("OpenCursor answered %v, want an *Error with cursor_invalid", s.lastOpen().err)
	}
}

func TestFirstPageHasNoPrevCursor(t *testing.T) {
	s := newPageStore(t, 10)
	rec := s.get("/api/items?limit=3", sessionA)
	l := pageOf(t, rec)
	wantPage(t, l, span(1, 3), 0, 10)
	if l.PrevCursor != "" || strings.Contains(rec.Body.String(), "prev_cursor") {
		t.Errorf("the first page carries a prev_cursor: %s", rec.Body.String())
	}
	if l.NextCursor == "" {
		t.Error("the first page of three has no next_cursor")
	}
	if o, c := s.lastOpen(), s.last(); o.pos != nil || o.back || c.Limit != 3 {
		t.Errorf("handler opened at %v backward %v with Limit %d, want nil, false, 3", o.pos, o.back, c.Limit)
	}
	t.Run("absent limit is 50", func(t *testing.T) {
		l := pageOf(t, s.get("/api/items", sessionA))
		wantPage(t, l, span(1, 10), 0, 10)
		if c := s.last(); c.Limit != 50 {
			t.Errorf("Limit = %d, want 50", c.Limit)
		}
		if l.NextCursor != "" || l.PrevCursor != "" {
			t.Errorf("a whole list on one page carries cursors %q %q", l.NextCursor, l.PrevCursor)
		}
	})
	t.Run("an empty list", func(t *testing.T) {
		s := newPageStore(t, 0)
		rec := s.get("/api/items", sessionA)
		wantPage(t, pageOf(t, rec), nil, 0, 0)
		if !strings.Contains(rec.Body.String(), `"items":[]`) {
			t.Errorf("an empty page is %s, want items as []", rec.Body.String())
		}
	})
}

func TestPrevCursorFromPastedLink(t *testing.T) {
	s := newPageStore(t, 20)
	first := pageOf(t, s.get("/api/items?limit=5", sessionA))
	second := pageOf(t, s.get(withCursor("/api/items", first.NextCursor, "limit", "5"), sessionA))
	wantPage(t, second, span(6, 10), 5, 20)
	// A fresh client: another session of the account, holding only the link.
	third := pageOf(t, s.get(withCursor("/api/items", second.NextCursor, "limit", "5"), sessionB))
	wantPage(t, third, span(11, 15), 10, 20)
	if o := s.lastOpen(); !slices.Equal(o.pos, position(10)) || o.back {
		t.Errorf("handler opened at %v backward %v, want key 10 forward", o.pos, o.back)
	}
	back := pageOf(t, s.get(withCursor("/api/items", third.PrevCursor, "limit", "5"), sessionB))
	wantPage(t, back, span(6, 10), 5, 20)
	if o := s.lastOpen(); !slices.Equal(o.pos, position(11)) || !o.back {
		t.Errorf("handler opened at %v backward %v, want key 11 backward", o.pos, o.back)
	}
	if back.PrevCursor == "" || back.NextCursor == "" {
		t.Errorf("a middle page carries cursors %q %q, want both", back.PrevCursor, back.NextCursor)
	}
}

func TestPrevReachingStartAnswersFirstPage(t *testing.T) {
	s := newPageStore(t, 10)
	first := pageOf(t, s.get("/api/items?limit=3", sessionA))
	second := pageOf(t, s.get(withCursor("/api/items", first.NextCursor, "limit", "3"), sessionA))
	wantPage(t, second, span(4, 6), 3, 10)
	s.set(false, 2)
	back := pageOf(t, s.get(withCursor("/api/items", second.PrevCursor, "limit", "3"), sessionA))
	wantPage(t, back, []uint64{1, 3, 4}, 0, 9)
	if back.PrevCursor != "" || back.NextCursor == "" {
		t.Errorf("the first page reached backward carries cursors %q %q, want only next", back.PrevCursor, back.NextCursor)
	}
}

func TestDeletedRowAtPositionResumesBothWays(t *testing.T) {
	s := newPageStore(t, 12)
	l := pageOf(t, s.get("/api/items?limit=3", sessionA))
	for range 2 {
		l = pageOf(t, s.get(withCursor("/api/items", l.NextCursor, "limit", "3"), sessionA))
	}
	wantPage(t, l, span(7, 9), 6, 12)
	s.set(false, 7, 9)
	next := pageOf(t, s.get(withCursor("/api/items", l.NextCursor, "limit", "3"), sessionA))
	wantPage(t, next, span(10, 12), 7, 10)
	prev := pageOf(t, s.get(withCursor("/api/items", l.PrevCursor, "limit", "3"), sessionA))
	wantPage(t, prev, span(4, 6), 3, 10)
}

// TestOffsetPlusPageNeverPassesTotal walks pages both ways while keys are
// committed and deleted between reads, and holds every page to the keys
// the store held at its read.
func TestOffsetPlusPageNeverPassesTotal(t *testing.T) {
	for seed := range uint64(40) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 7))
			s := newPageStore(t, rng.IntN(40))
			limit := strconv.Itoa(1 + rng.IntN(6))
			l := pageOf(t, s.get("/api/items?limit="+limit, sessionA))
			for step := range 40 {
				keys := s.sorted()
				checkPage(t, step, l, keys)
				for range rng.IntN(3) {
					s.set(true, uint64(1+rng.IntN(80)))
				}
				for range rng.IntN(3) {
					if keys := s.sorted(); len(keys) > 0 {
						s.set(false, keys[rng.IntN(len(keys))])
					}
				}
				switch cursor := []string{l.NextCursor, l.PrevCursor, ""}[rng.IntN(3)]; cursor {
				case "":
					l = pageOf(t, s.get("/api/items?limit="+limit, sessionA))
				default:
					l = pageOf(t, s.get(withCursor("/api/items", cursor, "limit", limit), sessionA))
				}
			}
		})
	}
}

func checkPage(t *testing.T, step int, l httpwire.List[entry], keys []uint64) {
	t.Helper()
	end := l.Offset + int64(len(l.Items))
	switch {
	case l.Total != int64(len(keys)):
		t.Fatalf("step %d: total %d, want the %d keys held", step, l.Total, len(keys))
	case l.Offset < 0 || end > l.Total:
		t.Fatalf("step %d: offset %d plus %d items passes total %d", step, l.Offset, len(l.Items), l.Total)
	case !slices.Equal(keysOf(l), keys[l.Offset:end]):
		t.Fatalf("step %d: items %v at offset %d, want %v", step, keysOf(l), l.Offset, keys[l.Offset:end])
	case (l.PrevCursor == "") != (l.Offset == 0):
		t.Fatalf("step %d: prev_cursor %q at offset %d", step, l.PrevCursor, l.Offset)
	case (l.NextCursor == "") != (end == l.Total):
		t.Fatalf("step %d: next_cursor %q with %d of %d shown", step, l.NextCursor, end, l.Total)
	}
}

func TestListAnswerChecksRefuseInconsistentPage(t *testing.T) {
	two := []entry{{Key: 1}, {Key: 2}}
	for name, page := range map[string]httpwire.List[entry]{
		"a negative offset":                 {Items: two[:1], Offset: -1, Total: 5, PrevCursor: "p", NextCursor: "n"},
		"an offset past the total":          {Offset: 6, Total: 5, PrevCursor: "p", NextCursor: "n"},
		"offset plus page past the total":   {Items: two, Offset: 4, Total: 5, PrevCursor: "p", NextCursor: "n"},
		"a prev cursor on the first page":   {Items: two, Offset: 0, Total: 5, PrevCursor: "p", NextCursor: "n"},
		"no prev cursor past the first":     {Items: two, Offset: 2, Total: 5, NextCursor: "n"},
		"a next cursor at the end":          {Items: two, Offset: 3, Total: 5, PrevCursor: "p", NextCursor: "n"},
		"no next cursor before the end":     {Items: two, Offset: 0, Total: 5},
		"a negative total":                  {Offset: 0, Total: -1},
		"an empty first page with a cursor": {Offset: 0, Total: 0, NextCursor: "n"},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			s := newPageStore(t, 0, httpwire.WithLogger(slog.New(sink)))
			s.answer = func(listCall) (httpwire.List[entry], error) { return page, nil }
			rec := s.get("/api/items", sessionA)
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
				t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
			}
			if strings.Contains(rec.Body.String(), "items") {
				t.Errorf("the page was written: %s", rec.Body.String())
			}
			if !sink.has("ERROR", "row=items.") {
				t.Errorf("no ERROR line naming the row: %q", sink.all())
			}
		})
	}
	t.Run("an embedding type's inconsistent page", func(t *testing.T) {
		s := newPageStore(t, 0)
		s.answer = func(listCall) (httpwire.List[entry], error) {
			return httpwire.List[entry]{Items: two, Offset: 4, Total: 5, PrevCursor: "p"}, nil
		}
		if rec := s.get("/api/items/archived", sessionA); rec.Code != http.StatusInternalServerError {
			t.Errorf("answered %d %q, want 500 internal_error", rec.Code, rec.Body)
		}
	})
	t.Run("a consistent page", func(t *testing.T) {
		s := newPageStore(t, 0)
		s.answer = func(listCall) (httpwire.List[entry], error) {
			return httpwire.List[entry]{Items: two, Offset: 3, Total: 5, PrevCursor: "p"}, nil
		}
		rec := s.get("/api/items/archived", sessionA)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"fresh"`) {
			t.Errorf("answered %d %q, want 200 with the embedding type's own field", rec.Code, rec.Body.String())
		}
	})
}

// pageItems answers n entries keyed 1 to n.
func pageItems(n int) []entry {
	out := make([]entry, n)
	for i := range out {
		out[i] = entry{Key: uint64(i + 1)}
	}
	return out
}

// TestPageAboveLimit holds a page to the limit the request asked for, 50
// when it named none: a limit is a maximum (Google AIP-158, page size).
func TestPageAboveLimit(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		items        int
		want         int
	}{
		{"3 items for limit=2", "/api/items?limit=2", 3, http.StatusInternalServerError},
		{"2 items for limit=2", "/api/items?limit=2", 2, http.StatusOK},
		{"51 items for no limit", "/api/items", 51, http.StatusInternalServerError},
		{"50 items for no limit", "/api/items", 50, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &logSink{}
			s := newPageStore(t, 0, httpwire.WithLogger(slog.New(sink)))
			s.answer = func(listCall) (httpwire.List[entry], error) {
				return httpwire.List[entry]{Items: pageItems(tc.items), Total: 300, NextCursor: "n"}, nil
			}
			rec := s.get(tc.target, sessionA)
			if rec.Code != tc.want {
				t.Fatalf("answered %d %q, want %d", rec.Code, rec.Body, tc.want)
			}
			if tc.want == http.StatusOK {
				return
			}
			if env := envelopeOf(t, rec); env.Code != "internal_error" {
				t.Errorf("code %q, want internal_error", env.Code)
			}
			if !sink.has("ERROR", "row=items.list", "limit") {
				t.Errorf("no ERROR line naming the row and the limit: %q", sink.all())
			}
		})
	}
}

// TestNoProgressPage refuses a page before the end that holds no items,
// which a client following next_cursor would read forever.
func TestNoProgressPage(t *testing.T) {
	for name, page := range map[string]httpwire.List[entry]{
		"an empty first page with a next cursor": {Offset: 0, Total: 5, NextCursor: "n"},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			s := newPageStore(t, 0, httpwire.WithLogger(slog.New(sink)))
			s.answer = func(listCall) (httpwire.List[entry], error) { return page, nil }
			rec := s.get("/api/items?limit=2", sessionA)
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
				t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
			}
			if !sink.has("ERROR", "row=items.list", "no items") {
				t.Errorf("no ERROR line naming the row and the empty page: %q", sink.all())
			}
		})
	}
	t.Run("an empty last page", func(t *testing.T) {
		s := newPageStore(t, 0)
		s.answer = func(listCall) (httpwire.List[entry], error) {
			return httpwire.List[entry]{Offset: 5, Total: 5, PrevCursor: "p"}, nil
		}
		if rec := s.get("/api/items?limit=2", sessionA); rec.Code != http.StatusOK {
			t.Errorf("answered %d %q, want 200: a page at the end may hold nothing", rec.Code, rec.Body)
		}
	})
}

func TestListTotalOverSafeBoundIsInternalError(t *testing.T) {
	sink := &logSink{}
	s := newPageStore(t, 0, httpwire.WithLogger(slog.New(sink)))
	s.answer = func(listCall) (httpwire.List[entry], error) {
		return httpwire.List[entry]{Offset: 0, Total: 1_000_000_000_000_000, NextCursor: "n"}, nil
	}
	rec := s.get("/api/items", sessionA)
	if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
		t.Errorf("a total of 10^15 answered %d %q, want 500 internal_error", rec.Code, env.Code)
	}
	if !sink.has("ERROR", "row=items.list") {
		t.Errorf("no ERROR line naming the row: %q", sink.all())
	}
	s.answer = func(listCall) (httpwire.List[entry], error) {
		return httpwire.List[entry]{Items: []entry{{Key: 1}}, Offset: 999_999_999_999_998, Total: 999_999_999_999_999, PrevCursor: "p"}, nil
	}
	rec = s.get("/api/items", sessionA)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"total":999999999999999`) {
		t.Errorf("a total at the bound answered %d %q, want it served", rec.Code, rec.Body.String())
	}
	negative := &logSink{}
	s = newPageStore(t, 0, httpwire.WithLogger(slog.New(negative)))
	s.answer = func(listCall) (httpwire.List[entry], error) { return httpwire.List[entry]{Total: -1}, nil }
	if rec = s.get("/api/items", sessionA); rec.Code != http.StatusInternalServerError || !negative.has("ERROR", "row=items.list", "total is outside") {
		t.Errorf("a total of -1 answered %d, log %q: want the total named", rec.Code, negative.all())
	}
}

func TestCursorOpensInAnotherSessionOfOneAccount(t *testing.T) {
	s := newPageStore(t, 10)
	first := pageOf(t, s.get("/api/items?limit=4", sessionA))
	second := pageOf(t, s.get(withCursor("/api/items", first.NextCursor, "limit", "4"), sessionB))
	wantPage(t, second, span(5, 8), 4, 10)
}

func TestCursorRefusesAnotherOwner(t *testing.T) {
	s := newPageStore(t, 10)
	cursorOf := func(principal string) string {
		return pageOf(t, s.get("/api/items?limit=4", principal)).NextCursor
	}
	for name, tc := range map[string]struct{ from, to string }{
		"a session of another account": {sessionA, otherAcc},
		"a key of the same account":    {sessionA, keyOne},
		"a socket cursor over TCP":     {socket, sessionA},
	} {
		t.Run(name, func(t *testing.T) {
			c := cursorOf(tc.from)
			n := s.ran()
			wantOpenRefused(t, s, s.get(withCursor("/api/items", c, "limit", "4"), tc.to), n)
		})
	}
	for _, p := range []string{keyOne, socket} {
		t.Run("opens for its own "+p, func(t *testing.T) {
			wantPage(t, pageOf(t, s.get(withCursor("/api/items", cursorOf(p), "limit", "4"), p)), span(5, 8), 4, 10)
		})
	}
}

// TestCursorRefusesAnotherPath pages one List row under two values of its
// path wildcard: a cursor read on one opens only there.
func TestCursorRefusesAnotherPath(t *testing.T) {
	s := newPageStore(t, 10)
	c := pageOf(t, s.get("/api/groups/a/items?limit=4", sessionA)).NextCursor
	wantPage(t, pageOf(t, s.get(withCursor("/api/groups/a/items", c, "limit", "4"), sessionA)), span(5, 8), 4, 10)
	wantCursorInvalid(t, s.get(withCursor("/api/groups/b/items", c, "limit", "4"), sessionA))
}

// TestCursorRefusesAnotherHeader pages one List row under two values of
// its header: a cursor read under one opens only under that value.
func TestCursorRefusesAnotherHeader(t *testing.T) {
	s := newPageStore(t, 10)
	get := func(target, scope string) *httptest.ResponseRecorder {
		r := gatedRequest(http.MethodGet, target, nil)
		r.Header.Set("Principal", sessionA)
		if scope != "" {
			r.Header.Set("X-Scope", scope)
		}
		return answer(s.api, r)
	}
	c := pageOf(t, get("/api/items/scoped?limit=4", "a")).NextCursor
	wantPage(t, pageOf(t, get(withCursor("/api/items/scoped", c, "limit", "4"), "a")), span(5, 8), 4, 10)
	for name, scope := range map[string]string{"another value": "b", "no value": ""} {
		t.Run(name, func(t *testing.T) {
			wantCursorInvalid(t, get(withCursor("/api/items/scoped", c, "limit", "4"), scope))
		})
	}
}

// brokenKind decodes as a query or header value but never encodes.
type brokenKind string

func (brokenKind) Bytes() (lo, hi int)             { return 0, 16 }
func (k *brokenKind) UnmarshalText(b []byte) error { *k = brokenKind(b); return nil }
func (brokenKind) MarshalText() ([]byte, error)    { return nil, errors.New("no encoding") }

// heldKind keeps its value unexported behind pointer-receiver codecs, so
// encoding/json writes a copy of it as {}.
type heldKind struct{ v string }

func (heldKind) Bytes() (lo, hi int)             { return 0, 16 }
func (k *heldKind) UnmarshalText(b []byte) error { k.v = string(b); return nil }
func (k *heldKind) MarshalText() ([]byte, error) { return []byte(k.v), nil }

// oneWayKind decodes into unexported state and has no marshaler.
type oneWayKind struct{ v string }

func (oneWayKind) Bytes() (lo, hi int)             { return 0, 16 }
func (k *oneWayKind) UnmarshalText(b []byte) error { k.v = string(b); return nil }

// scopedWith serves pageTable with items.scoped taking Q and H, counting
// its runs.
func scopedWith[Q, H any](t *testing.T) (*httpwire.API, func() int) {
	t.Helper()
	tb := pageTable(t)
	ep := row(tb, "items.scoped")
	ep.Query, ep.Headers = reflect.TypeFor[Q](), reflect.TypeFor[H]()
	if ep.Headers == reflect.TypeFor[noH]() {
		ep.Headers = nil
	}
	var mu sync.Mutex
	runs := 0
	bs := (&pageStore{}).bindingsByRow()
	bs["items.scoped"] = httpwire.Bind("items.scoped", func(_ context.Context, c httpwire.Call[noP, Q, noB, H]) (httpwire.List[entry], error) {
		mu.Lock()
		defer mu.Unlock()
		runs++
		return scanPage(span(1, 10), c)
	})
	api, err := httpwire.New(described(tb), slices.Collect(maps.Values(bs)), httpwire.WithSchema(pageDoc(t)), httpwire.WithGuard(pageGuard{}),
		httpwire.WithCursorOwner(pageOwner), httpwire.WithSealer(pageSealer))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api, func() int { mu.Lock(); defer mu.Unlock(); return runs }
}

// A List cursor is bound to each query and header value as the request
// carried it, whatever the field's type or json tag: it opens under the
// same values and answers cursor_invalid under another.
func TestCursorBindsTheValuesAsSent(t *testing.T) {
	type (
		heldQuery struct {
			httpwire.Page
			Kind heldKind `json:"kind,omitzero"`
		}
		oneWayQuery struct {
			httpwire.Page
			Kind oneWayKind `json:"kind,omitzero"`
		}
		brokenQuery struct {
			httpwire.Page
			Kind brokenKind `json:"kind,omitempty"`
		}
		hiddenScope struct {
			Scope entryKind `header:"X-Scope,omitempty" json:"-"`
		}
		takenName struct {
			Scope entryKind `header:"X-Scope,omitempty" json:"Zone"`
			Zone  entryKind `header:"X-Zone,omitempty"`
		}
		brokenScope struct {
			Scope brokenKind `header:"X-Scope,omitempty"`
		}
	)
	for name, tc := range map[string]struct {
		build       func(*testing.T) (*httpwire.API, func() int)
		same, other []string // query then header pairs, kind first
	}{
		"a query type whose marshaler needs its address":     {scopedWith[heldQuery, noH], []string{"a", ""}, []string{"b", ""}},
		"a query type that does not encode":                  {scopedWith[brokenQuery, noH], []string{"a", ""}, []string{"b", ""}},
		"a query type that decodes itself with no marshaler": {scopedWith[oneWayQuery, noH], []string{"a", ""}, []string{"b", ""}},
		"a header json leaves out":                           {scopedWith[entryQuery, hiddenScope], []string{"", "X-Scope", "a"}, []string{"", "X-Scope", "b"}},
		"a header whose json name another takes": {
			scopedWith[entryQuery, takenName], []string{"", "X-Scope", "s", "X-Zone", "a"}, []string{"", "X-Scope", "s", "X-Zone", "b"},
		},
		"a header type that does not encode": {scopedWith[entryQuery, brokenScope], []string{"", "X-Scope", "a"}, []string{"", "X-Scope", "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			api, runs := tc.build(t)
			get := func(cursor string, sent []string) *httptest.ResponseRecorder {
				q := url.Values{"limit": {"4"}}
				if sent[0] != "" {
					q.Set("kind", sent[0])
				}
				if cursor != "" {
					q.Set("cursor", cursor)
				}
				return answer(api, request(http.MethodGet, "/api/items/scoped?"+q.Encode(), "", append([]string{"Principal", sessionA}, sent[1:]...)...))
			}
			c := pageOf(t, get("", tc.same)).NextCursor
			wantPage(t, pageOf(t, get(c, tc.same)), span(5, 8), 4, 10)
			n := runs()
			rec := get(c, tc.other)
			if env := envelopeOf(t, rec); rec.Code != http.StatusBadRequest || env.Code != "cursor_invalid" || runs() != n+1 {
				t.Errorf("another value answered %d %q after %d more runs, want 400 cursor_invalid from one run's OpenCursor", rec.Code, env.Code, runs()-n)
			}
		})
	}
}

func TestCursorRefusals(t *testing.T) {
	s := newPageStore(t, 10)
	good := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	mid := len(good) / 2
	flipped := []byte(good)
	flipped[mid] = map[bool]byte{true: 'B', false: 'A'}[flipped[mid] == 'A']
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if len(good) != 62 {
		t.Fatalf("an 8-byte position sealed to %d characters, want 62", len(good))
	}
	last := strings.IndexByte(alphabet, good[len(good)-1])
	// The cursor's 46 bytes leave four unused bits in its last character.
	respelled := good[:len(good)-1] + string(alphabet[last&^0xF|(last+1)&0xF])
	for name, target := range map[string]string{
		"another spelling": withCursor("/api/items", respelled, "limit", "3"),
		"another row":      withCursor("/api/items/archived", good, "limit", "3"),
		"another query":    withCursor("/api/items", good, "limit", "3", "kind", "book"),
		"a tampered byte":  withCursor("/api/items", string(flipped), "limit", "3"),
		"not UTF-8":        "/api/items?limit=3&cursor=%FF%FE",
	} {
		t.Run(name, func(t *testing.T) {
			n := s.ran()
			wantOpenRefused(t, s, s.get(target, sessionA), n)
		})
	}
	t.Run("over 1,416 bytes, refused before the handler", func(t *testing.T) {
		n := s.ran()
		wantCursorInvalid(t, s.get(withCursor("/api/items", strings.Repeat("A", 1417), "limit", "3"), sessionA))
		if s.ran() != n {
			t.Error("the handler ran")
		}
		wantOpenRefused(t, s, s.get(withCursor("/api/items", strings.Repeat("A", 1416), "limit", "3"), sessionA), n)
	})
	t.Run("another sealer", func(t *testing.T) {
		s.api = s.build(t, httpwire.WithSealer(sealed.New([32]byte{9})))
		n := s.ran()
		wantOpenRefused(t, s, s.get(withCursor("/api/items", good, "limit", "3"), sessionA), n)
	})
	t.Run("a key drawn at each start", func(t *testing.T) {
		s.api = s.build(t)
		c := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
		wantPage(t, pageOf(t, s.get(withCursor("/api/items", c, "limit", "3"), sessionA)), span(4, 6), 3, 10)
		s.api = s.build(t)
		n := s.ran()
		wantOpenRefused(t, s, s.get(withCursor("/api/items", c, "limit", "3"), sessionA), n)
	})
	t.Run("the same sealer after a restart, a changed limit", func(t *testing.T) {
		s.api = s.build(t, httpwire.WithSealer(pageSealer))
		wantPage(t, pageOf(t, s.get(withCursor("/api/items", good, "limit", "2"), sessionA)), span(4, 5), 3, 10)
	})
}

func TestCursorRefusedPastADay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newPageStore(t, 10)
		c := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
		time.Sleep(24*time.Hour - time.Second)
		wantPage(t, pageOf(t, s.get(withCursor("/api/items", c, "limit", "3"), sessionA)), span(4, 6), 3, 10)
		time.Sleep(time.Second)
		n := s.ran()
		wantOpenRefused(t, s, s.get(withCursor("/api/items", c, "limit", "3"), sessionA), n)
	})
}

func TestCursorSealBounds(t *testing.T) {
	sink := &logSink{}
	s := newPageStore(t, 0, httpwire.WithLogger(slog.New(sink)))
	var longest int
	var tooLong []error
	s.answer = func(c listCall) (httpwire.List[entry], error) {
		if _, _, err := c.OpenCursor(nil); err != nil {
			t.Fatalf("OpenCursor: %v", err)
		}
		for _, seal := range []func([]byte) (string, error){c.SealNext, c.SealPrev} {
			v, err := seal(make([]byte, 1024))
			if err != nil {
				t.Fatalf("a 1,024-byte position: %v", err)
			}
			longest = max(longest, len(v))
			_, err = seal(make([]byte, 1025))
			tooLong = append(tooLong, err)
		}
		return httpwire.List[entry]{}, nil
	}
	rec := s.get("/api/items", sessionA)
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d %q", rec.Code, rec.Body.String())
	}
	if longest != 1416 {
		t.Errorf("a 1,024-byte position sealed to %d bytes, want 1,416", longest)
	}
	for _, err := range tooLong {
		if !errors.Is(err, httpwire.ErrPositionTooLong) {
			t.Errorf("a 1,025-byte position answered %v, want ErrPositionTooLong", err)
		}
	}
	t.Run("returned by the handler", func(t *testing.T) {
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			if _, _, err := c.OpenCursor(nil); err != nil {
				return httpwire.List[entry]{}, err
			}
			_, err := c.SealNext(make([]byte, 1025))
			return httpwire.List[entry]{}, err
		}
		rec := s.get("/api/items", sessionA)
		if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
			t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
		}
		if !sink.has("ERROR", "row=items.list") {
			t.Errorf("no ERROR line naming the row: %q", sink.all())
		}
	})
	t.Run("off a List row", func(t *testing.T) {
		var errs []error
		s.handle = func(_ context.Context, c handleCall) (sealedHandle, error) {
			_, e1 := c.SealNext(position(1))
			_, e2 := c.SealPrev(position(1))
			errs = append(errs, e1, e2)
			return sealedHandle{}, nil
		}
		s.get("/api/handles/seal", sessionA)
		if len(errs) != 2 || errs[0] == nil || errs[1] == nil {
			t.Errorf("SealNext and SealPrev on a row that is not List answered %v, want errors", errs)
		}
	})
}

// OpenCursor answers the cursor the request sent: nil and forward on the
// first page, the sealed position forward on a next_cursor and backward on
// a prev_cursor. A nil and an empty bind are one bind.
func TestOpenCursorAnswersTheSentCursor(t *testing.T) {
	for name, binds := range map[string][2][]byte{
		"sealed under nil, opened under empty": {nil, {}},
		"sealed under empty, opened under nil": {{}, nil},
		"one bind":                             {[]byte("generation 1"), []byte("generation 1")},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPageStore(t, 20)
			s.setBind(binds[0])
			first := pageOf(t, s.get("/api/items?limit=5", sessionA))
			if o := s.lastOpen(); o.pos != nil || o.back {
				t.Errorf("the first page opened at %v backward %v, want nil forward", o.pos, o.back)
			}
			s.setBind(binds[1])
			second := pageOf(t, s.get(withCursor("/api/items", first.NextCursor, "limit", "5"), sessionA))
			wantPage(t, second, span(6, 10), 5, 20)
			if o := s.lastOpen(); !slices.Equal(o.pos, position(5)) || o.back {
				t.Errorf("a next_cursor opened at %v backward %v, want key 5 forward", o.pos, o.back)
			}
			wantPage(t, pageOf(t, s.get(withCursor("/api/items", second.PrevCursor, "limit", "5"), sessionA)), span(1, 5), 0, 20)
			if o := s.lastOpen(); !slices.Equal(o.pos, position(6)) || !o.back {
				t.Errorf("a prev_cursor opened at %v backward %v, want key 6 backward", o.pos, o.back)
			}
		})
	}
}

// A cursor opens only under the bind its page was read under: another bind
// answers cursor_invalid from OpenCursor, which the handler returns as it
// is. A store change that leaves the bind equal still opens it, and an edit
// of the bind's slice after OpenCursor changes nothing the seals record.
func TestOpenCursorRefusesAnotherBind(t *testing.T) {
	s := newPageStore(t, 10)
	s.setBind([]byte("generation 1"))
	cursor := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	s.set(false, 2)
	wantPage(t, pageOf(t, s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)), span(4, 6), 2, 9)
	for name, bind := range map[string][]byte{"another bind": []byte("generation 2"), "the nil bind": nil} {
		t.Run(name, func(t *testing.T) {
			s.setBind(bind)
			n := s.ran()
			wantOpenRefused(t, s, s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA), n)
		})
	}
	t.Run("a bind edited after OpenCursor", func(t *testing.T) {
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			bind := []byte("generation 1")
			pos, back, err := c.OpenCursor(bind)
			if err != nil {
				return httpwire.List[entry]{}, err
			}
			bind[0] = 'X'
			return scanFrom(s.sortedLocked(), c, pos, back)
		}
		next := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
		s.answer = nil
		s.setBind([]byte("generation 1"))
		wantPage(t, pageOf(t, s.get(withCursor("/api/items", next, "limit", "3"), sessionA)), span(5, 7), 3, 9)
	})
}

// A sealed zero-byte position opens as an empty slice, never as the first
// page's nil.
func TestOpenCursorAnswersAZeroBytePosition(t *testing.T) {
	s := newPageStore(t, 0)
	var got opening
	s.answer = func(c listCall) (httpwire.List[entry], error) {
		pos, back, err := c.OpenCursor(nil)
		got = opening{pos, back, err}
		if err != nil {
			return httpwire.List[entry]{}, err
		}
		if pos == nil {
			next, err := c.SealNext([]byte{})
			return httpwire.List[entry]{Items: []entry{{Key: 1}}, Total: 2, NextCursor: next}, err
		}
		return httpwire.List[entry]{Items: []entry{{Key: 2}}, Offset: 1, Total: 2, PrevCursor: "p"}, nil
	}
	next := pageOf(t, s.get("/api/items?limit=1", sessionA)).NextCursor
	pageOf(t, s.get(withCursor("/api/items", next, "limit", "1"), sessionA))
	if got.pos == nil || len(got.pos) != 0 || got.back || got.err != nil {
		t.Errorf("a zero-byte position opened as %#v, want a non-nil empty slice forward", got)
	}
}

// OpenCursor answers an error, which the handler returns as internal_error,
// for a second call in one request, on a row that is not a List row and
// once the handler returned.
func TestOpenCursorRefusesARepeatAndAnotherRow(t *testing.T) {
	s := newPageStore(t, 10)
	t.Run("a second call", func(t *testing.T) {
		var errs [2]error
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			_, _, errs[0] = c.OpenCursor(nil)
			_, _, errs[1] = c.OpenCursor(nil)
			return httpwire.List[entry]{Items: []entry{{Key: 1}}, Total: 1}, nil
		}
		s.get("/api/items", sessionA)
		if errs[0] != nil || errs[1] == nil {
			t.Errorf("two OpenCursor calls answered %v, want nil then an error", errs)
		}
		s.get("/api/items", sessionA)
		if errs[0] != nil {
			t.Errorf("the next request's first OpenCursor answered %v, want nil", errs[0])
		}
	})
	t.Run("a second call after a refused one", func(t *testing.T) {
		cursor := pageOf(t, newPageStore(t, 10).get("/api/items?limit=3", sessionA)).NextCursor
		var errs [2]error
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			_, _, errs[0] = c.OpenCursor([]byte("another"))
			_, _, errs[1] = c.OpenCursor(nil)
			return httpwire.List[entry]{}, errs[1]
		}
		rec := s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)
		if errs[0] == nil || errs[1] == nil {
			t.Errorf("OpenCursor after a refused open answered %v, want an error: the refused call spends the request's one open", errs)
		}
		if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
			t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
		}
	})
	t.Run("two copies of one call at once", func(t *testing.T) {
		var errs [8]error
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range errs {
				copied := c
				wg.Go(func() {
					<-start
					_, _, errs[i] = copied.OpenCursor(nil)
				})
			}
			close(start)
			wg.Wait()
			return httpwire.List[entry]{Items: []entry{{Key: 1}}, Total: 1}, nil
		}
		s.get("/api/items", sessionA)
		opened := 0
		for _, err := range errs {
			if err == nil {
				opened++
			}
		}
		if opened != 1 {
			t.Errorf("%d of %d concurrent OpenCursor calls on copies of one call opened, want 1: %v", opened, len(errs), errs)
		}
	})
	t.Run("off a List row", func(t *testing.T) {
		var err error
		s.handle = func(_ context.Context, c handleCall) (sealedHandle, error) {
			_, _, err = c.OpenCursor(nil)
			return sealedHandle{}, nil
		}
		s.get("/api/handles/seal", sessionA)
		if err == nil {
			t.Error("OpenCursor on a row that is not List answered no error")
		}
	})
	t.Run("after the handler panicked", func(t *testing.T) {
		var kept listCall
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			kept = c
			panic("listing")
		}
		if rec := s.get("/api/items", sessionA); rec.Code != http.StatusInternalServerError {
			t.Errorf("a panicking handler answered %d, want 500", rec.Code)
		}
		if _, _, err := kept.OpenCursor(nil); err == nil {
			t.Error("OpenCursor after the handler panicked answered no error")
		}
	})
	t.Run("after the handler returned", func(t *testing.T) {
		var kept listCall
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			kept = c
			return httpwire.List[entry]{}, nil
		}
		s.get("/api/items", sessionA)
		if _, _, err := kept.OpenCursor(nil); err == nil {
			t.Error("OpenCursor after the handler returned answered no error")
		}
	})
}

// SealNext and SealPrev answer an error before OpenCursor and after an
// OpenCursor that answered an error, which the handler returns as
// internal_error: a cursor is sealed only under the bind its request
// opened.
func TestSealsNeedAnOpenedCursor(t *testing.T) {
	s := newPageStore(t, 10)
	good := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	for name, tc := range map[string]struct {
		target string
		open   bool
	}{
		"before OpenCursor":    {"/api/items?limit=3", false},
		"after a refused open": {withCursor("/api/items", good, "limit", "3"), true},
	} {
		t.Run(name, func(t *testing.T) {
			var errs [2]error
			s.answer = func(c listCall) (httpwire.List[entry], error) {
				if tc.open {
					_, _, _ = c.OpenCursor([]byte("another"))
				}
				_, errs[0] = c.SealNext(position(1))
				_, errs[1] = c.SealPrev(position(1))
				return httpwire.List[entry]{}, errs[0]
			}
			rec := s.get(tc.target, sessionA)
			if errs[0] == nil || errs[1] == nil {
				t.Errorf("SealNext and SealPrev answered %v, want errors", errs)
			}
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
				t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
			}
		})
	}
}

// A request that sent a cursor answers internal_error, with an ERROR line
// naming the row and nothing of the page, when its handler answers a
// success without an OpenCursor that opened that cursor: it never called
// OpenCursor, or ignored its refusal. A handler error is answered as
// returned, and a first page needs no open.
func TestUnopenedSentCursorAnswersInternalError(t *testing.T) {
	good := withCursor("/api/items", pageOf(t, newPageStore(t, 10).get("/api/items?limit=3", sessionA)).NextCursor, "limit", "3")
	valid := httpwire.List[entry]{Items: []entry{{Key: 1}}, Total: 1}
	ignore := func(c listCall) { _, _, _ = c.OpenCursor([]byte("another")) }
	for name, h := range map[string]func(listCall) (httpwire.List[entry], error){
		"no OpenCursor, a page":        func(listCall) (httpwire.List[entry], error) { return valid, nil },
		"no OpenCursor, an empty page": func(listCall) (httpwire.List[entry], error) { return httpwire.List[entry]{}, nil },
		"an ignored refusal, a page": func(c listCall) (httpwire.List[entry], error) {
			ignore(c)
			return valid, nil
		},
		"an ignored refusal, an empty page": func(c listCall) (httpwire.List[entry], error) {
			ignore(c)
			return httpwire.List[entry]{}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			s := newPageStore(t, 10, httpwire.WithLogger(slog.New(sink)))
			s.answer = h
			rec := s.get(good, sessionA)
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
				t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
			}
			if strings.Contains(rec.Body.String(), "items") {
				t.Errorf("the page was written: %s", rec.Body.String())
			}
			if !sink.has("ERROR", "row=items.list", "without opening") {
				t.Errorf("no ERROR line naming the row: %q", sink.all())
			}
		})
	}
	t.Run("a handler error before OpenCursor", func(t *testing.T) {
		s := newPageStore(t, 10)
		s.answer = func(listCall) (httpwire.List[entry], error) {
			return httpwire.List[entry]{}, &httpwire.Error{Code: "not_found", Message: "no such list"}
		}
		if rec := s.get(good, sessionA); rec.Code != http.StatusNotFound || envelopeOf(t, rec).Code != "not_found" {
			t.Errorf("answered %d %q, want the handler's 404 not_found", rec.Code, rec.Body)
		}
	})
	t.Run("a first page with no OpenCursor", func(t *testing.T) {
		s := newPageStore(t, 10)
		s.answer = func(listCall) (httpwire.List[entry], error) { return valid, nil }
		if rec := s.get("/api/items?limit=3", sessionA); rec.Code != http.StatusOK {
			t.Errorf("answered %d %q, want 200", rec.Code, rec.Body)
		}
	})
}

// matchesAny is an error whose Is method claims every target.
type matchesAny struct{}

func (matchesAny) Error() string { return "matches any" }
func (matchesAny) Is(error) bool { return true }

// asOnce hands e to errors.As the first time only.
type asOnce struct {
	e    *httpwire.Error
	used *bool
}

func (asOnce) Error() string { return "as once" }

func (a asOnce) As(target any) bool {
	p, ok := target.(**httpwire.Error)
	if !ok || *a.used {
		return false
	}
	*a.used, *p = true, a.e
	return true
}

// asOnly hands its *Error to errors.As and has no Unwrap.
type asOnly struct{ e *httpwire.Error }

func (asOnly) Error() string { return "as only" }

func (a asOnly) As(target any) bool {
	p, ok := target.(**httpwire.Error)
	if ok {
		*p = a.e
	}
	return ok
}

// reentrant calls OpenCursor on its saved Call before it unwraps to err.
type reentrant struct {
	c   listCall
	err error
}

func (reentrant) Error() string { return "reentrant" }

func (r reentrant) Unwrap() error {
	_, _, _ = r.c.OpenCursor(nil)
	return r.err
}

// The *Error OpenCursor refused with answers as the binder's own when it is
// the first *Error errors.As finds in the handler's error (returned as it is,
// wrapped, joined after a plain error, or handed over by an As method): 400
// cursor_invalid with the message OpenCursor set, even when the handler
// edited that *Error. Any other cursor_invalid a handler returns answers
// internal_error: one it made, a copy, one after its open succeeded, another
// request's refusal, or an error whose Is method claims the refusal. An
// earlier *Error in a join is mapped as any handler error is, from the one
// lookup the binder makes.
func TestOpenCursorRefusalAnswersAsTheBinders(t *testing.T) {
	s := newPageStore(t, 10)
	refused := withCursor("/api/items", pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor, "limit", "3")
	var kept error
	s.answer = func(c listCall) (httpwire.List[entry], error) {
		_, _, kept = c.OpenCursor([]byte("another"))
		return httpwire.List[entry]{}, kept
	}
	s.get(refused, sessionA)
	refuse := func(c listCall) error {
		_, _, err := c.OpenCursor([]byte("another"))
		return err
	}
	refusal := func(t *testing.T, c listCall) *httpwire.Error {
		t.Helper()
		e, ok := errors.AsType[*httpwire.Error](refuse(c))
		if !ok || e == nil || e.Code != "cursor_invalid" {
			t.Fatalf("OpenCursor answered %v, want an *Error with cursor_invalid", e)
		}
		return e
	}
	for name, tc := range map[string]struct {
		target string
		h      func(*testing.T, listCall) error
		status int
		code   errcode.Code
	}{
		"returned as it is": {refused, func(_ *testing.T, c listCall) error { return refuse(c) }, http.StatusBadRequest, "cursor_invalid"},
		"wrapped": {refused, func(_ *testing.T, c listCall) error {
			return fmt.Errorf("listing: %w", refuse(c))
		}, http.StatusBadRequest, "cursor_invalid"},
		"edited by the handler": {refused, func(_ *testing.T, c listCall) error {
			err := refuse(c)
			if e, ok := errors.AsType[*httpwire.Error](err); ok {
				e.Code, e.Message = "not_found", "edited"
			}
			return err
		}, http.StatusBadRequest, "cursor_invalid"},
		"one the handler made": {refused, func(_ *testing.T, c listCall) error {
			_ = refuse(c)
			return &httpwire.Error{Code: "cursor_invalid", Message: "made"}
		}, http.StatusInternalServerError, "internal_error"},
		"after a successful open": {"/api/items?limit=3", func(t *testing.T, c listCall) error {
			if _, _, err := c.OpenCursor(nil); err != nil {
				t.Fatalf("the first page did not open: %v", err)
			}
			return &httpwire.Error{Code: "cursor_invalid", Message: "made"}
		}, http.StatusInternalServerError, "internal_error"},
		"another request's refusal": {refused, func(_ *testing.T, c listCall) error {
			_ = refuse(c)
			return kept
		}, http.StatusInternalServerError, "internal_error"},
		"joined with another error": {refused, func(_ *testing.T, c listCall) error {
			return errors.Join(errors.New("listing"), refuse(c))
		}, http.StatusBadRequest, "cursor_invalid"},
		"an error that only says it is the refusal": {refused, func(_ *testing.T, c listCall) error {
			_ = refuse(c)
			return matchesAny{}
		}, http.StatusInternalServerError, "internal_error"},
		"an As that hands over the refusal itself": {refused, func(t *testing.T, c listCall) error {
			return asOnly{refusal(t, c)}
		}, http.StatusBadRequest, "cursor_invalid"},
		"an As that hands over a copy": {refused, func(t *testing.T, c listCall) error {
			return asOnly{new(*refusal(t, c))}
		}, http.StatusInternalServerError, "internal_error"},
		"an As that matches once": {refused, func(_ *testing.T, c listCall) error {
			_ = refuse(c)
			return asOnce{&httpwire.Error{Code: "not_found", Message: "no such list"}, new(false)}
		}, http.StatusNotFound, "not_found"},
		"an Unwrap that calls OpenCursor again": {refused, func(_ *testing.T, c listCall) error {
			return reentrant{c, refuse(c)}
		}, http.StatusBadRequest, "cursor_invalid"},
		"joined after another *Error": {refused, func(_ *testing.T, c listCall) error {
			return errors.Join(&httpwire.Error{Code: "not_found", Message: "no such list"}, refuse(c))
		}, http.StatusNotFound, "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			s.answer = func(c listCall) (httpwire.List[entry], error) { return httpwire.List[entry]{}, tc.h(t, c) }
			rec := s.get(tc.target, sessionA)
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code {
				t.Errorf("answered %d %q, want %d %q", rec.Code, env.Code, tc.status, tc.code)
			}
			if tc.code == "cursor_invalid" && env.Message != "the cursor does not open for this list" {
				t.Errorf("message %q, want OpenCursor's own", env.Message)
			}
		})
	}
}

// A List row that declares a bodiless 204 among its Successes answers
// internal_error to a request that sent a cursor its handler never opened,
// and the 204 once the handler opened it.
func TestUnopenedSentCursorAnswersInternalErrorOnABodilessSuccess(t *testing.T) {
	cursor := pageOf(t, newPageStore(t, 10).get("/api/items?limit=3", sessionA)).NextCursor
	tb := pageTable(t)
	row(tb, "items.list").Successes = []httpwire.Success{{Status: http.StatusNoContent}}
	var open bool
	bs := (&pageStore{}).bindingsByRow()
	bs["items.list"] = httpwire.Bind("items.list", func(_ context.Context, c listCall) (httpwire.Status[httpwire.List[entry]], error) {
		if open {
			if _, _, err := c.OpenCursor(nil); err != nil {
				return httpwire.Status[httpwire.List[entry]]{}, err
			}
		}
		return httpwire.Status[httpwire.List[entry]]{Code: http.StatusNoContent}, nil
	})
	sink := &logSink{}
	api, err := httpwire.New(described(tb), slices.Collect(maps.Values(bs)), httpwire.WithSchema(pageDoc(t)), httpwire.WithGuard(pageGuard{}),
		httpwire.WithCursorOwner(pageOwner), httpwire.WithSealer(pageSealer), httpwire.WithLogger(slog.New(sink)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	get := func() *httptest.ResponseRecorder {
		r := gatedRequest(http.MethodGet, withCursor("/api/items", cursor, "limit", "3"), nil)
		r.Header.Set("Principal", sessionA)
		return answer(api, r)
	}
	if rec := get(); rec.Code != http.StatusInternalServerError || envelopeOf(t, rec).Code != "internal_error" || !sink.has("ERROR", "row=items.list", "without opening") {
		t.Errorf("an unopened cursor's 204 answered %d %q, log %q; want 500 internal_error and the ERROR line", rec.Code, rec.Body, sink.all())
	}
	open = true
	if rec := get(); rec.Code != http.StatusNoContent {
		t.Errorf("an opened cursor's 204 answered %d %q, want 204", rec.Code, rec.Body)
	}
}

// A HEAD request opens a cursor its GET read: both are served under one
// registered route.
func TestHeadOpensAGetCursor(t *testing.T) {
	s := newPageStore(t, 10)
	c := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	r := gatedRequest(http.MethodHead, withCursor("/api/items", c, "limit", "3"), nil)
	r.Header.Set("Principal", sessionA)
	if rec := answer(s.api, r); rec.Code != http.StatusOK {
		t.Fatalf("HEAD answered %d %q, want 200", rec.Code, rec.Body)
	}
	if o := s.lastOpen(); o.err != nil || !slices.Equal(o.pos, position(3)) {
		t.Errorf("HEAD opened %v, %v, want key 3", o.pos, o.err)
	}
}

// A cursor binds its row's declared route beside its name: two APIs on one
// sealer that serve one row name under two prefixes do not share cursors.
func TestCursorRefusesAnotherRoute(t *testing.T) {
	s := newPageStore(t, 10)
	c := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	tb := pageTable(t)
	tb.Prefix = "/v2"
	other, err := httpwire.New(described(tb), s.bindings(), httpwire.WithSchema(pageDoc(t)), httpwire.WithGuard(pageGuard{}),
		httpwire.WithCursorOwner(pageOwner), httpwire.WithSealer(pageSealer))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r := gatedRequest(http.MethodGet, withCursor("/v2/items", c, "limit", "3"), nil)
	r.Header.Set("Principal", sessionA)
	n := s.ran()
	wantOpenRefused(t, s, answer(other, r), n)
}

func TestPublicListPagesWithoutAnOwner(t *testing.T) {
	s := newPageStore(t, 10)
	c := pageOf(t, s.get("/api/items/public?limit=3", "")).NextCursor
	for _, p := range []string{"", otherAcc, keyOne} {
		t.Run("page two as "+cmpOr(p, "anonymous"), func(t *testing.T) {
			wantPage(t, pageOf(t, s.get(withCursor("/api/items/public", c, "limit", "3"), p)), span(4, 6), 3, 10)
			if got := s.lastOpen(); got.pos == nil {
				t.Error("the handler opened no position")
			}
		})
	}
	t.Run("an authenticated row's cursor", func(t *testing.T) {
		auth := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
		n := s.ran()
		wantOpenRefused(t, s, s.get(withCursor("/api/items/public", auth, "limit", "3"), sessionA), n)
	})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// sealOn runs f in a handles row's handler as principal and answers what
// it returned.
func sealOn(t *testing.T, s *pageStore, path, principal string, f func(ctx context.Context) string) string {
	t.Helper()
	s.handle = func(ctx context.Context, _ handleCall) (sealedHandle, error) {
		return sealedHandle{Value: f(ctx)}, nil
	}
	rec := s.get(path, principal)
	var h sealedHandle
	if err := json.Unmarshal(rec.Body.Bytes(), &h); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("answered %d %q (%v)", rec.Code, rec.Body.String(), err)
	}
	return h.Value
}

func describe(b []byte, err error) string {
	if err != nil {
		if errors.Is(err, httpwire.ErrSealed) {
			return "ErrSealed"
		}
		return "error"
	}
	return "opened " + string(b)
}

func TestSealBindsAHandleToItsCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newPageStore(t, 0)
		handle := sealOn(t, s, "/api/handles/seal", sessionA, func(ctx context.Context) string {
			v, err := httpwire.Seal(ctx, "state", []byte("payload"), time.Hour)
			if err != nil {
				return "error " + err.Error()
			}
			return v
		})
		openOn := func(s *pageStore, principal, path, purpose string) string {
			return sealOn(t, s, path, principal, func(ctx context.Context) string {
				return describe(httpwire.Open(ctx, purpose, handle))
			})
		}
		for name, tc := range map[string]struct {
			principal, path, purpose, want string
		}{
			"its own credential":             {sessionA, "/api/handles/seal", "state", "opened payload"},
			"another session of the account": {sessionB, "/api/handles/seal", "state", "ErrSealed"},
			"another purpose":                {sessionA, "/api/handles/seal", "other", "ErrSealed"},
			"a Public row":                   {sessionA, "/api/handles/public", "state", "ErrSealed"},
		} {
			if got := openOn(s, tc.principal, tc.path, tc.purpose); got != tc.want {
				t.Errorf("%s: Open = %s, want %s", name, got, tc.want)
			}
		}
		if got := openOn(newPageStore(t, 0, httpwire.WithSealer(sealed.New([32]byte{9}))), sessionA, "/api/handles/seal", "state"); got != "ErrSealed" {
			t.Errorf("Open under another sealer = %s, want ErrSealed", got)
		}
		if got := openOn(newPageStore(t, 0), sessionA, "/api/handles/seal", "state"); got != "opened payload" {
			t.Errorf("Open under the same sealer after a restart = %s, want it opened", got)
		}
		time.Sleep(time.Hour - time.Second)
		if got := openOn(s, sessionA, "/api/handles/seal", "state"); got != "opened payload" {
			t.Errorf("Open a second before its ttl = %s, want it opened", got)
		}
		time.Sleep(time.Second)
		if got := openOn(s, sessionA, "/api/handles/seal", "state"); got != "ErrSealed" {
			t.Errorf("Open at its ttl = %s, want ErrSealed", got)
		}
		l := newPageStore(t, 10)
		handle = pageOf(t, l.get("/api/items?limit=3", sessionA)).NextCursor
		if got := openOn(s, sessionA, "/api/handles/seal", "cursor:items.list"); got != "ErrSealed" {
			t.Errorf("Open of a list cursor = %s, want ErrSealed", got)
		}
	})
	sealAs := func(t *testing.T, path string, payload []byte, ttl time.Duration, want func(string, error) bool) {
		t.Helper()
		s := newPageStore(t, 0)
		got := sealOn(t, s, path, sessionA, func(ctx context.Context) string {
			v, err := httpwire.Seal(ctx, "state", payload, ttl)
			return strconv.FormatBool(want(v, err))
		})
		if got != "true" {
			t.Error("Seal did not answer the error")
		}
	}
	t.Run("a payload over 1,024 bytes", func(t *testing.T) {
		sealAs(t, "/api/handles/seal", make([]byte, 1025), time.Hour, func(_ string, err error) bool {
			return errors.Is(err, httpwire.ErrPositionTooLong)
		})
	})
	t.Run("a ttl under one second", func(t *testing.T) {
		sealAs(t, "/api/handles/seal", []byte("p"), time.Second-1, func(_ string, err error) bool {
			return errors.Is(err, sealed.ErrShortTTL)
		})
	})
	t.Run("Seal refuses a Public row", func(t *testing.T) {
		sealAs(t, "/api/handles/public", []byte("p"), time.Hour, func(v string, err error) bool {
			return err != nil && v == ""
		})
	})
	t.Run("outside a request", func(t *testing.T) {
		if v, err := httpwire.Seal(t.Context(), "state", []byte("p"), time.Hour); err == nil || v != "" {
			t.Errorf("Seal outside a request = %q, %v", v, err)
		}
		if _, err := httpwire.Open(t.Context(), "state", "AAAA"); !errors.Is(err, httpwire.ErrSealed) {
			t.Errorf("Open outside a request = %v, want ErrSealed", err)
		}
	})
}

// TestAKeylessSealerAnswersSealingKeyUnavailable serves a list and a
// handle row under a sealer holding no key, as an app whose key file is not
// yet created runs. Every list read, Public ones included, needs the key, so
// it answers sealing_key_unavailable before its handler runs. A handler
// whose Seal or Open meets no key answers internal_error, since only the
// binder answers that code. Open on a Public row answers ErrSealed, since no
// handle is sealed to one.
func TestAKeylessSealerAnswersSealingKeyUnavailable(t *testing.T) {
	keyed := newPageStore(t, 10)
	c := pageOf(t, keyed.get("/api/items?limit=3", sessionA)).NextCursor
	handle := sealOn(t, keyed, "/api/handles/seal", sessionA, func(ctx context.Context) string {
		v, err := httpwire.Seal(ctx, "state", []byte("payload"), time.Hour)
		if err != nil {
			return "error " + err.Error()
		}
		return v
	})
	for name, sl := range map[string]*sealed.Sealer{
		"a nil KeyFile's Sealer": (*sealed.KeyFile)(nil).Sealer(),
		"the zero Sealer":        {},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPageStore(t, 10, httpwire.WithSealer(sl))
			for name, path := range map[string]string{
				"a first page":        "/api/items?limit=3",
				"a cursor's page":     withCursor("/api/items", c, "limit", "3"),
				"a Public first page": "/api/items/public?limit=3",
			} {
				t.Run(name, func(t *testing.T) {
					n := s.ran()
					wantKeyless(t, s.get(path, sessionA))
					if s.ran() != n {
						t.Error("the handler ran")
					}
				})
			}
			for call, f := range map[string]func(context.Context) error{
				"a handler's Seal": func(ctx context.Context) error {
					_, err := httpwire.Seal(ctx, "state", []byte("payload"), time.Hour)
					return err
				},
				"a handler's Open": func(ctx context.Context) error {
					_, err := httpwire.Open(ctx, "state", handle)
					return err
				},
			} {
				t.Run(call, func(t *testing.T) {
					s.handle = func(ctx context.Context, _ handleCall) (sealedHandle, error) {
						return sealedHandle{}, f(ctx)
					}
					rec := s.get("/api/handles/seal", sessionA)
					if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
						t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
					}
				})
			}
			t.Run("Open on a Public row", func(t *testing.T) {
				got := sealOn(t, s, "/api/handles/public", sessionA, func(ctx context.Context) string {
					return describe(httpwire.Open(ctx, "state", handle))
				})
				if got != "ErrSealed" {
					t.Errorf("Open = %s, want ErrSealed", got)
				}
			})
		})
	}
}

// wantKeyless holds a list read under a keyless sealer to its answer: 503
// sealing_key_unavailable with its wait in Retry-After and retry_after_ms.
func wantKeyless(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	env := envelopeOf(t, rec)
	if rec.Code != http.StatusServiceUnavailable || env.Code != "sealing_key_unavailable" {
		t.Errorf("answered %d %q, want 503 sealing_key_unavailable", rec.Code, env.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "5" || env.RetryAfterMS != 5000 {
		t.Errorf("Retry-After %q, retry_after_ms %d; want 5 and 5000", got, env.RetryAfterMS)
	}
}

func TestCredentialAndOwnerOfARequest(t *testing.T) {
	s := newPageStore(t, 0)
	read := func(ctx context.Context) string {
		p := httpwire.PrincipalOf(ctx)
		return p.Credential() + " " + p.Owner()
	}
	for name, tc := range map[string]struct{ path, principal, want string }{
		"a session":             {"/api/handles/seal", sessionA, "s:a u:acct1"},
		"a key":                 {"/api/handles/seal", keyOne, "k:k1 k:k1"},
		"the socket":            {"/api/handles/seal", socket, "o:admin-socket o:admin-socket"},
		"a session, Public row": {"/api/handles/public", sessionA, " "},
	} {
		t.Run(name, func(t *testing.T) {
			if got := sealOn(t, s, tc.path, tc.principal, read); got != tc.want {
				t.Errorf("PrincipalOf's credential and owner = %q, want %q", got, tc.want)
			}
		})
	}
	if p := httpwire.PrincipalOf(t.Context()); p.Credential()+p.Owner() != "" {
		t.Errorf("outside a request = %+v, want empty", p)
	}
}

func TestDeriveRefusesListMisuse(t *testing.T) {
	type pageByPointer struct {
		*httpwire.Page
	}
	listRow := func(tb *httpwire.Table) *httpwire.Endpoint { return row(tb, "items.list") }
	handles := func(tb *httpwire.Table) *httpwire.Endpoint { return row(tb, "handles.seal") }
	for name, tc := range map[string]struct {
		edit func(tb *httpwire.Table)
		want []string
	}{
		"a List row with no Query":          {func(tb *httpwire.Table) { listRow(tb).Query = nil }, []string{`row "items.list"`, "Page"}},
		"a List row whose Query lacks Page": {func(tb *httpwire.Table) { listRow(tb).Query = reflect.TypeFor[jobQuery]() }, []string{`row "items.list"`, "Page"}},
		"a List row whose Query holds Page as a field": {func(tb *httpwire.Table) {
			listRow(tb).Query = reflect.TypeFor[struct {
				P httpwire.Page `json:"p"`
			}]()
		}, []string{`row "items.list"`, "Query embeds httpwire.Page"}},
		"a List row whose Response is a slice": {func(tb *httpwire.Table) { listRow(tb).Response = reflect.TypeFor[[]entry]() }, []string{`row "items.list"`, "List[T]"}},
		"a List row whose Response points to a List": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[*httpwire.List[entry]]()
		}, []string{`row "items.list"`, "List[T]"}},
		"a List row whose Response holds List as a field": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				L httpwire.List[entry] `json:"l"`
			}]()
		}, []string{`row "items.list"`, "Response is, or embeds"}},
		"a List row whose Response embeds a pointer to List": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				*httpwire.List[entry]
			}]()
		}, []string{`row "items.list"`, "Response is, or embeds"}},
		"a List row whose Response embeds List two levels down": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct{ archivedPage }]()
		}, []string{`row "items.list"`, "Response is, or embeds"}},
		"a List row whose Response embeds List and the same List two levels down": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry]
				archivedPage `json:"archived"`
			}]()
		}, []string{`row "items.list"`, "carries a List its page rules do not read", "move every other List out"}},
		"a List row whose Response embeds List under a JSON name": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry] `json:"page"`
			}]()
		}, []string{`row "items.list"`, "Response is, or embeds", "under a JSON name", "move every other List out"}},
		"a List row whose Response shadows its List's items": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry]
				Items []string `json:"items"`
			}]()
		}, []string{`row "items.list"`, "Response is, or embeds", "shadow"}},
		"a List row whose Query embeds Page hidden from JSON": {func(tb *httpwire.Table) {
			listRow(tb).Query = reflect.TypeFor[struct {
				httpwire.Page `json:"-"`
			}]()
		}, []string{`row "items.list"`, "Query embeds httpwire.Page"}},
		"a List row whose Response embeds a Null of a List": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.Null[httpwire.List[entry]]
				V string `json:"V"` // shadows the Null's own V, which its codec still writes
			}]()
		}, []string{`row "items.list"`, "Response is, or embeds", "carries a List its page rules do not read"}},
		"a row that is not List whose Query embeds Page through a helper": {func(tb *httpwire.Table) {
			handles(tb).Query = reflect.TypeFor[struct{ entryQuery }]()
		}, []string{`row "handles.seal"`, "Page"}},
		"a List row whose Response embeds List hidden from JSON": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry] `json:"-"`
			}]()
		}, []string{`row "items.list"`, "Response is, or embeds"}},
		"a List row whose Response embeds an unexported alias of List": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct{ entryList }]()
		}, []string{`row "items.list"`, "Response is, or embeds"}},
		"a List row whose Response embeds List and an alias of it under a JSON name": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry]
				entryList `json:"more"`
			}]()
		}, []string{`row "items.list"`, "carries a List its page rules do not read", "move every other List out"}},
		"a List row whose Response embeds List and holds another in a field": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry]
				Archived archivedPage `json:"archived"`
			}]()
		}, []string{`row "items.list"`, "carries a List its page rules do not read", "move every other List out"}},
		"a List row whose Response embeds List and holds Lists in a slice": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[struct {
				httpwire.List[entry]
				Pages []httpwire.List[entry] `json:"pages"`
			}]()
		}, []string{`row "items.list"`, "carries a List its page rules do not read", "move every other List out"}},
		"a List row whose items are Lists": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[httpwire.List[httpwire.List[entry]]]()
		}, []string{`row "items.list"`, "carries a List its page rules do not read", "move every other List out"}},
		"a List row whose Response holds itself": {func(tb *httpwire.Table) {
			listRow(tb).Response = reflect.TypeFor[chainedPage]()
		}, []string{`row "items.list"`, "carries a List its page rules do not read", "move every other List out"}},
		"a row that is not List whose Response holds a List in a field": {func(tb *httpwire.Table) {
			handles(tb).Response = reflect.TypeFor[struct {
				Page archivedPage `json:"page"`
			}]()
		}, []string{`row "handles.seal"`, "carries a List its page rules do not read", "make the row a List row answering the List itself"}},
		"a List row with no Response":    {func(tb *httpwire.Table) { listRow(tb).Response = nil }, []string{`row "items.list"`, "List[T]"}},
		"Page on a row that is not List": {func(tb *httpwire.Table) { handles(tb).Query = reflect.TypeFor[entryQuery]() }, []string{`row "handles.seal"`, "Page"}},
		"a List answer on a row that is not List": {func(tb *httpwire.Table) {
			handles(tb).Response = reflect.TypeFor[archivedPage]()
		}, []string{`row "handles.seal"`, "List[T]"}},
		"a List write": {func(tb *httpwire.Table) { listRow(tb).Method = http.MethodPost }, []string{`row "items.list"`, "GET"}},
		"a Raw List row": {func(tb *httpwire.Table) {
			ep := listRow(tb)
			ep.Kind, ep.ContentTypes, ep.Response = httpwire.Raw, []string{"text/csv"}, nil
		}, []string{`row "items.list"`, "JSON"}},
		"a pointer to Page": {func(tb *httpwire.Table) { listRow(tb).Query = reflect.TypeFor[pageByPointer]() }, []string{`row "items.list"`, "Page"}},
	} {
		t.Run(name, func(t *testing.T) {
			tb := pageTable(t)
			tc.edit(tb)
			_, derr := httpwire.Derive(described(tb), guardCodes)
			_, nerr := httpwire.New(described(tb), (&pageStore{}).bindings(), httpwire.WithSchema(pageDoc(t)), httpwire.WithGuard(fixtureGuard{}))
			for _, err := range []error{derr, nerr} {
				if err == nil {
					t.Fatal("accepted the table")
				}
				for _, w := range tc.want {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not name %q", err, w)
					}
				}
			}
		})
	}
	type shadowedPage struct {
		Page httpwire.List[entry] `json:"page"`
	}
	response := func(r reflect.Type) func(*httpwire.Endpoint) { return func(ep *httpwire.Endpoint) { ep.Response = r } }
	for name, edit := range map[string]func(*httpwire.Endpoint){
		"the fixture table": func(*httpwire.Endpoint) {},
		"a List embedded under an option alone": response(reflect.TypeFor[struct {
			httpwire.List[entry] `json:",omitzero"`
		}]()),
		"a List flattened from a field under the embed option": response(reflect.TypeFor[struct {
			Page httpwire.List[entry] `json:",embed"`
		}]()),
		"a List no JSON member reaches beside the bound one": response(reflect.TypeFor[struct {
			httpwire.List[entry]
			shadowedPage
			Page string `json:"page"`
		}]()),
		"a Query embedding Page through a helper": func(ep *httpwire.Endpoint) { ep.Query = reflect.TypeFor[struct{ entryQuery }]() },
	} {
		t.Run(name, func(t *testing.T) {
			tb := pageTable(t)
			edit(listRow(tb))
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v", err)
			}
		})
	}
}
