package httpwiretest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// AccessDocument proves that the sign-in the API's document states for each
// row, its x-access and security, is what the guard asks for. creds are those
// of AccessMatrix, best one of each kind and a key without a scope that a row
// names. It asks the guard alone, so no handler runs. It leaves out the rows
// that an adapter admits itself.
func AccessDocument(t testing.TB, api *httpwire.API, creds []Credential) {
	t.Helper()
	if api == nil || len(creds) == 0 {
		t.Fatal("httpwiretest: AccessDocument needs an API and credentials")
		return
	}
	c := newChecker(t, api)
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(wirelink.Inspect(api).Schema, &doc); err != nil {
		t.Fatalf("httpwiretest: AccessDocument: the API's document: %v", err)
		return
	}
	if c.guard == nil {
		t.Fatal("httpwiretest: AccessDocument: the API has no guard, so every row is Public")
		return
	}
	m := &matrix{t: t, api: api, guard: c.guard, table: c.table}
	for _, ep := range c.order {
		if c.table.AdmittedBy(ep) != "" {
			continue
		}
		var op operation
		if err := json.Unmarshal(doc.Paths[c.table.Path(ep)][strings.ToLower(ep.Method)], &op); err != nil || op.Access.Class == "" {
			t.Errorf("httpwiretest: row %q: the document states no x-access for %s: generate it from this table", ep.Name, pattern(c.table, ep))
			continue
		}
		for _, cr := range creds {
			c.agrees(ep, &op, cr, m.request(ep, cr))
		}
	}
}

// operation is what a document states of a row's sign-in.
type operation struct {
	Access struct {
		Class      string   `json:"class"`
		Scope      string   `json:"scope"`
		Recent     string   `json:"recent_auth"`
		Or         []string `json:"or"`
		PersonOnly bool     `json:"person_only"`
	} `json:"x-access"`
	Security []map[string][]string `json:"security"`
}

// refuses is why the document turns cr away, "" where it lets cr in.
func (o *operation) refuses(cr Credential) string {
	a := &o.Access
	key := cr.Kind == Key
	scopes := httpwire.Access{Scope: a.Scope, Or: a.Or}.Scopes()
	switch {
	case a.Class == "public":
		return ""
	case !signedIn(cr.Kind):
		return "it asks for a sign-in"
	case key && (a.Class == "session" || a.PersonOnly):
		return "it takes no key"
	case !key && a.Class == "key":
		return "it takes keys alone"
	case len(scopes) > 0 && !slices.ContainsFunc(scopes, func(s string) bool { return slices.Contains(cr.Scopes, s) }):
		return "it asks for the scope " + strings.Join(scopes, " or ")
	case a.Recent == "step_up" && cr.Kind == Session, a.Recent == "full_sign_in" && !key && cr.Kind != SessionRecent:
		return "it asks for a recent sign-in, " + a.Recent
	}
	return ""
}

func (c *checker) agrees(ep *httpwire.Endpoint, op *operation, cr Credential, r *http.Request) {
	at := fmt.Sprintf("httpwiretest: row %q: %s: ", ep.Name, cr.Name)
	why := op.refuses(cr)
	_, scheme, ok := decided(c.guard, ep, r)
	switch {
	case ok && why != "":
		c.t.Errorf("%sthe guard admits it, and the document says that %s", at, why)
	case !ok && why == "":
		c.t.Errorf("%sthe guard refuses it, and the document lets it in", at)
	case ok && op.Access.Class != "public" && !c.untyped(scheme) && !slices.ContainsFunc(op.Security, func(s map[string][]string) bool {
		roles, has := s[scheme]
		lacks := slices.ContainsFunc(roles, func(r string) bool { return !slices.Contains(cr.Scopes, r) })
		return has && len(s) == 1 && !lacks // all that one object names is asked for together
	}):
		c.t.Errorf("%sthe guard admits it by the scheme %q, which the document's security does not name as enough", at, scheme)
	}
}

// untyped reports whether the table's scheme name is one that a document's
// security cannot name.
func (c *checker) untyped(name string) bool {
	return slices.ContainsFunc(c.table.Schemes, func(s httpwire.Scheme) bool {
		return s.Name == name && (s.Kind == httpwire.SchemeNone || s.Kind == httpwire.SchemeAmbient)
	})
}
