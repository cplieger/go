package httpwire_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
)

func TestASearchFindsWhatAPersonMeans(t *testing.T) {
	for typed, want := range map[httpwire.Search][]string{
		"":                       nil,
		" ' ":                    nil,
		"pokemon Movie":          {"pokemon", "movie"},
		"Movie movie MOVIE":      {"movie"},
		`"No Restarts" january`:  {"no restarts", "january"},
		"“No Restarts” january":  {"no restarts", "january"}, // as a phone writes it
		"„No Restarts“ january":  {"no restarts", "january"},
		"17” Screen":             {`17"`, "screen"},
		`12" vinyl 7" single`:    {`12"`, "vinyl", `7"`, "single"},
		`17" "one two"`:          {`17"`, "one two"},
		`מנכ"ל צה"ל`:             {`מנכ"ל`, `צה"ל`},
		"电影“速度与激情”":              {"电影", "速度与激情"},
		"«Pas  de repos »":       {"pas de repos"},
		`17" screen`:             {`17"`, "screen"},
		`"one two" 17" three`:    {"one two", `17"`, "three"},
		`"" "  " x`:              {"x"},
		"Ocean's 50% under_line": {"oceans", "50%", "under_line"},
	} {
		if got := typed.Pieces(); !slices.Equal(got, want) {
			t.Errorf("%q has the pieces %q, want %q", typed, got, want)
		}
	}
	for _, tc := range []struct {
		typed httpwire.Search
		finds bool
	}{
		{"pokemon", true},
		{"first pokemon", true}, // in any order
		{"pokemon films", true}, // each in another field
		{"pokemon second", false},
		{`"pokemon the"`, false}, // the colon stands between them
		{`"the first"`, true},
		{"", true},
		{"'", true},
	} {
		if got := tc.typed.Finds("Pokémon: The First Movie", "/films/animation"); got != tc.finds {
			t.Errorf("%q finds it: %v, want %v", tc.typed, got, tc.finds)
		}
	}
	for typed, title := range map[httpwire.Search]string{"17” screen": `17" Screen`, `17" screen`: "17” Screen", "צה”ל": `צה"ל`} {
		if !typed.Finds(title) {
			t.Errorf("%q does not find %q", typed, title)
		}
	}
	if httpwire.Search("x").Finds() {
		t.Error("a word is found in no field at all")
	}
}

var tuneFirst = "-updated"

type (
	tuneSort   string
	plainSort  string
	oneWaySort string
	worstSort  string
	bestSort   string
)

func (tuneSort) Values() []string   { return httpwire.Orders(tuneFirst, "title", httpwire.BestMatch) }
func (plainSort) Values() []string  { return httpwire.Orders("title") }
func (oneWaySort) Values() []string { return []string{"title", "-title", "updated"} }

func (bestSort) Values() []string      { return httpwire.Orders(httpwire.BestMatch) }
func (bestSort) Bytes() (lo, hi int)   { return 1, 16 }
func (worstSort) Values() []string     { return httpwire.Orders("-match", "title") }
func (worstSort) Bytes() (lo, hi int)  { return 1, 16 }
func (tuneSort) Bytes() (lo, hi int)   { return 1, 16 }
func (oneWaySort) Bytes() (lo, hi int) { return 1, 16 }

type (
	tuneState  string
	tuneStates []tuneState
	freeText   string
)

func (tuneState) Bytes() (lo, hi int)  { return 1, 16 }
func (tuneStates) Count() (lo, hi int) { return 0, 4 }
func (freeText) Bytes() (lo, hi int)   { return 1, 16 }

func TestTheOrderOfAList(t *testing.T) {
	if got, want := tuneSort("").Values(), []string{"-updated", "updated", "title", "-title", "match"}; !slices.Equal(got, want) {
		t.Errorf("Orders gives %q, want %q", got, want)
	}
	for _, tc := range []struct {
		sort tuneSort
		q    httpwire.Search
		name string
		down bool
	}{
		{"", "", "updated", true},
		{"", "x", "match", false},
		{"title", "x", "title", false},
		{"-title", "", "title", true},
		{"match", "x", "match", false},
		{"match", "", "updated", true}, // there is nothing to match
		{"", "'", "updated", true},
	} {
		if name, down := httpwire.OrderOf(tc.sort, tc.q); name != tc.name || down != tc.down {
			t.Errorf("sort %q with q %q: %s %v, want %s %v", tc.sort, tc.q, name, down, tc.name, tc.down)
		}
	}
	if name, down := httpwire.OrderOf(plainSort(""), "x"); name != "title" || down {
		t.Errorf("a list that knows no best hit: %s %v, want its first order", name, down)
	}
}

func TestTheNumbersBehindAFilter(t *testing.T) {
	var c httpwire.Counted
	c.Count("state", map[string]int64{"open": 2, "merged": 0})
	many := map[string]int64{"most": 9}
	for i := range 101 {
		many[fmt.Sprintf("tag%03d", i)] = 1
	}
	c.Count("tag", many)
	if got := c.Counts["tag"]; len(got) != 100 || got["most"] != 9 || got["tag000"] != 1 || got["tag099"] != 0 || !slices.Equal(c.CountsMore, []string{"tag"}) {
		t.Errorf("of 102 values: %d kept, %v have more, want the 100 most frequent, by name where they are equal", len(got), c.CountsMore)
	}
	if got := c.Counts["state"]; !reflect.DeepEqual(got, map[string]httpwire.Tally{"open": 2, "merged": 0}) {
		t.Errorf("the states: %v", got)
	}
}

type (
	tuneQuery struct {
		httpwire.Page
		httpwire.AskCounts
		Q     httpwire.Search `json:"q,omitempty"`
		Sort  tuneSort        `json:"sort,omitempty"`
		State tuneStates      `json:"state,omitempty"`
	}
	tuneList struct {
		httpwire.List[string]
		httpwire.Counted
	}
)

// tuneRow is a list that is searched, sorted and counted.
func tuneRow() httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: "tunes.list", Method: http.MethodGet, Path: "/tunes", Summary: "List the tunes", Description: "Lists them.",
		Query: reflect.TypeFor[tuneQuery](), Response: reflect.TypeFor[tuneList](), Access: public, List: true, Searches: []string{"title", "path"},
	}
}

func tunes(t *testing.T, edit func(*httpwire.Endpoint)) *httpwire.Table {
	t.Helper()
	ep := tuneRow()
	edit(&ep)
	return described(&httpwire.Table{Prefix: "/api", Catalog: newCatalog(t, nil), Endpoints: []httpwire.Endpoint{ep}})
}

type getTunes func(query string) (int, tuneList, string)

// serveTunes serves the list, with cursors that a restart keeps.
func serveTunes(t *testing.T) getTunes {
	t.Helper()
	all := []string{"Alpha", "Bêta", "Beta two"}
	api, err := httpwire.New(tunes(t, func(*httpwire.Endpoint) {}), []httpwire.Binding{httpwire.Bind("tunes.list", func(_ context.Context, c httpwire.Call[httpwire.None, tuneQuery, httpwire.None, httpwire.None]) (out tuneList, err error) {
		pos, _, err := c.OpenCursor(nil)
		if err != nil {
			return out, err
		}
		found := slices.DeleteFunc(slices.Clone(all), func(s string) bool { return !c.Query.Q.Finds(s) })
		if _, down := httpwire.OrderOf(c.Query.Sort, c.Query.Q); down {
			slices.Reverse(found)
		}
		out.Total, out.Offset = int64(len(found)), int64(len(pos))
		out.Items = found[len(pos):min(len(pos)+c.Limit, len(found))]
		if n := len(pos) + len(out.Items); n < len(found) {
			if out.NextCursor, err = c.SealNext(make([]byte, n)); err != nil {
				return out, err
			}
		}
		if len(pos) > 0 {
			out.PrevCursor, err = c.SealPrev(nil)
		}
		if c.Query.Counts {
			out.Count("state", map[string]int64{"open": out.Total})
		}
		return out, err
	})}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithSealer(sealed.New([32]byte{1})))
	if err != nil {
		t.Fatal(err)
	}
	return func(query string) (int, tuneList, string) {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, request(http.MethodGet, "/api/tunes?"+query, ""))
		var v tuneList
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		return rec.Code, v, rec.Body.String()
	}
}

// A page that was open while the app got another first order goes on in no list
// that is sorted in two ways.
func TestACursorEndsWithTheFirstOrder(t *testing.T) {
	_, first, _ := serveTunes(t)("limit=2")
	if code, _, body := serveTunes(t)("limit=2&cursor=" + first.NextCursor); code != http.StatusOK {
		t.Fatalf("after a restart: %d %s", code, body)
	}
	defer func(was string) { tuneFirst = was }(tuneFirst)
	tuneFirst = "added"
	if code, _, body := serveTunes(t)("limit=2&cursor=" + first.NextCursor); code != http.StatusBadRequest || !strings.Contains(body, `"cursor_invalid"`) {
		t.Errorf("after an update with another first order: %d %s", code, body)
	}
}

func TestAListIsSearchedSortedAndCounted(t *testing.T) {
	get := serveTunes(t)
	if code, v, body := get("q=beta&sort=title"); code != http.StatusOK || !slices.Equal(v.Items, []string{"Bêta", "Beta two"}) || strings.Contains(body, "counts") {
		t.Errorf("a search: %d %s", code, body)
	}
	if code, v, body := get(""); code != http.StatusOK || !slices.Equal(v.Items, []string{"Beta two", "Bêta", "Alpha"}) {
		t.Errorf("without a query: %d %s", code, body)
	}
	if code, _, body := get("q="); code != http.StatusBadRequest {
		t.Errorf("an empty search, which a client leaves out: %d %s", code, body)
	}
	if code, _, body := get("sort=size"); code != http.StatusBadRequest {
		t.Errorf("an order the list does not have: %d %s", code, body)
	}

	// A page asks for the numbers once, and its next page is still the next one.
	code, first, body := get("sort=title&limit=2&counts=true")
	if code != http.StatusOK || first.Counts["state"]["open"] != 3 || first.NextCursor == "" {
		t.Fatalf("with the numbers: %d %s", code, body)
	}
	if code, v, body := get("sort=title&limit=2&cursor=" + first.NextCursor); code != http.StatusOK || !slices.Equal(v.Items, []string{"Beta two"}) {
		t.Errorf("the next page without them: %d %s", code, body)
	}
	for _, other := range []string{"sort=-title", "sort=title&q=beta", "sort=title&state=open", ""} {
		if code, _, body := get(other + "&limit=2&cursor=" + first.NextCursor); code != http.StatusBadRequest || !strings.Contains(body, `"cursor_invalid"`) {
			t.Errorf("the cursor in the list %q: %d %s", other, code, body)
		}
	}
}

func TestDeriveHoldsAListToTheOneForm(t *testing.T) {
	type (
		plainQ struct {
			httpwire.Page
			Q freeText `json:"q,omitempty"`
		}
		otherName struct {
			httpwire.Page
			Find httpwire.Search `json:"find,omitempty"`
		}
		freeSort struct {
			httpwire.Page
			Sort freeText `json:"sort,omitempty"`
		}
		oneWay struct {
			httpwire.Page
			Sort oneWaySort `json:"sort,omitempty"`
		}
		bestOnly struct {
			httpwire.Page
			Sort bestSort `json:"sort,omitempty"`
		}
		worstFirst struct {
			httpwire.Page
			Sort worstSort `json:"sort,omitempty"`
		}
		ownCounts struct {
			httpwire.Page
			Counts bool `json:"counts,omitempty"`
		}
		counting struct {
			httpwire.Page
			httpwire.AskCounts
		}
	)
	list := reflect.TypeFor[httpwire.List[string]]()
	for name, tc := range map[string]struct {
		edit func(*httpwire.Endpoint)
		want string
	}{
		"q is plain text": {func(ep *httpwire.Endpoint) { ep.Query, ep.Response, ep.Searches = reflect.TypeFor[plainQ](), list, nil }, `"q" is a httpwire_test.freeText`},
		"another name":    {func(ep *httpwire.Endpoint) { ep.Query, ep.Response = reflect.TypeFor[otherName](), list }, `"find" is a httpwire.Search`},
		"sort is plain text": {func(ep *httpwire.Endpoint) {
			ep.Query, ep.Response, ep.Searches = reflect.TypeFor[freeSort](), list, nil
		}, "without Values"},
		"one way only": {func(ep *httpwire.Endpoint) { ep.Query, ep.Response, ep.Searches = reflect.TypeFor[oneWay](), list, nil }, `"updated"`},
		"numbers nobody gives": {func(ep *httpwire.Endpoint) {
			ep.Query, ep.Response, ep.Searches = reflect.TypeFor[counting](), list, nil
		}, "both or neither"},
		"fields without a q": {func(ep *httpwire.Endpoint) { ep.Query, ep.Response = reflect.TypeFor[httpwire.Page](), list }, "Searches"},
		"the best hits alone": {func(ep *httpwire.Endpoint) {
			ep.Query, ep.Response, ep.Searches = reflect.TypeFor[bestOnly](), list, nil
		}, "BestMatch"},
		"the worst hits first": {func(ep *httpwire.Endpoint) {
			ep.Query, ep.Response, ep.Searches = reflect.TypeFor[worstFirst](), list, nil
		}, `"-match"`},
		"numbers of its own": {func(ep *httpwire.Endpoint) {
			ep.Query, ep.Response, ep.Searches = reflect.TypeFor[ownCounts](), list, nil
		}, "both or neither"},
		"a field twice":        {func(ep *httpwire.Endpoint) { ep.Searches = []string{"title", "title"} }, `"title"`},
		"a field with no name": {func(ep *httpwire.Endpoint) { ep.Searches = []string{"The title"} }, `"The title"`},
	} {
		_, err := httpwire.Derive(tunes(t, tc.edit), nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want it refused with %s", name, err, tc.want)
		}
	}
	if _, err := httpwire.Derive(tunes(t, func(ep *httpwire.Endpoint) { ep.Searches = nil }), nil); err != nil {
		t.Errorf("a search that says in words how it finds: %v", err)
	}
}

func FuzzSearch(f *testing.F) {
	for _, s := range []string{"pokemon", `"no restarts" january`, `17" x`, `“a b” 'c`, "\xff\"", "ß ﬁ ŉ"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		s := httpwire.Search(in)
		p := s.Pieces()
		if slices.ContainsFunc(p, func(x string) bool { return strings.TrimSpace(x) == "" }) {
			t.Errorf("%q has an empty piece: %q", in, p)
		}
		if text := strings.Join(p, " "); !s.Finds(text) {
			t.Errorf("%q does not find its own pieces %q", in, p)
		}
	})
}
