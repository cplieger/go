package httpwire_test

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cplieger/go/httpwire"
)

var baseConcepts = []string{"envelope", "wire-version", "request-id", "transport"}

// everyConcept is httpwire's concept order, which every document keeps.
var everyConcept = []string{
	"envelope", "wire-version", "request-id", "accounts", "bodies", "paging", "searching",
	"idempotency", "if-match", "resend", "conditional", "streams", "transport",
}

// conceptTable is a table of one Public read, which carries only the
// concepts every API has, plus the rows and schemes a case adds.
func conceptTable(t *testing.T, schemes []httpwire.Scheme, feed bool, rows ...httpwire.Endpoint) *httpwire.Table {
	t.Helper()
	tb := &httpwire.Table{
		Prefix: "/api", Catalog: fixtureCatalog(t), Schemes: schemes,
		Endpoints: append([]httpwire.Endpoint{{
			Name: "status.get", Method: http.MethodGet, Path: "/status", Summary: "Read the status", Description: "Reads the status.",
			Response: reflect.TypeFor[job](), Access: public,
		}}, rows...),
	}
	if feed {
		tb.Lists = public
	}
	d, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

func listRow() httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: "items.list", Method: http.MethodGet, Path: "/items", Summary: "List items", Description: "Lists the items.",
		Query: reflect.TypeFor[entryQuery](), Response: reflect.TypeFor[httpwire.List[entry]](), Access: public, List: true,
	}
}

func conditionalRow() httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: "files.get", Method: http.MethodGet, Path: "/files/{id}", Summary: "Read a file", Description: "Reads a file.",
		Params: reflect.TypeFor[transportID](), Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: public, Conditional: true,
	}
}

func conceptIDs(cs []httpwire.Concept) []string {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}
	return ids
}

func TestConcepts(t *testing.T) {
	key := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"key"}, Scope: "operate"}
	with := func(ids ...string) []string {
		return slices.DeleteFunc(slices.Clone(everyConcept), func(id string) bool {
			return !slices.Contains(baseConcepts, id) && !slices.Contains(ids, id)
		})
	}
	for name, tc := range map[string]struct {
		schemes []httpwire.Scheme
		row     *httpwire.Endpoint
		want    []string
		feed    bool
	}{
		"a Public read": {want: baseConcepts},
		"a Session row": {
			schemes: fixtureSchemes(),
			row: &httpwire.Endpoint{
				Name: "me.get", Method: http.MethodGet, Path: "/me", Summary: "Read me", Description: "Reads the signed-in account.",
				Response: reflect.TypeFor[job](), Access: session,
			},
			want: with("accounts"),
		},
		"a Scoped row on a cookie scheme": {
			schemes: fixtureSchemes(),
			row: &httpwire.Endpoint{
				Name: "ops.get", Method: http.MethodGet, Path: "/ops", Summary: "Read ops", Description: "Reads the operations.",
				Response: reflect.TypeFor[job](), Access: httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session"}, Scope: "read"},
			},
			want: with("accounts"),
		},
		"a Scoped row on a bearer scheme": {
			schemes: []httpwire.Scheme{keyScheme},
			row: &httpwire.Endpoint{
				Name: "ops.get", Method: http.MethodGet, Path: "/ops", Summary: "Read ops", Description: "Reads the operations.",
				Response: reflect.TypeFor[job](), Access: key,
			},
			want: baseConcepts,
		},
		"a JSON body": {
			row: &httpwire.Endpoint{
				Name: "notes.add", Method: http.MethodPost, Path: "/notes/add", Summary: "Add a note", Description: "Adds a note.",
				Request: reflect.TypeFor[startRequest](), Response: reflect.TypeFor[job](), Access: public,
			},
			want: with("bodies", "resend"),
		},
		"a bytes body": {
			row: &httpwire.Endpoint{
				Name: "files.upload", Method: http.MethodPost, Path: "/files/{id}/upload", Summary: "Store a file", Description: "Stores a file.",
				Params: reflect.TypeFor[transportID](), RequestTypes: []string{"image/png"}, Access: public,
			},
			want: with("bodies", "resend"),
		},
		"a List row":        {row: new(listRow()), want: with("paging")},
		"a Conditional row": {row: new(conditionalRow()), want: with("conditional")},
		"a Keyed row": {
			schemes: []httpwire.Scheme{keyScheme},
			row: &httpwire.Endpoint{
				Name: "jobs.launch", Method: http.MethodPost, Path: "/jobs/launch", Summary: "Launch a job", Description: "Launches a job.",
				Request: reflect.TypeFor[startRequest](), Response: reflect.TypeFor[job](), Status: http.StatusAccepted, Access: key, Keyed: true,
			},
			want: with("bodies", "idempotency", "resend"),
		},
		"an IfMatch row": {
			schemes: []httpwire.Scheme{keyScheme},
			row: &httpwire.Endpoint{
				Name: "settings.save", Method: http.MethodPut, Path: "/settings", Summary: "Save settings", Description: "Saves the settings.",
				Request: reflect.TypeFor[otherBody](), Access: key, IfMatch: true,
			},
			want: with("bodies", "if-match", "resend"),
		},
		"a Stream row": {
			row: &httpwire.Endpoint{
				Name: "live.stream", Method: http.MethodGet, Path: "/stream", Summary: "Stream", Description: "Streams changes.",
				Kind: httpwire.Stream, Access: public, Events: []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[changed]()}},
			},
			want: with("streams"),
		},
		"a list that is searched": {row: new(tuneRow()), want: with("paging", "searching")},
		"a row with Changes": {
			feed: true,
			row: &httpwire.Endpoint{
				Name: "items.get", Method: http.MethodGet, Path: "/items", Summary: "Read the items", Description: "Reads the items.",
				Response: reflect.TypeFor[job](), Access: public, Changes: []string{"items"},
			},
			want: with("streams"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			var rows []httpwire.Endpoint
			if tc.row != nil {
				rows = append(rows, *tc.row)
			}
			if got := conceptIDs(httpwire.Concepts(conceptTable(t, tc.schemes, tc.feed, rows...))); !slices.Equal(got, tc.want) {
				t.Errorf("Concepts = %v, want %v", got, tc.want)
			}
		})
	}

	every := everyFeatureTable(t)
	all := httpwire.Concepts(every)
	t.Run("every feature", func(t *testing.T) {
		if got := conceptIDs(all); !slices.Equal(got, everyConcept) {
			t.Errorf("Concepts = %v, want %v", got, everyConcept)
		}
	})
	t.Run("a table Derive did not return", func(t *testing.T) {
		cp := *every
		for name, tb := range map[string]*httpwire.Table{"nil": nil, "underived": fixtureTable(t), "a copy of a derived one": &cp} {
			if got := httpwire.Concepts(tb); got != nil {
				t.Errorf("%s: Concepts = %v, want nil", name, conceptIDs(got))
			}
		}
	})
	t.Run("a fresh slice per call", func(t *testing.T) {
		first := httpwire.Concepts(every)
		first[0].Title, first[0].Description = "changed", "changed"
		if again := httpwire.Concepts(every); again[0].Title == "changed" || again[0].Description == "changed" {
			t.Error("an edit of one call's answer reached the next")
		}
	})
	t.Run("the concepts keep their grammar", func(t *testing.T) {
		for _, p := range conceptProblems(all) {
			t.Error(p)
		}
	})
	t.Run("each body is its file and no file is orphaned", func(t *testing.T) {
		files, err := os.ReadDir("docs/concepts")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range files {
			names = append(names, f.Name())
		}
		var want []string
		for _, c := range all {
			want = append(want, c.ID+".md")
			b, err := os.ReadFile("docs/concepts/" + c.ID + ".md")
			if err != nil || string(b) != c.Description {
				t.Errorf("concept %q: its body is not docs/concepts/%s.md (%v)", c.ID, c.ID, err)
			}
		}
		slices.Sort(want)
		if !slices.Equal(names, want) {
			t.Errorf("docs/concepts holds %v, want exactly %v", names, want)
		}
	})
}

// everyFeatureTable is fixtureTable with a List and a Conditional row
// added, so it holds a row of every feature Concepts keys on.
func everyFeatureTable(t *testing.T) *httpwire.Table {
	t.Helper()
	tb := fixtureTable(t)
	tb.Endpoints = append(tb.Endpoints, listRow(), tuneRow(), conditionalRow())
	d, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

var (
	conceptID    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
	notParagraph = regexp.MustCompile("^(#|- |[0-9]+\\. |```|>|\\||    )")
)

// conceptProblems holds cs to section 4's grammar: the reference turns each
// title into a heading whose anchor must be unique on the page, and each
// body is also a Markdown page the repository lints.
func conceptProblems(cs []httpwire.Concept) []string {
	var out []string
	ids := map[string]bool{}
	slugs := map[string]string{"overview": "", "shared-concepts": "", "shapes": ""}
	for _, c := range cs {
		switch {
		case !conceptID.MatchString(c.ID):
			out = append(out, fmt.Sprintf("id %q is not lowercase words joined by single '-'", c.ID))
		case len(c.ID) > 32:
			out = append(out, fmt.Sprintf("id %q is over 32 bytes", c.ID))
		case ids[c.ID]:
			out = append(out, fmt.Sprintf("id %q is listed twice", c.ID))
		}
		ids[c.ID] = true
		out = append(out, titleProblems(c.Title, slugs)...)
		out = append(out, bodyProblems(c.ID, c.Description)...)
	}
	return out
}

func titleProblems(title string, slugs map[string]string) []string {
	if title == "" || len(title) > 80 || strings.TrimSpace(title) != title || strings.ContainsFunc(title, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
		return []string{fmt.Sprintf("title %q is not one plain ASCII line of at most 80 bytes", title)}
	}
	if strings.ContainsAny(title[len(title)-1:], ".,;:!") {
		return []string{fmt.Sprintf("title %q ends in punctuation", title)}
	}
	slug := asciiSlug(title)
	if other, taken := slugs[slug]; taken {
		if other == "" {
			return []string{fmt.Sprintf("title %q has the anchor %s, which a part of the page holds", title, slug)}
		}
		return []string{fmt.Sprintf("titles %q and %q share the anchor %s", other, title, slug)}
	}
	slugs[slug] = title
	return nil
}

func bodyProblems(id, body string) []string {
	var out []string
	if n := len(body); n > 64<<10 {
		out = append(out, fmt.Sprintf("body of %q is %d bytes, over %d", id, n, 64<<10))
	}
	if !utf8.ValidString(body) {
		out = append(out, fmt.Sprintf("body of %q is not valid UTF-8", id))
	}
	if !strings.HasSuffix(body, "\n") || strings.HasSuffix(body, "\n\n") {
		out = append(out, fmt.Sprintf("body of %q does not end in one newline", id))
	}
	first, _, _ := strings.Cut(body, "\n")
	if first == "" || notParagraph.MatchString(first) {
		out = append(out, fmt.Sprintf("body of %q does not open with a paragraph", id))
	}
	return out
}

// asciiSlug is the heading anchor lychee and GitHub agree on for an ASCII
// title: lower-cased, each space a '-', anything but a letter, digit, '_'
// or '-' dropped.
func asciiSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		}
	}
	return b.String()
}
