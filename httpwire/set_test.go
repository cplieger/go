package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// The set-typed list: a list type declaring Set() bool
// (true) is a set. The binder sorts its members by their wire text and
// drops repeats before Count and the handler, in a query and a JSON body
// alike, so a page cursor binds the set. A list without the method keeps
// its order and its repeats.
type (
	setTag string
	// tagSet is a set of one or two tags.
	tagSet []setTag
	// tagList is an ordered list of one or two tags.
	tagList []setTag
	setNum  int16
	// numSet is a set of one to three numbers.
	numSet   []setNum
	tagGroup struct {
		Tags tagSet `json:"tags"`
	}
	setBody struct {
		Tags   tagSet            `json:"tags"`
		Order  tagList           `json:"order,omitempty"`
		Nums   numSet            `json:"nums,omitempty"`
		Groups []tagGroup        `json:"groups,omitempty"`
		ByName map[string]tagSet `json:"by_name,omitempty"`
	}
	setQuery struct {
		httpwire.Page
		Kind  tagSet  `json:"kind"`
		Order tagList `json:"order,omitempty"`
	}
	setCall = httpwire.Call[noP, setQuery, noB, noH]
)

func (setTag) Bytes() (lo, hi int)   { return 1, 8 }
func (tagSet) Count() (lo, hi int)   { return 1, 2 }
func (tagSet) Set() bool             { return true }
func (tagList) Count() (lo, hi int)  { return 1, 2 }
func (setNum) Range() (lo, hi int64) { return 0, 100 }
func (numSet) Count() (lo, hi int)   { return 1, 3 }
func (numSet) Set() bool             { return true }

func TestSetBody(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want string   // the decoded value as JSON, "" when refused
		refs []string // path=code
	}{
		"a set is sorted and loses its repeats": {`{"tags":["b","a","b"]}`, `{"tags":["a","b"]}`, nil},
		"Count counts distinct members":         {`{"tags":["a","a","a"]}`, `{"tags":["a"]}`, nil},
		"more distinct members than Count":      {`{"tags":["a","b","c"]}`, "", []string{"tags=range"}},
		"a refused member keeps its sent index": {`{"tags":["b",""]}`, "", []string{"tags[1]=range"}},
		"an ordered list keeps its order":       {`{"tags":["a"],"order":["b","a"]}`, `{"tags":["a"],"order":["b","a"]}`, nil},
		"an ordered list counts its repeats":    {`{"tags":["a"],"order":["a","a","a"]}`, "", []string{"order=range"}},
		// The wire text of 10 sorts before that of 9.
		"numbers sort by their wire text": {`{"tags":["a"],"nums":[9,10,9]}`, `{"tags":["a"],"nums":[10,9]}`, nil},
		"a set inside a list and a map": {
			`{"tags":["a"],"groups":[{"tags":["b","a"]}],"by_name":{"x":["b","a","a"]}}`,
			`{"tags":["a"],"groups":[{"tags":["a","b"]}],"by_name":{"x":["a","b"]}}`, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			v, refused := httpwire.DecodeBodyAs(reflect.TypeFor[setBody](), []byte(tc.body))
			var got []string
			for _, f := range refused {
				got = append(got, f.Path+"="+string(f.Code))
			}
			if !slices.Equal(got, tc.refs) {
				t.Fatalf("refused %v, want %v", got, tc.refs)
			}
			if tc.want == "" {
				return
			}
			b, err := json.Marshal(v)
			if err != nil || string(b) != tc.want {
				t.Errorf("decoded %s (%v), want %s", b, err, tc.want)
			}
		})
	}
}

type (
	// setOnText declares Set on a type that is no list.
	setOnText string
	// orderedSet answers false, which makes no set.
	orderedSet []setTag
	// groupSet is a set of structs, which have no wire text.
	groupSet []tagGroup
	// textMember decodes from text itself, so its wire text is not its
	// value's.
	textMember struct{ v string }
	textSet    []textMember
	// ownSet decodes its own JSON, which the binder never sorts.
	ownSet  []setTag
	boolSet []bool
)

func (setOnText) Set() bool                        { return true }
func (setOnText) Bytes() (lo, hi int)              { return 1, 8 }
func (orderedSet) Set() bool                       { return false }
func (orderedSet) Count() (lo, hi int)             { return 1, 2 }
func (groupSet) Set() bool                         { return true }
func (groupSet) Count() (lo, hi int)               { return 1, 2 }
func (m *textMember) UnmarshalText(b []byte) error { m.v = string(b); return nil }
func (m textMember) MarshalText() ([]byte, error)  { return []byte(m.v), nil }
func (textMember) Bytes() (lo, hi int)             { return 1, 8 }
func (textSet) Set() bool                          { return true }
func (textSet) Count() (lo, hi int)                { return 1, 2 }
func (ownSet) Set() bool                           { return true }
func (s *ownSet) UnmarshalJSON(b []byte) error     { return json.Unmarshal(b, (*[]setTag)(s)) }
func (boolSet) Set() bool                          { return true }
func (boolSet) Count() (lo, hi int)                { return 1, 2 }

// Derive refuses a Set it cannot honour: on a type that is no slice, one
// answering false, one whose members have no wire text of their own
// (structs, a type decoding from text itself), and one on a type that
// decodes its own JSON, whose members the binder never reads.
func TestDeriveRefusesSets(t *testing.T) {
	for name, tc := range map[string]struct {
		t    reflect.Type
		want string // the type the refusal names, "" for none
	}{
		"a set of strings":      {reflect.TypeFor[struct{ F tagSet }](), ""},
		"a set of integers":     {reflect.TypeFor[struct{ F numSet }](), ""},
		"a set of bools":        {reflect.TypeFor[struct{ F boolSet }](), ""},
		"Set on no slice":       {reflect.TypeFor[struct{ F setOnText }](), "setOnText"},
		"Set answering false":   {reflect.TypeFor[struct{ F orderedSet }](), "orderedSet"},
		"a set of structs":      {reflect.TypeFor[struct{ F groupSet }](), "groupSet"},
		"a set of text types":   {reflect.TypeFor[struct{ F textSet }](), "textSet"},
		"a set decoding itself": {reflect.TypeFor[struct{ F ownSet }](), "ownSet"},
	} {
		t.Run(name, func(t *testing.T) {
			problems := httpwire.RequestTypeProblems(tc.t)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Errorf("problems %v, want none", problems)
				}
				return
			}
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) && strings.Contains(p, "Set") }) {
				t.Errorf("problems %v, want one naming %s's Set", problems, tc.want)
			}
		})
	}
}

// setPages serves one session List row over keys 1 to 10, recording the
// Query each call saw.
type setPages struct {
	api   *httpwire.API
	mu    sync.Mutex
	calls []setQuery
}

func newSetPages(t *testing.T) *setPages {
	t.Helper()
	s := &setPages{}
	keys := span(1, 10)
	tb := &httpwire.Table{
		Schemes: fixtureSchemes(), Prefix: "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{{
			Name: "items.sets", Method: http.MethodGet, Path: "/sets", Summary: "List items by tag", Description: "Lists the items of some tags.",
			Query: reflect.TypeFor[setQuery](), Response: reflect.TypeFor[httpwire.List[entry]](), Access: session, List: true,
		}},
	}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("items.sets", func(_ context.Context, c setCall) (httpwire.List[entry], error) {
			s.mu.Lock()
			s.calls = append(s.calls, c.Query)
			s.mu.Unlock()
			return scanPage(keys, c)
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(pageGuard{}), httpwire.WithCursorOwner(pageOwner), httpwire.WithSealer(pageSealer))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.api = api
	return s
}

func (s *setPages) get(query, cursor string) *httptest.ResponseRecorder {
	target := "/api/sets?" + query + "&limit=4"
	if cursor != "" {
		target += "&cursor=" + url.QueryEscape(cursor)
	}
	r := gatedRequest(http.MethodGet, target, nil)
	r.Header.Set("Principal", sessionA)
	return answer(s.api, r)
}

func (s *setPages) last() setQuery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[len(s.calls)-1]
}

func TestSetQuery(t *testing.T) {
	t.Run("a set's cursor opens under the set reordered or repeated", func(t *testing.T) {
		s := newSetPages(t)
		first := pageOf(t, s.get("kind=b&kind=a", ""))
		if got := s.last().Kind; !slices.Equal(got, tagSet{"a", "b"}) {
			t.Errorf("the handler saw kind %v, want [a b]", got)
		}
		for _, q := range []string{"kind=a&kind=b", "kind=b&kind=a&kind=b"} {
			wantPage(t, pageOf(t, s.get(q, first.NextCursor)), span(5, 8), 4, 10)
			if got := s.last().Kind; !slices.Equal(got, tagSet{"a", "b"}) {
				t.Errorf("%s: the handler saw kind %v, want [a b]", q, got)
			}
		}
	})
	t.Run("an ordered list binds its order", func(t *testing.T) {
		s := newSetPages(t)
		first := pageOf(t, s.get("kind=a&order=y&order=x", ""))
		if got := s.last().Order; !slices.Equal(got, tagList{"y", "x"}) {
			t.Errorf("the handler saw order %v, want [y x]", got)
		}
		res := s.get("kind=a&order=x&order=y", first.NextCursor)
		if env := envelopeOf(t, res); res.Code != http.StatusBadRequest || env.Code != "cursor_invalid" {
			t.Errorf("answered %d %q, want 400 cursor_invalid", res.Code, env.Code)
		}
	})
	t.Run("Count counts a set's distinct members", func(t *testing.T) {
		s := newSetPages(t)
		pageOf(t, s.get("kind=a&kind=b&kind=a", ""))
		res := s.get("kind=a&kind=b&kind=a&kind=c", "")
		env := envelopeOf(t, res)
		want := []httpwire.EnvelopeField{{Path: "kind[3]", Code: errcode.FieldRange}}
		if res.Code != http.StatusBadRequest || env.Code != "bad_query" || len(env.Fields) != 1 ||
			env.Fields[0].Path != want[0].Path || env.Fields[0].Code != want[0].Code {
			t.Errorf("answered %d %q %+v, want 400 bad_query at kind[3]", res.Code, env.Code, env.Fields)
		}
	})
}

// setAnswer holds sets where an answer can reach them, beside an ordered
// list.
type setAnswer struct {
	Tags   tagSet                `json:"tags"`
	Order  tagList               `json:"order"`
	Groups []tagGroup            `json:"groups"`
	Maybe  httpwire.Null[tagSet] `json:"maybe"`
	ByName map[string]tagSet     `json:"by_name"`
	Nums   *numSet               `json:"nums"`
}

// An answer's set is written in the canonical form the binder gives a
// request, so it keeps the uniqueItems the document publishes; an ordered
// list keeps its order and repeats, and the handler's value is left as it
// answered it.
func TestSetAnswer(t *testing.T) {
	nums := numSet{9, 10, 9}
	given := setAnswer{
		Tags: tagSet{"a", "a", "b"}, Order: tagList{"b", "a", "b"},
		Groups: []tagGroup{{Tags: tagSet{"b", "a"}}},
		Maybe:  httpwire.Null[tagSet]{V: tagSet{"b", "a", "b"}, Valid: true},
		ByName: map[string]tagSet{"x": {"b", "a", "a"}},
		Nums:   &nums,
	}
	tb := &httpwire.Table{
		Schemes: fixtureSchemes(), Prefix: "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{{
			Name: "items.tags", Method: http.MethodGet, Path: "/tags", Summary: "Read the tags", Description: "Reads the tags.",
			Response: reflect.TypeFor[setAnswer](), Access: session,
		}},
	}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("items.tags", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (setAnswer, error) {
			return given, nil
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(pageGuard{}), httpwire.WithCursorOwner(pageOwner), httpwire.WithSealer(pageSealer))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r := gatedRequest(http.MethodGet, "/api/tags", nil)
	r.Header.Set("Principal", sessionA)
	res := answer(api, r)
	want := `{"tags":["a","b"],"order":["b","a","b"],"groups":[{"tags":["a","b"]}],"maybe":["a","b"],"by_name":{"x":["a","b"]},"nums":[10,9]}`
	if res.Code != http.StatusOK || !jsonSame(t, res.Body.Bytes(), []byte(want)) {
		t.Errorf("answered %d %s, want 200 %s", res.Code, res.Body, want)
	}
	if !slices.Equal(given.Tags, tagSet{"a", "a", "b"}) || !slices.Equal(given.Groups[0].Tags, tagSet{"b", "a"}) ||
		!slices.Equal(given.ByName["x"], tagSet{"b", "a", "a"}) || !slices.Equal(nums, numSet{9, 10, 9}) {
		t.Errorf("the handler's value changed to %+v", given)
	}
}

type (
	// nullNode reaches itself through a Null declared before its set.
	nullNode struct {
		Next httpwire.Null[*nullNode] `json:"next"`
		Tags tagSet                   `json:"tags"`
	}
	// listNode reaches itself through a slice declared before its set.
	listNode struct {
		Kids []listNode `json:"kids"`
		Tags tagSet     `json:"tags"`
	}
	// mapNode reaches itself through a map declared before its set.
	mapNode struct {
		Kids map[string]mapNode `json:"kids"`
		Tags tagSet             `json:"tags"`
	}
)

// The binder sorts the sets a recursive type holds at every depth: a type
// it reaches again while still reading it holds a set as surely as one it
// has read.
func TestTheBinderSortsTheSetsOfARecursiveType(t *testing.T) {
	sorted := tagSet{"a", "b"}
	for name, c := range map[string]struct {
		t    reflect.Type
		body string
		kids func(v any) []tagSet
	}{
		"through a Null": {reflect.TypeFor[nullNode](), `{"next":{"next":null,"tags":["b","a"]},"tags":["b","a"]}`, func(v any) []tagSet {
			n := v.(nullNode)
			return []tagSet{n.Tags, n.Next.V.Tags}
		}},
		"through a slice": {reflect.TypeFor[listNode](), `{"kids":[{"kids":[],"tags":["b","a"]}],"tags":["b","a"]}`, func(v any) []tagSet {
			n := v.(listNode)
			return []tagSet{n.Tags, n.Kids[0].Tags}
		}},
		"through a map": {reflect.TypeFor[mapNode](), `{"kids":{"x":{"kids":{},"tags":["b","a"]}},"tags":["b","a"]}`, func(v any) []tagSet {
			n := v.(mapNode)
			return []tagSet{n.Tags, n.Kids["x"].Tags}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			v, refused := httpwire.DecodeBodyAs(c.t, []byte(c.body))
			if len(refused) != 0 {
				t.Fatalf("refused %v", refused)
			}
			for depth, got := range c.kids(v) {
				if !slices.Equal(got, sorted) {
					t.Errorf("depth %d holds %v, want %v", depth, got, sorted)
				}
			}
			// The answer is a fact of the type, kept for the process
			// once a decode has searched it.
			if !httpwire.HoldsSetKnown(c.t) {
				t.Errorf("no answer is kept for %v after a decode", c.t)
			}
		})
	}
}

// skipsSelf holds a set beside a field encoding/json never reads, whose
// type points to itself.
type skipsSelf struct {
	Tags tagSet `json:"tags"`
	Self pp     `json:"-"`
}

// The binder sorts a body's sets beside a field encoding/json never reads,
// whatever that field's type, within a second.
func TestTheBinderSortsBesideAFieldItNeverReads(t *testing.T) {
	done := make(chan any, 1)
	go func() {
		v, _ := httpwire.DecodeBodyAs(reflect.TypeFor[skipsSelf](), []byte(`{"tags":["b","a"]}`))
		done <- v
	}()
	select {
	case v := <-done:
		if got, _ := v.(skipsSelf); !slices.Equal(got.Tags, tagSet{"a", "b"}) {
			t.Errorf("decoded %+v, want the tags sorted", v)
		}
	case <-time.After(time.Second):
		t.Fatal("the decode did not end within a second")
	}
}
