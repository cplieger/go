package trial

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
)

// Whoever asks for theirs gets the calls they may use and what those name,
// and nothing else: the rest costs an agent more to read than its work.
func TestMine(t *testing.T) {
	t.Parallel()
	e := start(t)
	whole, text := e.do(t, "GET", "/api/openapi.json", "", read), e.do(t, "GET", "/api/reference", "", read)
	a := e.do(t, "GET", "/api/openapi.json?mine=true", "", read)
	if a.status != 200 || len(a.body) > len(whole.body)*3/4 || a.head.Get("ETag") == whole.head.Get("ETag") {
		t.Fatal(a.status, len(a.body), "of", len(whole.body))
	}
	var doc struct {
		Paths      map[string]map[string]any
		Components struct{ Schemas map[string]any }
		Codes      []struct{ Code string } `json:"x-codes"`
		Perms      map[string]any          `json:"x-permissions"`
	}
	if err := json.Unmarshal([]byte(a.body), &doc); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, name := range regexp.MustCompile(`#/components/schemas/(\w+)`).FindAllStringSubmatch(a.body, -1) {
		used[name[1]] = true
		if doc.Components.Schemas[name[1]] == nil {
			t.Error("a type is named and not there:", name[1])
		}
	}
	for name := range doc.Components.Schemas {
		if !used[name] && name != "Error" {
			t.Error("a type nobody names:", name)
		}
	}
	for path, method := range map[string]string{"/api/titles": "get", "/api/titles/{id}": "get", "/api/me": "get", "/api/changes": "get"} {
		if doc.Paths[path][method] == nil {
			t.Error("missing:", method, path)
		}
	}
	if doc.Paths["/api/titles/{id}"]["put"] != nil || doc.Paths["/api/orders"] != nil || doc.Paths["/api/sign-in"] != nil || doc.Components.Schemas["Tagging"] != nil {
		t.Error("a call for somebody else is there")
	}
	if len(doc.Perms) != 2 || doc.Perms["titles.read"] == nil || doc.Perms["people.manage"] == nil { // the second opens more of changes.watch
		t.Error(doc.Perms)
	}
	for _, k := range doc.Codes {
		if k.Code == "" || k.Code == "too_large" && !strings.Contains(a.body, `"requestBody"`) {
			t.Error(k)
		}
	}

	b := e.do(t, "GET", "/api/reference?mine=true", "", read)
	if b.status != 200 || len(b.body) > len(text.body)*3/4 {
		t.Error(b.status, len(b.body), "of", len(text.body))
	}
	for part, there := range map[string]bool{
		"### titles.list": true, "### titles.save\n": false, "### Tagging": false, "This is only what your permissions open.": true, "This is all the app has.": false,
		"### session.start": false, "The handler puts": false, "x-codes": false, "A call that names no body takes none.": true,
	} {
		if strings.Contains(b.body, part) != there {
			t.Errorf("%q: %v", part, !there)
		}
	}
	if strings.Contains(text.body, "This is only what") || !strings.Contains(text.body, "/api/reference?mine=true") || strings.Contains(text.body, "x-permission") {
		t.Error("the whole text does not say that there is a short one, or names what it does not have")
	}
	if a := e.do(t, "GET", "/api/reference?mine=true", ""); a.status != 401 {
		t.Error("a stranger:", a.status)
	}
}

// A permission that only wants a new sign-in first is held; a caller who is
// gone meanwhile gets nothing. What a call needs anyway is no further need.
func TestMineAsksTheGuard(t *testing.T) {
	t.Parallel()
	give := func(name, needs string, more ...string) api.Call {
		c := one("GET", "/"+strings.ReplaceAll(name, ".", "/"), api.Do(func(context.Context, none) (plain, error) { return plain{"x"}, nil }))
		c.Name, c.Needs, c.MayNeed = name, needs, more
		return c
	}
	gone := false
	e := small(t, func(c *api.Config) {
		c.Permissions = []api.Permission{{Name: "a", About: "A."}, {Name: "b", About: "B.", Grave: true, Fresh: true}, {Name: "c", About: "C."}, {Name: "d", About: "D."}}
		c.Guard = func(_ *http.Request, need string) (*api.Who, error) {
			switch need {
			case "b":
				return nil, api.Refuse(api.FreshSignInNeeded, "")
			case "c", "d":
				if gone {
					return nil, api.Refuse(api.SignInNeeded, "")
				}
				return nil, api.Refuse(api.PermissionNeeded, "")
			}
			return &api.Who{Context: context.Background(), ID: "1", Name: "x"}, nil
		}
	}, give("x.a", "a", "a", "d"), give("x.b", "b"), give("x.c", "c"), give("x.e", api.SignedIn, "c", "d"), give("x.f", api.SignedIn, "a", "c"), give("x.g", api.Public))
	a := e.do(t, "GET", "/api/reference?mine=true", "", key)
	for part, there := range map[string]bool{"### x.a": true, "### x.b": true, "### x.c": false, "### x.e": false, "### x.f": true, "### x.g": false, "- `c`": true, "- `d`": true, "Some requests need d too.": true} {
		if strings.Contains(a.body, part) != there {
			t.Errorf("%q: %v\n%s", part, !there, a.body)
		}
	}
	gone = true
	want(t, e.do(t, "GET", "/api/openapi.json?mine=true", "", key), 401, "sign_in_needed")
}

// colour is private to the program, as is every type of an app in one package.
type colour string

// Values lists them.
func (colour) Values() []string { return []string{"red", "blue"} }

// A private type has a capital in the description and in the page's code.
func TestPrivateNames(t *testing.T) {
	t.Parallel()
	type thing struct {
		Colour colour `json:"colour"`
	}
	h, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{
		{Name: "x.get", Method: "GET", Path: "/a", Needs: api.Public, About: "x", Handle: api.Do(func(context.Context, none) (thing, error) { return thing{"red"}, nil })},
	}})
	if err != nil {
		t.Fatal(err)
	}
	description, page, err := h.Generate()
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"#/components/schemas/Thing"`, `"#/components/schemas/Colour"`, "colour is private to the program"} {
		if !strings.Contains(string(description), part) {
			t.Error("the description lacks", part)
		}
	}
	for _, part := range []string{"export interface Thing {", `export type Colour = "red" | "blue";`} {
		if !strings.Contains(string(page), part) {
			t.Error("the page's code lacks", part)
		}
	}
}
