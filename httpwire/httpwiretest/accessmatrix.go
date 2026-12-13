package httpwiretest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// CredentialKind is what a Credential presents.
type CredentialKind uint8

// The credential kinds.
const (
	None          CredentialKind = iota + 1 // no credential
	Session                                 // a session past its recent-authentication window
	SessionRecent                           // a session that signed in in full recently
	Key                                     // a valid API key
	KeyInvalid                              // a revoked or expired key
	SessionStepUp                           // a session that stepped up recently by a code only
)

// Credential is one principal AccessMatrix serves every row as.
type Credential struct {
	// Apply answers a copy of the request carrying the credential.
	Apply func(*http.Request) *http.Request
	Name  string
	// Scopes are every scope a Key passes, or a session's role grants,
	// those it implies included.
	Scopes []string
	Kind   CredentialKind
}

// The refusals AccessMatrix expects, as the access module's guard names
// them.
const (
	codeAuthRequired    errcode.Code = "auth_required"
	codeKeyInvalid      errcode.Code = "auth_key_invalid"
	codeSessionRequired errcode.Code = "auth_session_required"
	codeKeyRequired     errcode.Code = "auth_key_required"
	codeScopeRequired   errcode.Code = "auth_scope_required"
	codeRecentRequired  errcode.Code = "auth_recent_auth_required"
	codePersonRequired  errcode.Code = "person_required"
	codeForbidden       errcode.Code = "auth_forbidden"
	codeNotRun          errcode.Code = "internal_not_run"
	codeAccountMismatch errcode.Code = "account_mismatch"
)

// AccessMatrix builds an API of table with guard, which must be a
// ShapeGuard, and opts, each row bound to a stub (an adapter's rows
// included, on copies of its adapters), and serves each row once
// per credential over HTTPS. It fails t, naming the row and the credential,
// wherever the answer is not the code the row's Access gives
// (docs/testing.md lists them), or the guard does not admit the
// credential's principal where Access admits it, or the binder then
// refuses that principal. A table New refuses fails t at once.
func AccessMatrix(t testing.TB, table *httpwire.Table, guard httpwire.Guard, creds []Credential, opts ...httpwire.Option) {
	t.Helper()
	switch {
	case table == nil || guard == nil:
		t.Fatal("httpwiretest: AccessMatrix needs a table and a guard")
		return
	case !isShapeGuard(guard):
		t.Fatal("httpwiretest: AccessMatrix needs a guard implementing httpwire.ShapeGuard")
		return
	case len(creds) == 0:
		t.Fatal("httpwiretest: AccessMatrix needs credentials")
		return
	}
	for _, c := range creds {
		if c.Apply == nil || c.Kind < None || c.Kind > SessionStepUp {
			t.Fatalf("httpwiretest: AccessMatrix: credential %q has no Apply or no Kind", c.Name)
			return
		}
	}
	m := &matrix{t: t}
	bs := make([]httpwire.Binding, 0, len(table.Endpoints))
	for i := range table.Endpoints {
		b, _ := wirelink.Stub(&table.Endpoints[i]).(httpwire.Binding)
		bs = append(bs, b)
	}
	sg, _ := guard.(httpwire.ShapeGuard)
	mg := markGuard{Guard: guard, shape: sg, m: m}
	var marked httpwire.Guard = mg
	if pg, ok := guard.(httpwire.PersonGuard); ok {
		marked = personMarkGuard{PersonGuard: pg, markGuard: mg}
	}
	api, err := httpwire.New(stubAdapters(table), bs, append(slices.Clone(opts), httpwire.WithGuard(marked))...)
	if err != nil {
		t.Fatalf("httpwiretest: AccessMatrix: New: %v", err)
		return
	}
	tb := api.Table()
	m.api, m.catalog, m.prefix, m.guard = api, tb.Catalog, table.Prefix, guard
	for i := range tb.Endpoints {
		for _, c := range creds {
			m.cell(&tb.Endpoints[i], c)
		}
	}
}

// stubAdapters is a shallow copy of table whose adapters are copies binding
// each of their rows to a stub, so the caller's table and adapters are
// never written.
func stubAdapters(table *httpwire.Table) *httpwire.Table {
	cp := *table
	cp.Adapters = slices.Clone(table.Adapters)
	for i := range cp.Adapters {
		u := &cp.Adapters[i]
		if u.Adapter == nil {
			continue
		}
		a := *u.Adapter
		a.Bindings = make([]httpwire.Binding, 0, len(a.Endpoints))
		for j := range a.Endpoints {
			b, _ := wirelink.Stub(&a.Endpoints[j]).(httpwire.Binding)
			a.Bindings = append(a.Bindings, b)
		}
		u.Adapter = &a
	}
	return &cp
}

type matrix struct {
	t       testing.TB
	api     *httpwire.API
	catalog *httpwire.Catalog
	guard   httpwire.Guard
	ran     *ranRow // set by the stub under the guard, reset before each request
	prefix  string
}

type ranRow struct {
	row   string
	shape httpwire.Shape
}

// markGuard records each principal the app's guard admits, then hands the
// admission to the binder's own checks, so a principal the guard admits by
// a scheme the row does not accept is refused as in production.
type markGuard struct {
	httpwire.Guard
	shape httpwire.ShapeGuard
	m     *matrix
}

func (g markGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	adm := g.Guard.Admit(r, row, a, holds)
	if v, ok := wirelink.Admitted(adm); ok {
		p, _ := v.(httpwire.Principal)
		g.m.ran = &ranRow{row: row, shape: g.shape.Shape(p)}
	}
	return adm
}

// personMarkGuard is markGuard over a guard that is a PersonGuard too.
type personMarkGuard struct {
	httpwire.PersonGuard
	markGuard
}

func isShapeGuard(g httpwire.Guard) bool {
	_, ok := g.(httpwire.ShapeGuard)
	return ok
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// cell serves ep once as c and checks the answer.
func (m *matrix) cell(ep *httpwire.Endpoint, c Credential) {
	m.t.Helper()
	path := wildcard.ReplaceAllString(wirelink.FullPath(m.prefix, ep), "x")
	r := c.Apply(httptest.NewRequestWithContext(m.t.Context(), ep.Method, "https://example.com"+path, nil))
	m.expect(ep, c, r)
	m.ran = nil
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, r)
	at := fmt.Sprintf("httpwiretest: row %q: %s", ep.Name, c.Name)
	want := expected(ep.Access, c)
	if want == "" {
		m.ranAs(at, ep, c, rec)
		return
	}
	if m.ran != nil {
		m.t.Errorf("%s ran the row, want %s", at, want)
		return
	}
	spec, ok := m.catalog.Lookup(want)
	if !ok {
		m.t.Errorf("%s: the catalog has no %s, the answer the row's Access gives", at, want)
		return
	}
	got := answerCode(r, rec)
	if rec.Code != spec.Status || r.Method != http.MethodHead && got != want {
		m.t.Errorf("%s answered %d %s, want %d %s", at, rec.Code, got, spec.Status, want)
		return
	}
	challenge := rec.Header().Get("WWW-Authenticate")
	switch {
	case rec.Code == http.StatusUnauthorized && challenge == "":
		m.t.Errorf("%s answered 401 with no WWW-Authenticate (RFC 9110 section 15.5.2)", at)
	case want == codeScopeRequired && !strings.Contains(challenge, `error="insufficient_scope"`):
		m.t.Errorf("%s answered %s without error=\"insufficient_scope\" in WWW-Authenticate (RFC 6750 section 3.1)", at, want)
	}
}

// expect sets the Account-Expect a client sends with a session's write: the
// account its screen was built for.
func (m *matrix) expect(ep *httpwire.Endpoint, c Credential, r *http.Request) {
	write := ep.Method != http.MethodGet && ep.Method != http.MethodHead
	if !write || c.Kind != Session && c.Kind != SessionStepUp && c.Kind != SessionRecent || r.Header.Get("Account-Expect") != "" {
		return
	}
	if p, ok := admitted(m.guard, ep, r); ok && p.Kind() == httpwire.ShapeSession {
		r.Header.Set("Account-Expect", strconv.Quote(p.Hint()))
	}
}

// ranAs checks a cell whose credential the row's Access admits.
func (m *matrix) ranAs(at string, ep *httpwire.Endpoint, c Credential, rec *httptest.ResponseRecorder) {
	m.t.Helper()
	switch {
	case m.ran == nil && rec.Code >= http.StatusBadRequest:
		m.t.Errorf("%s answered %d %s, want the row to run", at, rec.Code, answerCode(nil, rec))
	case m.ran == nil || m.ran.row != ep.Name:
		m.t.Errorf("%s was not served: the guard answered %d without running the row", at, rec.Code)
	case answerCode(nil, rec) == codeNotRun:
		m.t.Errorf("%s: the binder answered internal_not_run to a request the guard admitted: a principal or scheme the row does not admit, or a code off Guard.Codes", at)
	case answerCode(nil, rec) == codeAccountMismatch:
		// The binder refused the admitted principal; a refusal of the
		// matrix's own bodiless request is not the guard's.
		m.t.Errorf("%s answered %d %s after the guard admitted it, want the row to run", at, rec.Code, answerCode(nil, rec))
	case !sameShape(m.ran.shape, ep, c):
		m.t.Errorf("%s ran the row as principal %s %q, want the credential's", at, shapeNames[m.ran.shape.Principal], m.ran.shape.Scopes)
	}
}

// expected is the code a's rules give c, "" when the row runs. Each 401
// carries WWW-Authenticate, and auth_scope_required its RFC 6750
// error="insufficient_scope".
func expected(a httpwire.Access, c Credential) errcode.Code {
	if a.Class == httpwire.Public {
		return ""
	}
	switch c.Kind {
	case None:
		return codeAuthRequired
	case KeyInvalid:
		return codeKeyInvalid
	case Key:
		switch {
		case a.PersonOnly:
			return codePersonRequired
		case a.Class == httpwire.Session:
			return codeSessionRequired
		case a.Scope != "" && !slices.Contains(c.Scopes, a.Scope):
			return codeScopeRequired
		}
	case Session, SessionStepUp, SessionRecent:
		return sessionExpected(a, c)
	}
	return ""
}

// sessionExpected is expected for a session credential: a full sign-in
// form passes only a session that signed in in full recently.
func sessionExpected(a httpwire.Access, c Credential) errcode.Code {
	switch {
	case a.Class == httpwire.Key:
		return codeKeyRequired
	case a.Scope != "" && !slices.Contains(c.Scopes, a.Scope):
		return codeForbidden
	case a.RecentAuth == httpwire.RecentStepUp && c.Kind == Session,
		a.RecentAuth == httpwire.RecentFullSignIn && c.Kind != SessionRecent:
		return codeRecentRequired
	}
	return ""
}

// sameShape reports whether s is c's principal on ep: anonymous on a Public
// row, which reads no credential, and with no valid credential, else a
// session or a key holding exactly c's scopes.
func sameShape(s httpwire.Shape, ep *httpwire.Endpoint, c Credential) bool {
	if ep.Access.Class == httpwire.Public {
		return s.Principal == httpwire.ShapeAnonymous
	}
	scoped := slices.Equal(s.Scopes, slices.Sorted(slices.Values(c.Scopes)))
	switch c.Kind {
	case Session, SessionStepUp, SessionRecent:
		return s.Principal == httpwire.ShapeSession && scoped
	case Key:
		return s.Principal == httpwire.ShapeKey && scoped
	case None, KeyInvalid:
		return s.Principal == httpwire.ShapeAnonymous
	}
	return s.Principal == httpwire.ShapeAnonymous
}

// answerCode is an error answer's code, "" for one with no envelope (a
// HEAD answer's included).
func answerCode(r *http.Request, rec *httptest.ResponseRecorder) errcode.Code {
	if r != nil && r.Method == http.MethodHead {
		return ""
	}
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		return ""
	}
	return env.Code
}

var shapeNames = map[httpwire.ShapeKind]string{httpwire.ShapeAnonymous: "anonymous", httpwire.ShapeSession: "session", httpwire.ShapeKey: "key"}
