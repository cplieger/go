package httpwiretest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// The refusal codes of the matrix's fixture guard.
const (
	codeAuthRequired    errcode.Code = "auth_required"
	codeKeyInvalid      errcode.Code = "auth_key_invalid"
	codeSessionRequired errcode.Code = "auth_session_required"
	codeKeyRequired     errcode.Code = "auth_key_required"
	codeScopeRequired   errcode.Code = "auth_scope_required"
	codeRecentRequired  errcode.Code = "auth_recent_auth_required"
	codePersonRequired  errcode.Code = "person_required"
	codeForbidden       errcode.Code = "auth_forbidden"
)

// everyScope is every scope the fixture's rows name.
var everyScope = []string{"admin", "operate", "read"}

// matrixCredentials are the ten credentials, presented through the
// fixture's Principal header.
func matrixCredentials() []httpwiretest.Credential {
	as := func(p string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			c := r.Clone(r.Context())
			if p != "" {
				c.Header.Set("Principal", p)
			}
			return c
		}
	}
	key := func(name string, scopes ...string) httpwiretest.Credential {
		return httpwiretest.Credential{Name: name, Apply: as("key " + strings.Join(scopes, ",")), Kind: httpwiretest.Key, Scopes: scopes}
	}
	return []httpwiretest.Credential{
		{Name: "no credential", Apply: as(""), Kind: httpwiretest.None},
		{Name: "the session", Apply: as("session"), Kind: httpwiretest.Session, Scopes: everyScope},
		{Name: "the stepped-up session", Apply: as("recent"), Kind: httpwiretest.SessionRecent, Scopes: everyScope},
		key("a read key", "read"),
		key("an operate key", "read", "operate"),
		key("an admin key", "read", "operate", "admin"),
		key("a key of an unknown scope", "library:read"),
		{Name: "a revoked key", Apply: as("invalid"), Kind: httpwiretest.KeyInvalid},
		{Name: "a member's session", Apply: as("member"), Kind: httpwiretest.Session},
		{Name: "a code-confirmed session", Apply: as("stepped"), Kind: httpwiretest.SessionStepUp, Scopes: everyScope},
	}
}

// matrixExpect is the fixture guard's policy, which its owner hands
// AccessMatrix: the code it refuses c with on row.
func matrixExpect(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
	a := row.Access
	if a.Class == httpwire.Public {
		return ""
	}
	switch c.Kind {
	case httpwiretest.None:
		return codeAuthRequired
	case httpwiretest.KeyInvalid:
		return codeKeyInvalid
	case httpwiretest.Key:
		switch {
		case a.PersonOnly:
			return codePersonRequired
		case a.Class == httpwire.Session:
			return codeSessionRequired
		case !holdsOne(c.Scopes, a):
			return codeScopeRequired
		}
	case httpwiretest.Session, httpwiretest.SessionStepUp, httpwiretest.SessionRecent:
		return matrixSessionExpect(a, c)
	}
	return ""
}

// matrixSessionExpect is matrixExpect for a session credential: a full
// sign-in form passes only a session that signed in in full recently.
func matrixSessionExpect(a httpwire.Access, c httpwiretest.Credential) errcode.Code {
	switch {
	case a.Class == httpwire.Key:
		return codeKeyRequired
	case !holdsOne(c.Scopes, a):
		return codeForbidden
	case a.RecentAuth == httpwire.RecentStepUp && c.Kind == httpwiretest.Session,
		a.RecentAuth == httpwire.RecentFullSignIn && c.Kind != httpwiretest.SessionRecent:
		return codeRecentRequired
	}
	return ""
}

func holdsOne(held []string, a httpwire.Access) bool {
	return a.Scope == "" || slices.ContainsFunc(a.Scopes(), func(s string) bool { return slices.Contains(held, s) })
}

// matrixWant is each row's answer to each credential of matrixCredentials,
// in their order, written from the Access rules: "" runs the row.
var matrixWant = func() map[string][]errcode.Code {
	const ar, ki, sr, kr, sc, ra, pr, fb = codeAuthRequired, codeKeyInvalid, codeSessionRequired, codeKeyRequired, codeScopeRequired, codeRecentRequired, codePersonRequired, codeForbidden
	session := []errcode.Code{ar, "", "", sr, sr, sr, sr, ki, "", ""}
	scopedRead := []errcode.Code{ar, "", "", "", "", "", sc, ki, fb, ""}
	return map[string][]errcode.Code{
		"open.get":      {"", "", "", "", "", "", "", "", "", ""},
		"me.get":        session,
		"me.edit":       {ar, ra, "", sr, sr, sr, sr, ki, ra, ""},
		"security.get":  {ar, "", "", pr, pr, pr, pr, ki, "", ""},
		"security.edit": {ar, ra, "", pr, pr, pr, pr, ki, ra, ra},
		"roles.get":     {ar, "", "", pr, pr, pr, pr, ki, fb, ""},
		"feed.get":      {ar, kr, kr, "", "", "", "", ki, kr, kr},
		"exports.get":   {ar, kr, kr, sc, "", "", sc, ki, kr, kr},
		"audit.get":     {ar, "", "", sc, "", "", sc, ki, fb, ""},
		"items.get":     scopedRead,
		"item.get":      scopedRead,
		"items.delete":  {ar, "", "", sc, sc, "", sc, ki, fb, ""},
		"keys.permit":   {ar, ra, "", sc, sc, "", sc, ki, fb, ""},
		"live.stream":   session,
	}
}()

type itemID string

func (itemID) Bytes() (lo, hi int) { return 0, 16 }

type itemParams struct {
	ID itemID `json:"id"`
}

type tick struct {
	N int `json:"n"`
}

// matrixTable has a row of every Access shape, on JSON, Raw and Stream rows.
func matrixTable(t testing.TB) *httpwire.Table {
	t.Helper()
	specs := map[errcode.Code]httpwire.Spec{}
	for code, status := range map[errcode.Code]int{
		codeAuthRequired: http.StatusUnauthorized, codeKeyInvalid: http.StatusUnauthorized,
		codeSessionRequired: http.StatusForbidden, codeKeyRequired: http.StatusForbidden,
		codeScopeRequired: http.StatusForbidden, codeRecentRequired: http.StatusForbidden, codeForbidden: http.StatusForbidden,
	} {
		specs[code] = httpwire.Spec{Status: status, Remediation: "Sign in.", NoEffect: true, PreLookup: true}
	}
	c := newCatalog(t, specs)
	row := func(name, method, path, summary string, a httpwire.Access) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: method, Path: path, Summary: summary, Description: summary + ".", Access: a}
	}
	session := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
	feed := row("feed.get", http.MethodGet, "/feed", "Read the feed", httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}})
	feed.Kind, feed.ContentTypes = httpwire.Raw, []string{"text/plain"}
	get := row("item.get", http.MethodGet, "/items/{id}", "Read an item", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"})
	get.Params = reflect.TypeFor[itemParams]()
	live := row("live.stream", http.MethodGet, "/live", "Stream the live events", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Passive: true})
	live.Kind, live.Events = httpwire.Stream, []httpwire.Event{{Name: "tick", Data: reflect.TypeFor[tick]()}}
	return &httpwire.Table{Catalog: c, Prefix: "/api", Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}}, Endpoints: []httpwire.Endpoint{
		row("open.get", http.MethodGet, "/open", "Read the open page", httpwire.Access{Class: httpwire.Public}),
		row("me.get", http.MethodGet, "/me", "Read me", session),
		row("me.edit", http.MethodPost, "/me/edit", "Save me", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, RecentAuth: httpwire.RecentStepUp}),
		row("security.get", http.MethodGet, "/security", "Read the security settings", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true}),
		row("security.edit", http.MethodPost, "/security/edit", "Save the security settings", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}),
		row("roles.get", http.MethodGet, "/roles", "Read the roles", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, Scope: "admin"}),
		feed,
		row("exports.get", http.MethodGet, "/exports", "Read the exports", httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}, Scope: "operate"}),
		row("audit.get", http.MethodGet, "/audit", "Read the audit", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "admin", Or: []string{"operate", "export"}}),
		row("items.get", http.MethodGet, "/items", "List the items", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}),
		get,
		row("items.delete", http.MethodDelete, "/items", "Drop the items", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "admin"}),
		row("keys.permit", http.MethodPost, "/keys/permit", "Permit a key", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "admin", RecentAuth: httpwire.RecentStepUp}),
		live,
	}}
}

func matrixOptions(t testing.TB) []httpwire.Option {
	t.Helper()
	doc, err := os.ReadFile("testdata/accessmatrix.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	return []httpwire.Option{
		httpwire.WithSchema(doc), httpwire.WithCursorOwner(func(p httpwire.Principal) string { return p.Credential() }),
		httpwire.WithKeyRate(l),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
	}
}

// matrixGuard answers each row from matrixWant, so AccessMatrix passes it
// only when matrixWant agrees with matrixExpect.
// Each other field breaks it one way.
type matrixGuard struct {
	want         map[string][]errcode.Code
	served       *atomic.Int64
	noChallenge  bool // no WWW-Authenticate on a 401
	anonymous    bool // Shape answers anonymous for every principal
	fullRole     bool // Shape answers every scope for every session
	keyScheme    bool // admits a session by the key scheme too
	keyScopes    bool // Shape drops a key's last scope
	keyAsSession bool // Shape names a key principal a session
}

var principalNames = []string{"", "session", "recent", "key read", "key read,operate", "key read,operate,admin", "key library:read", "invalid", "member", "stepped"}

func (g matrixGuard) Admit(r *http.Request, row string, a httpwire.Access, _ bool) httpwire.Admission {
	g.served.Add(1)
	p := r.Header.Get("Principal")
	code := g.want[row][slices.Index(principalNames, p)]
	if code != "" {
		challenge := `Bearer realm="fixture"`
		switch code {
		case codeKeyInvalid:
			challenge += `, error="invalid_token"`
		default:
			// Other codes carry no error parameter.
		}
		if code != codeAuthRequired && code != codeKeyInvalid || g.noChallenge {
			challenge = ""
		}
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: code, Message: "refused"}, challenge)
	}
	switch {
	case a.Class == httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case strings.HasPrefix(p, "key "):
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("p:"+p, p), "key")
	case g.keyScheme:
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("p:"+p, matrixHint, p), "key")
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("p:"+p, matrixHint, p), "session")
}

// matrixHint is every matrix session's account hint.
const matrixHint = "T6xLiwe85DhxZKjS3SKxYA"

func (matrixGuard) Codes(a httpwire.Access) []errcode.Code {
	if a.Class == httpwire.Public {
		return nil
	}
	return []errcode.Code{codeAuthRequired, codeKeyInvalid, codeSessionRequired, codeKeyRequired, codeScopeRequired, codeRecentRequired, codePersonRequired, codeForbidden}
}

func (g matrixGuard) Shape(pr httpwire.Principal) httpwire.Shape {
	p, _ := pr.Ext().(string)
	switch {
	case g.anonymous:
	case p == "session" || p == "recent" || p == "stepped" || p == "member" && g.fullRole:
		return httpwire.Shape{Principal: httpwire.ShapeSession, Scopes: everyScope}
	case p == "member":
		return httpwire.Shape{Principal: httpwire.ShapeSession}
	case strings.HasPrefix(p, "key "):
		s := strings.Split(strings.TrimPrefix(p, "key "), ",")
		slices.Sort(s)
		if g.keyScopes && len(s) > 1 {
			s = s[:len(s)-1]
		}
		if g.keyAsSession {
			return httpwire.Shape{Principal: httpwire.ShapeSession, Scopes: s}
		}
		return httpwire.Shape{Principal: httpwire.ShapeKey, Scopes: s}
	}
	return httpwire.Shape{Principal: httpwire.ShapeAnonymous}
}

func newMatrixGuard() matrixGuard {
	want := map[string][]errcode.Code{}
	for name, cells := range matrixWant {
		want[name] = slices.Clone(cells)
	}
	return matrixGuard{want: want, served: &atomic.Int64{}}
}

func TestAccessMatrixPassesAGuardThatFollowsAccess(t *testing.T) {
	tb := matrixTable(t)
	g := newMatrixGuard()
	creds := matrixCredentials()
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, creds, matrixExpect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a guard that follows Access: %s", s)
	}
	// AccessMatrix asks the guard once more for a session's hint on a write.
	probes := 0
	for _, ep := range tb.Endpoints {
		if ep.Method != http.MethodGet {
			for _, c := range creds {
				if c.Kind == httpwiretest.Session || c.Kind == httpwiretest.SessionStepUp || c.Kind == httpwiretest.SessionRecent {
					probes++
				}
			}
		}
	}
	if got, want := g.served.Load(), int64(len(tb.Endpoints)*len(creds)+probes); got != want {
		t.Errorf("the guard served %d requests, want every row by every credential, %d", got, want)
	}
}

// The check that Derive makes for a save is a row like any other, but for the
// fresh sign-in that the save alone asks for.
func TestAccessMatrixServesTheCheckOfASave(t *testing.T) {
	tb := matrixTable(t)
	i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "me.edit" })
	tb.Endpoints[i].Check, tb.Endpoints[i].Request = true, reflect.TypeFor[permitBody]()
	g := newMatrixGuard()
	g.want["me.edit.check"] = g.want["me.get"]
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, matrixCredentials(), matrixExpect, append(matrixOptions(t), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))...)
	})
	if len(r.failures) != 0 {
		t.Errorf("AccessMatrix failed a table with a check: %q", r.failures)
	}
}

// The rows of the live lists are rows like any other, and none is held open.
func TestAccessMatrixServesTheLiveLists(t *testing.T) {
	tb := matrixTable(t)
	i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "items.get" })
	tb.Endpoints[i].Changes, tb.Lists = []string{"items"}, tb.Endpoints[i].Access
	g := newMatrixGuard()
	g.want["lists.live"], g.want["lists.now"] = g.want["items.get"], g.want["items.get"]
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), listMatrixGuard{g}, matrixCredentials(), matrixExpect, append(matrixOptions(t), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))...)
	})
	if len(r.failures) != 0 {
		t.Errorf("AccessMatrix failed a table with live lists: %q", r.failures)
	}
	if g.served.Load() == 0 {
		t.Error("the guard was asked nothing")
	}
}

type listMatrixGuard struct{ matrixGuard }

func (listMatrixGuard) MayRead(_ context.Context, _ httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	return make([]bool, len(reads)), nil
}

func (listMatrixGuard) PersonOf(httpwire.Principal) string { return "" }

// countingMatrixGuard has one place, and gives it back at the end of a call.
type countingMatrixGuard struct {
	taken *atomic.Int32
	matrixGuard
}

func (countingMatrixGuard) CountsHolds() {}

func (g countingMatrixGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	if !holds {
		return g.matrixGuard.Admit(r, row, a, holds)
	}
	if g.taken.Add(1) > 1 {
		g.taken.Add(-1)
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: httpwire.CodeHeldLimit, Message: "too many"}, "")
	}
	return g.matrixGuard.Admit(r, row, a, holds).OnEnd(func() { g.taken.Add(-1) })
}

func TestAccessMatrixServesASocketAndItsCheck(t *testing.T) {
	tb := matrixTable(t)
	open := httpwire.Endpoint{Name: "screens.open", Method: http.MethodGet, Path: "/screens/open", Kind: httpwire.Socket, Summary: "Open", Description: "Opens.", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}}
	tb.Endpoints = append(tb.Endpoints, open)
	g := newMatrixGuard()
	g.want["screens.open"] = g.want["me.get"] // the guard hears this name for the check too
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), countingMatrixGuard{&atomic.Int32{}, g}, matrixCredentials(), matrixExpect, append(matrixOptions(t), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))...)
	})
	if len(r.failures) != 0 {
		t.Errorf("AccessMatrix failed a table with a socket: %q", r.failures)
	}
}

// The rows of an adapter that admits them itself never ask the guard, so the
// matrix leaves them out and still serves the table's other rows.
func TestAccessMatrixLeavesOutTheRowsAnAdapterAdmits(t *testing.T) {
	tb, g := matrixTable(t), newMatrixGuard()
	// Only the door's row takes this scheme, so the table derives with it alone.
	tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "certificate", Kind: httpwire.SchemeMutualTLS})
	tb.Adapters = append(tb.Adapters, httpwire.AdapterUse{Admits: true, Mount: []string{"me.enter"}, Adapter: &httpwire.Adapter{
		Name: "door",
		Endpoints: []httpwire.Endpoint{{
			Name: "me.enter", Method: http.MethodPost, Path: "/me/enter", Summary: "Sign in", Description: "Signs in.",
			Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"certificate"}}, Adapter: "door",
		}},
		Bindings: []httpwire.Binding{httpwire.BindHandler("me.enter", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("the matrix called the adapter's own door")
		}))},
	}})
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, matrixCredentials(), matrixExpect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed beside an adapter's own door: %s", s)
	}
	if g.served.Load() == 0 {
		t.Error("the guard was asked nothing, want every other row served")
	}
}

// cellOf is the index of the credential named name in matrixCredentials.
func cellOf(t *testing.T, name string) int {
	t.Helper()
	i := slices.IndexFunc(matrixCredentials(), func(c httpwiretest.Credential) bool { return c.Name == name })
	if i < 0 {
		t.Fatalf("no credential %q", name)
	}
	return i
}

func TestAccessMatrixFailsKeyOnPersonOnly(t *testing.T) {
	tb := matrixTable(t)
	g := newMatrixGuard()
	g.want["security.get"][cellOf(t, "an admin key")] = ""
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, matrixCredentials(), matrixExpect, matrixOptions(t)...)
	})
	if !r.failed(`"security.get"`, "an admin key", "the guard admitted it", string(codePersonRequired)) {
		t.Errorf("AccessMatrix passed a guard that admits a key on a PersonOnly row: %q", r.failures)
	}
	if len(r.failures) != 1 {
		t.Errorf("%d failures, want the one cell: %q", len(r.failures), r.failures)
	}
}

// TestAccessMatrixFailsAGuardOffItsAccess breaks the guard one way at a
// time, one case per matrix check; each must fail naming the row, the
// credential and the answer matrixExpect gives.
func TestAccessMatrixFailsAGuardOffItsAccess(t *testing.T) {
	for name, tc := range map[string]struct {
		cell string       // "row/credential"
		code errcode.Code // the guard's answer there
		edit func(*matrixGuard)
		want []string
	}{
		"no credential admitted":            {cell: "me.get/no credential", want: []string{`"me.get"`, "no credential", string(codeAuthRequired)}},
		"a revoked key answered as missing": {cell: "me.get/a revoked key", code: codeAuthRequired, want: []string{`"me.get"`, "a revoked key", string(codeKeyInvalid)}},
		"the session refused on a Scoped row": {
			cell: "items.delete/the session", code: codeScopeRequired, want: []string{`"items.delete"`, "the session", "the row to run"},
		},
		"a code-confirmed session admitted on a full sign-in row": {
			cell: "security.edit/a code-confirmed session", want: []string{`"security.edit"`, "a code-confirmed session", string(codeRecentRequired)},
		},
		"a code-confirmed session asked for a full sign-in on a step-up row": {
			cell: "me.edit/a code-confirmed session", code: codeRecentRequired, want: []string{`"me.edit"`, "a code-confirmed session", "the row to run"},
		},
		"a member's session run as a session of another role": {
			edit: func(g *matrixGuard) { g.fullRole = true }, want: []string{`"me.get"`, "a member's session", "principal"},
		},
		"a public row refusing": {cell: "open.get/a revoked key", code: codeKeyInvalid, want: []string{`"open.get"`, "a revoked key", "the row to run"}},
		"no WWW-Authenticate on a 401": {
			edit: func(g *matrixGuard) { g.noChallenge = true }, want: []string{`"me.get"`, "no credential", "internal_not_run"},
		},
		"the row run as another principal": {
			edit: func(g *matrixGuard) { g.anonymous = true }, want: []string{`"items.get"`, "a read key", "principal"},
		},
		"a key run with fewer scopes": {
			edit: func(g *matrixGuard) { g.keyScopes = true }, want: []string{`"items.get"`, "an operate key", "principal"},
		},
		"a Shape that misnames the principal's kind": {
			edit: func(g *matrixGuard) { g.keyAsSession = true }, want: []string{`"items.get"`, "a read key", "names kind session for a principal of kind key"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := matrixTable(t)
			g := newMatrixGuard()
			if tc.cell != "" {
				row, cred, _ := strings.Cut(tc.cell, "/")
				g.want[row][cellOf(t, cred)] = tc.code
			}
			if tc.edit != nil {
				tc.edit(&g)
			}
			r := record(t, func(rt testing.TB) {
				httpwiretest.AccessMatrix(rt, described(tb), g, matrixCredentials(), matrixExpect, matrixOptions(t)...)
			})
			if !r.failed(tc.want...) {
				t.Errorf("no failure holds %q: %q", tc.want, r.failures)
			}
		})
	}
}

func TestAccessMatrixFailsATableItCannotServe(t *testing.T) {
	tb := matrixTable(t)
	tb.Endpoints[1].Access.Class = 0
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), matrixExpect, matrixOptions(t)...)
	})
	if !r.fatal || !r.failed("New") {
		t.Errorf("AccessMatrix over a table New refuses: %q, fatal %v", r.failures, r.fatal)
	}
}

// A guard admitting a session by the key scheme on a session-only row
// passes no cell: the binder refuses it as it would in production.
func TestAccessMatrixFailsAWrongScheme(t *testing.T) {
	tb := matrixTable(t)
	g := newMatrixGuard()
	g.keyScheme = true
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, matrixCredentials(), matrixExpect, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "internal_not_run", "scheme") {
		t.Errorf("AccessMatrix passed a guard admitting a session by the key scheme: %q", r.failures)
	}
}

// A cell the guard admits passes only when the row ran: a write the binder
// refuses after the guard, here for another account, fails.
func TestAccessMatrixFailsARowRefusedAfterTheGuard(t *testing.T) {
	tb := matrixTable(t)
	g := newMatrixGuard()
	creds := matrixCredentials()
	session := creds[cellOf(t, "the session")]
	apply := session.Apply
	session.Apply = func(r *http.Request) *http.Request {
		c := apply(r)
		c.Header.Set("Account-Expect", `"AAAAAAAAAAAAAAAAAAAAAA"`)
		return c
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, []httpwiretest.Credential{session}, matrixExpect, matrixOptions(t)...)
	})
	if !r.failed(`"items.delete"`, "the session", "account_mismatch") {
		t.Errorf("AccessMatrix passed a write the binder refused after the guard: %q", r.failures)
	}
}

// A credential's own Account-Expect counts under any spelling, as the
// binder reads one, so AccessMatrix adds none beside it.
func TestAccessMatrixKeepsAnAccountExpectInAnyCase(t *testing.T) {
	tb := matrixTable(t)
	session := matrixCredentials()[cellOf(t, "the session")]
	apply := session.Apply
	session.Apply = func(r *http.Request) *http.Request {
		c := apply(r)
		c.Header["account-expect"] = []string{strconv.Quote(matrixHint)}
		return c
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), []httpwiretest.Credential{session}, matrixExpect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a session sending its own lowercase Account-Expect: %s", s)
	}
}

// A credential's blank Account-Expect on a session's write asks for the
// default under any spelling, so AccessMatrix sends the default alone in
// its place.
func TestAccessMatrixFillsABlankAccountExpectInAnyCase(t *testing.T) {
	tb := matrixTable(t)
	session := matrixCredentials()[cellOf(t, "the session")]
	apply := session.Apply
	session.Apply = func(r *http.Request) *http.Request {
		c := apply(r)
		if c.Method != http.MethodGet {
			c.Header["account-expect"] = []string{""}
		}
		return c
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), []httpwiretest.Credential{session}, matrixExpect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a session writing with a blank lowercase Account-Expect: %s", s)
	}
}

// A read's blank Account-Expect is the request's own: AccessMatrix sends
// it as the credential set it, and the binder refuses it alike under its
// canonical and its lowercase key.
func TestAccessMatrixSendsAReadsBlankAccountExpect(t *testing.T) {
	tb := matrixTable(t)
	failures := map[string][]string{}
	for _, key := range []string{"Account-Expect", "account-expect"} {
		session := matrixCredentials()[cellOf(t, "the session")]
		apply := session.Apply
		session.Apply = func(r *http.Request) *http.Request {
			c := apply(r)
			if c.Method == http.MethodGet {
				c.Header[key] = []string{""}
			}
			return c
		}
		failures[key] = record(t, func(rt testing.TB) {
			httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), []httpwiretest.Credential{session}, matrixExpect, matrixOptions(t)...)
		}).failures
	}
	canon := failures["Account-Expect"]
	if len(canon) == 0 || !slices.Equal(canon, failures["account-expect"]) {
		t.Errorf("AccessMatrix failed a read's blank Account-Expect with %q under the canonical key and %q under the lowercase one, want the same refusals",
			canon, failures["account-expect"])
	}
	var rows []string
	for _, f := range canon {
		_, rest, _ := strings.Cut(f, `row "`)
		name, _, _ := strings.Cut(rest, `"`)
		rows = append(rows, name)
		if !strings.Contains(f, "answered 409 account_mismatch") {
			t.Errorf("AccessMatrix failed a read's blank Account-Expect with %q, want 409 account_mismatch", f)
		}
	}
	slices.Sort(rows)
	if want := []string{"audit.get", "item.get", "items.get", "live.stream", "me.get", "roles.get", "security.get"}; !slices.Equal(rows, want) {
		t.Errorf("AccessMatrix failed a blank Account-Expect on the rows %q, want every read the session makes, %q", rows, want)
	}
}

// permitBody is a JSON request body; AccessMatrix sends none.
type permitBody struct {
	Name string `json:"name"`
}

// A correct guard passes on rows whose bodiless request the binder refuses
// after the guard admitted it: an upload row and a JSON-body row.
func TestAccessMatrixPassesRowsTheBinderRefusesAfterAdmission(t *testing.T) {
	tb := matrixTable(t)
	for i := range tb.Endpoints {
		switch ep := &tb.Endpoints[i]; ep.Name {
		case "me.edit":
			ep.RequestTypes = []string{"application/octet-stream"}
		case "keys.permit":
			ep.Request = reflect.TypeFor[permitBody]()
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(matrixDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	paths["/api/me/edit"].(map[string]any)["post"].(map[string]any)["requestBody"] = map[string]any{
		"required": true, "content": map[string]any{"application/octet-stream": map[string]any{"schema": map[string]any{}}},
	}
	paths["/api/keys/permit"].(map[string]any)["post"].(map[string]any)["requestBody"] = map[string]any{
		"required": true, "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
			"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}},
			"required": []any{"name"}, "additionalProperties": false,
		}}},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	opts := append(matrixOptions(t), httpwire.WithSchema(raw))
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), matrixExpect, opts...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a guard that follows Access: %s", s)
	}
}

// matrixDoc is the matrix table's committed document.
func matrixDoc(t *testing.T) []byte {
	t.Helper()
	doc, err := os.ReadFile("testdata/accessmatrix.json")
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// AccessMatrix binds an adapter's rows to stubs too, on copies of the
// table's adapters, and reads codes from the folded catalog: the adapter's
// own binding never runs, and the caller's adapter keeps it.
func TestAccessMatrixAdapter(t *testing.T) {
	var calls atomic.Int64
	toasts := &httpwire.Adapter{
		Name:  "toasthttp",
		Specs: map[errcode.Code]httpwire.Spec{"toast_gone": {Status: http.StatusNotFound, Remediation: "Read the toasts again."}},
		Endpoints: []httpwire.Endpoint{{
			Name: "toasts.get", Method: http.MethodGet, Path: "/toasts", Summary: "Read the toasts", Description: "Reads the toasts.",
			Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}, Codes: []errcode.Code{"toast_gone"}, Adapter: "toasthttp",
		}},
		Bindings: []httpwire.Binding{httpwire.Bind("toasts.get", func(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			calls.Add(1)
			return httpwire.None{}, nil
		})},
	}
	tb := matrixTable(t)
	tb.Adapters = []httpwire.AdapterUse{{Adapter: toasts, Mount: []string{"toasts.get"}}}
	g := newMatrixGuard()
	g.want["toasts.get"] = slices.Clone(matrixWant["me.get"])
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), g, matrixCredentials(), matrixExpect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a table listing an adapter: %s", s)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the adapter's own binding ran %d times, want a stub in its place", n)
	}
	if b := toasts.Bindings; len(b) != 1 {
		t.Errorf("the caller's adapter holds %d bindings, want its own one", len(b))
	}
}

// The matrix holds the guard to the caller's Expect, not to a policy of its
// own: an Expect that disagrees with the guard on one cell fails that cell,
// and a missing Expect fails at once.
func TestAccessMatrixHoldsTheGuardToTheCallersExpect(t *testing.T) {
	tb := matrixTable(t)
	other := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		a := row.Access
		if a.PersonOnly && c.Kind == httpwiretest.Key {
			return codeSessionRequired
		}
		return matrixExpect(row, c)
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), other, matrixOptions(t)...)
	})
	if !r.failed(`"security.get"`, "a read key", string(codePersonRequired), string(codeSessionRequired)) {
		t.Errorf("AccessMatrix passed a guard against an Expect it disagrees with: %q", r.failures)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), nil, matrixOptions(t)...)
	})
	if !r.fatal || !r.failed("Expect") {
		t.Errorf("AccessMatrix with no Expect: %q, fatal %v", r.failures, r.fatal)
	}
	stale := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		a := row.Access
		if c.Kind == httpwiretest.KeyInvalid && a.Class != httpwire.Public {
			return "auth_key_revoked"
		}
		return matrixExpect(row, c)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), stale, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "a revoked key", "the catalog has no", "auth_key_revoked") {
		t.Errorf("AccessMatrix passed an Expect naming a code the catalog lacks: %q", r.failures)
	}
	admitsNone := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		if c.Kind == httpwiretest.None || c.Kind == httpwiretest.KeyInvalid {
			return ""
		}
		return matrixExpect(row, c)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), admitsNone, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "no credential", "Expect admits it on a row that is not Public") {
		t.Errorf("AccessMatrix passed an Expect admitting no credential on a Session row: %q", r.failures)
	}
	if !r.failed(`"me.get"`, "a revoked key", "Expect admits it on a row that is not Public") {
		t.Errorf("AccessMatrix passed an Expect admitting a revoked key on a Session row: %q", r.failures)
	}
	binders := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		a := row.Access
		if c.Kind == httpwiretest.None && a.Class != httpwire.Public {
			return "internal_not_run"
		}
		return matrixExpect(row, c)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), binders, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "no credential", "only the binder answers", "internal_not_run") {
		t.Errorf("AccessMatrix passed an Expect naming a code the binder answers: %q", r.failures)
	}
	internal := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		a := row.Access
		if c.Kind == httpwiretest.None && a.Class != httpwire.Public {
			return "internal_error"
		}
		return matrixExpect(row, c)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), internal, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "no credential", "only the binder answers", "internal_error") {
		t.Errorf("AccessMatrix passed an Expect naming internal_error: %q", r.failures)
	}
	mismatch := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		a := row.Access
		if c.Kind == httpwiretest.None && a.Class != httpwire.Public {
			return "account_mismatch"
		}
		return matrixExpect(row, c)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), mismatch, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "no credential", "only the binder answers", "account_mismatch") {
		t.Errorf("AccessMatrix passed an Expect naming account_mismatch: %q", r.failures)
	}
	body := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		if c.Kind == httpwiretest.None && row.Access.Class != httpwire.Public {
			return "bad_body"
		}
		return matrixExpect(row, c)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), newMatrixGuard(), matrixCredentials(), body, matrixOptions(t)...)
	})
	if !r.failed(`"me.get"`, "no credential", "only the binder answers", "bad_body") {
		t.Errorf("AccessMatrix passed an Expect naming bad_body, which New refuses a guard declaring: %q", r.failures)
	}
}

// stepUpGuard is matrixGuard as a PersonGuard whose Person asks a
// recently signed-in session for a full sign-in on any person-only action.
type stepUpGuard struct{ matrixGuard }

func (stepUpGuard) Person(ctx context.Context, _ string) error {
	if p, _ := httpwire.PrincipalOf(ctx).Ext().(string); p == "recent" {
		return &httpwire.Error{Code: codeRecentRequired, Message: "sign in again"}
	}
	return nil
}

// A refusal the guard answers after Admit, a PersonGuard's step-up, passes
// where Expect names it.
func TestAccessMatrixPassesAPersonGuardRefusal(t *testing.T) {
	tb := matrixTable(t)
	i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "security.edit" })
	tb.Endpoints[i].PersonActions = []string{"security_save"}
	expect := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		a := row.Access
		if a.PersonOnly && a.RecentAuth == httpwire.RecentFullSignIn && c.Kind == httpwiretest.SessionRecent {
			return codeRecentRequired
		}
		return matrixExpect(row, c)
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), stepUpGuard{newMatrixGuard()}, matrixCredentials(), expect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a PersonGuard step-up Expect names: %s", s)
	}
	r = record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), stepUpGuard{newMatrixGuard()}, matrixCredentials(), matrixExpect, matrixOptions(t)...)
	})
	if !r.failed(`"security.edit"`, "the stepped-up session", "Person refused it", string(codeRecentRequired)) {
		t.Errorf("AccessMatrix passed a Person refusal where Expect admits: %q", r.failures)
	}
}

// The matrix marks each request as passed by httpserver's gate, so its
// writes of a cookie table reach the guard even when a credential carries
// the scheme's cookie.
func TestAccessMatrixReachesTheGuardOnCookieWrites(t *testing.T) {
	creds := matrixCredentials()
	for i := range creds {
		apply := creds[i].Apply
		creds[i].Apply = func(r *http.Request) *http.Request {
			c := apply(r)
			c.AddCookie(&http.Cookie{Name: "sid", Value: "fixture"})
			return c
		}
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(matrixTable(t)), newMatrixGuard(), creds, matrixExpect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a cookie-carrying write: %s", s)
	}
}

// stepUpStaleGuard is matrixGuard as a PersonGuard that asks a session past
// its window to sign in again for any person-only action.
type stepUpStaleGuard struct{ matrixGuard }

func (stepUpStaleGuard) Person(ctx context.Context, _ string) error {
	if p, _ := httpwire.PrincipalOf(ctx).Ext().(string); p == "session" {
		return &httpwire.Error{Code: codeRecentRequired, Message: "sign in again"}
	}
	return nil
}

// Expect gets the row, so a guard owner can predict a per-action refusal
// on a person-only write that lists actions and does not set RecentAuth.
func TestAccessMatrixExpectSeesPersonActions(t *testing.T) {
	tb := matrixTable(t)
	i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "security.edit" })
	tb.Endpoints[i].Access.RecentAuth = 0
	tb.Endpoints[i].PersonActions = []string{"security_save"}
	g := newMatrixGuard()
	g.want["security.edit"][cellOf(t, "the session")] = ""
	g.want["security.edit"][cellOf(t, "a member's session")] = ""
	g.want["security.edit"][cellOf(t, "a code-confirmed session")] = ""
	// Each call rewrites the actions it was handed in place, so a later call
	// that sees the rewrite was handed the same backing array.
	var rewritten atomic.Bool
	expect := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		if slices.Contains(row.PersonActions, "nope") {
			rewritten.Store(true)
		}
		code := matrixExpect(row, c)
		if len(row.PersonActions) > 0 && c.Kind == httpwiretest.Session && c.Name == "the session" {
			code = codeRecentRequired
		}
		if len(row.PersonActions) > 0 {
			row.PersonActions[0] = "nope"
		}
		return code
	}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(tb), stepUpStaleGuard{g}, matrixCredentials(), expect, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix failed a per-action refusal Expect predicts from the row: %s", s)
	}
	if rewritten.Load() {
		t.Error("an Expect call was handed PersonActions an earlier call rewrote")
	}
}

// An Expect that rewrites the row it is handed changes no later cell: the
// matrix hands it a copy, the Access's Schemes included.
// TestAccessMatrixExpectSeesPersonActions pins the PersonActions copy.
func TestAccessMatrixHandsExpectACopy(t *testing.T) {
	mutating := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		code := matrixExpect(row, c)
		row.Access.Class = httpwire.Public
		if len(row.Access.Schemes) > 0 {
			row.Access.Schemes[0] = "nope"
		}
		if len(row.Access.Or) > 0 {
			row.Access.Or[0] = "nope"
		}
		return code
	}
	var seen atomic.Bool
	g := schemeWatchGuard{matrixGuard: newMatrixGuard(), seen: &seen}
	r := record(t, func(rt testing.TB) {
		httpwiretest.AccessMatrix(rt, described(matrixTable(t)), g, matrixCredentials(), mutating, matrixOptions(t)...)
	})
	for _, s := range r.failures {
		t.Errorf("AccessMatrix let an Expect rewrite the row: %s", s)
	}
	if seen.Load() {
		t.Error("the guard was handed an Access an Expect rewrote")
	}
}

// schemeWatchGuard is matrixGuard noting any Access whose lists an Expect
// rewrote before the guard saw it.
type schemeWatchGuard struct {
	matrixGuard
	seen *atomic.Bool
}

func (g schemeWatchGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	if slices.Contains(a.Schemes, "nope") || slices.Contains(a.Or, "nope") {
		g.seen.Store(true)
	}
	return g.matrixGuard.Admit(r, row, a, holds)
}

// refusalCount is a RefusalAuditor recording each row, code and principal
// kind it is handed.
type refusalCount struct {
	codes *[]string
}

func (c refusalCount) Refused(r *http.Request, row string, e *httpwire.Error) {
	*c.codes = append(*c.codes, row+" "+string(e.Code)+" "+strconv.Itoa(int(httpwire.PrincipalOf(r.Context()).Kind())))
}

type auditMatrixGuard struct {
	matrixGuard
	refusalCount
}

type auditStepUpGuard struct {
	stepUpGuard
	refusalCount
}

// AccessMatrix keeps the guard's RefusalAuditor, with and without a
// PersonGuard: a hold's refusal after admission reaches it, and the
// guard's own refusals, a Person step-up included, do not.
func TestAccessMatrixKeepsTheRefusalAuditor(t *testing.T) {
	for name, person := range map[string]bool{"without a PersonGuard": false, "with a PersonGuard": true} {
		t.Run(name, func(t *testing.T) {
			tb := matrixTable(t)
			i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "items.get" })
			tb.Endpoints[i].Held = true
			var codes []string
			var g httpwire.Guard = auditMatrixGuard{matrixGuard: newMatrixGuard(), refusalCount: refusalCount{&codes}}
			if person {
				j := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "security.edit" })
				tb.Endpoints[j].PersonActions = []string{"security_save"}
				g = auditStepUpGuard{stepUpGuard: stepUpGuard{newMatrixGuard()}, refusalCount: refusalCount{&codes}}
			}
			hold := httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) {
				return nil, &httpwire.Error{Code: codeForbidden, Message: "held"}
			})
			creds := matrixCredentials()
			cells := []httpwiretest.Credential{creds[cellOf(t, "the session")], creds[cellOf(t, "the stepped-up session")]}
			r := record(t, func(rt testing.TB) {
				httpwiretest.AccessMatrix(rt, described(tb), g, cells, matrixExpect, append(matrixOptions(t), hold)...)
			})
			// The hold refuses both sessions on items.get and on the stream after
			// the guard admitted them, which the matrix does not fail: one call per
			// cell, naming the row and the session principal. With a
			// PersonGuard, its step-up of the recent session on
			// security.edit is the guard's own: the matrix fails it, as
			// matrixExpect admits that cell, and it reaches no call.
			if !person && len(r.failures) != 0 {
				t.Errorf("matrix failures %q, want none", r.failures)
			}
			if person && (len(r.failures) != 1 || !r.failed(`"security.edit"`, "the stepped-up session", "Person refused it", string(codeRecentRequired))) {
				t.Errorf("matrix failures %q, want only the step-up of security.edit", r.failures)
			}
			said := " " + string(codeForbidden) + " " + strconv.Itoa(int(httpwire.ShapeSession))
			call, stream := "items.get"+said, "live.stream"+said
			if !slices.Equal(codes, []string{call, call, stream, stream}) {
				t.Errorf("Refused was handed %q, want %q and %q twice", codes, call, stream)
			}
		})
	}
}
