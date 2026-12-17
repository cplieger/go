package httpwiretest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/field"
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

// Expect answers the code guard refuses c with on row, or "" where the
// guard admits c. It gets the derived row, its Access and PersonActions
// among them. The guard's owner writes it from the
// guard's own policy, so the matrix holds no copy of it. It refuses None
// and KeyInvalid on every row that is not Public: the matrix has no
// principal to hold such an admission to.
type Expect func(row *httpwire.Endpoint, c Credential) errcode.Code

// AccessMatrix builds an API of table with guard, which must be a
// ShapeGuard, and opts, each row bound to a stub (an adapter's rows
// included, on copies of its adapters), and serves each row once
// per credential over HTTPS. It fails t, naming the row and the credential,
// wherever the answer is not the code expect gives for the row,
// or the guard does not admit the credential's principal where expect
// admits it, or the binder then refuses that principal. Each request is
// marked as passed by httpserver's gate checking the table's credential
// names (httpserver.WithTestAuthorityCovering), so a write of a table whose
// CredentialNames name a credential reaches the guard. A table New refuses
// fails t at once.
func AccessMatrix(t testing.TB, table *httpwire.Table, guard httpwire.Guard, creds []Credential, expect Expect, opts ...httpwire.Option) {
	t.Helper()
	switch {
	case table == nil || guard == nil || expect == nil:
		t.Fatal("httpwiretest: AccessMatrix needs a table, a guard and an Expect")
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
	m := &matrix{t: t, want: expect}
	bs := make([]httpwire.Binding, 0, len(table.Endpoints))
	for i := range table.Endpoints {
		b, _ := wirelink.Stub(&table.Endpoints[i]).(httpwire.Binding)
		bs = append(bs, b)
	}
	sg, _ := guard.(httpwire.ShapeGuard)
	mg := markGuard{Guard: guard, shape: sg, m: m}
	marked := markedGuard(guard, mg)
	api, err := httpwire.New(stubAdapters(table), bs, append(slices.Clone(opts), httpwire.WithGuard(marked))...)
	if err != nil {
		t.Fatalf("httpwiretest: AccessMatrix: New: %v", err)
		return
	}
	tb := api.Table()
	m.api, m.catalog, m.table, m.guard = api, tb.Catalog, tb, guard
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
	want    Expect
	ran     *ranRow // set by markGuard when the guard admits, reset before each request
	table   *httpwire.Table
}

type ranRow struct {
	row   string
	shape httpwire.Shape
	kind  httpwire.ShapeKind // the admitted principal's own kind
	// person is set when the guard's Person refused an action the row lists.
	person bool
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
		g.m.ran = &ranRow{row: row, shape: g.shape.Shape(p), kind: p.Kind()}
	}
	return adm
}

// personMarkGuard is markGuard over a guard that is a PersonGuard too.
type personMarkGuard struct {
	httpwire.PersonGuard
	markGuard
}

// Person records a refusal, the guard's own answer after Admit.
func (g personMarkGuard) Person(ctx context.Context, action string) error {
	err := g.PersonGuard.Person(ctx, action)
	if err != nil {
		g.m.ran.person = true
	}
	return err
}

// auditMarkGuard is markGuard over a guard that is a RefusalAuditor too.
type auditMarkGuard struct {
	httpwire.RefusalAuditor
	markGuard
}

// personAuditMarkGuard is personMarkGuard over a guard that is a
// RefusalAuditor too.
type personAuditMarkGuard struct {
	httpwire.RefusalAuditor
	personMarkGuard
}

// markedGuard answers mg with the two optional parts it forwards when guard
// has them, PersonGuard and RefusalAuditor, so the binder hands each what
// it would in production.
func markedGuard(guard httpwire.Guard, mg markGuard) httpwire.Guard {
	pg, person := guard.(httpwire.PersonGuard)
	ra, audit := guard.(httpwire.RefusalAuditor)
	switch {
	case person && audit:
		return personAuditMarkGuard{RefusalAuditor: ra, personMarkGuard: personMarkGuard{pg, mg}}
	case person:
		return personMarkGuard{PersonGuard: pg, markGuard: mg}
	case audit:
		return auditMarkGuard{RefusalAuditor: ra, markGuard: mg}
	}
	return mg
}

func isShapeGuard(g httpwire.Guard) bool {
	_, ok := g.(httpwire.ShapeGuard)
	return ok
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// cell serves ep once as c and checks the answer.
func (m *matrix) cell(ep *httpwire.Endpoint, c Credential) {
	m.t.Helper()
	r := m.request(ep, c)
	m.ran = nil
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, r)
	at := fmt.Sprintf("httpwiretest: row %q: %s", ep.Name, c.Name)
	// A copy, so an Expect cannot rewrite the row later cells serve: the
	// Access, its Schemes included, reaches the guard again.
	row := *ep
	row.Access.Schemes = slices.Clone(ep.Access.Schemes)
	row.PersonActions = slices.Clone(ep.PersonActions)
	want := m.want(&row, c)
	if want == "" && ep.Access.Class != httpwire.Public && (c.Kind == None || c.Kind == KeyInvalid) {
		m.t.Errorf("%s: Expect admits it on a row that is not Public; the matrix has no principal for it", at)
		return
	}
	if want == "" {
		m.ranAs(at, ep, c, rec)
		return
	}
	if wirelink.BinderOnly(want) {
		m.t.Errorf("%s: Expect gives %s, which only the binder answers", at, want)
		return
	}
	spec, ok := m.catalog.Lookup(want)
	if !ok {
		m.t.Errorf("%s: the catalog has no %s, the answer Expect gives", at, want)
		return
	}
	// The guard answers by refusing in Admit or in Person; an answer the
	// binder or the row gives after the guard admitted is not the guard's.
	got := answerCode(rec)
	switch {
	case m.ran != nil && !m.ran.person:
		m.t.Errorf("%s: the guard admitted it and the binder or the row answered %d %s, want the guard to refuse with %d %s", at, rec.Code, got, spec.Status, want)
	case rec.Code != spec.Status || got != want:
		m.t.Errorf("%s answered %d %s, want %d %s", at, rec.Code, got, spec.Status, want)
	}
}

// request is the request cell serves ep with as c: marked as passed by
// httpserver's gate checking the table's credential names, so a write of
// a table whose CredentialNames name a credential reaches the guard, and a
// session's write names its account.
func (m *matrix) request(ep *httpwire.Endpoint, c Credential) *http.Request {
	path := wildcard.ReplaceAllString(m.table.Path(ep), "x")
	r := c.Apply(httptest.NewRequestWithContext(m.t.Context(), ep.Method, "https://example.com"+path, nil))
	// The mark goes on the request Apply answered, which may carry its own
	// context.
	r = r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "example.com", m.table.CredentialNames()))
	m.accountExpect(ep, c, r)
	return r
}

// accountExpect sets the Account-Expect a client sends with a session's
// write: the account its screen was built for.
func (m *matrix) accountExpect(ep *httpwire.Endpoint, c Credential, r *http.Request) {
	write := ep.Method != http.MethodGet
	if !write || c.Kind != Session && c.Kind != SessionStepUp && c.Kind != SessionRecent || field.Given(r.Header, "Account-Expect") {
		return
	}
	if p, ok := admitted(m.guard, ep, r); ok && p.Kind() == httpwire.ShapeSession {
		// A blank value under any spelling is no value: the default
		// replaces every one.
		field.Delete(r.Header, "Account-Expect")
		r.Header.Set("Account-Expect", strconv.Quote(p.Hint()))
	}
}

// ranAs checks a cell whose credential expect admits.
func (m *matrix) ranAs(at string, ep *httpwire.Endpoint, c Credential, rec *httptest.ResponseRecorder) {
	m.t.Helper()
	switch {
	case m.ran == nil && rec.Code >= http.StatusBadRequest:
		m.t.Errorf("%s answered %d %s, want the row to run", at, rec.Code, answerCode(rec))
	case m.ran == nil || m.ran.row != ep.Name:
		m.t.Errorf("%s was not served: the guard answered %d without running the row", at, rec.Code)
	case answerCode(rec) == httpwire.CodeInternalNotRun:
		m.t.Errorf("%s: the binder answered internal_not_run to a request the guard admitted: a principal or scheme the row does not admit, or a code off Guard.Codes", at)
	case answerCode(rec) == httpwire.CodeAccountMismatch:
		// The binder refused the admitted principal; a refusal of the
		// matrix's own bodiless request is not the guard's.
		m.t.Errorf("%s answered %d %s after the guard admitted it, want the row to run", at, rec.Code, answerCode(rec))
	case m.ran.person:
		m.t.Errorf("%s: the guard's Person refused it with %d %s, want the row to run", at, rec.Code, answerCode(rec))
	case m.ran.shape.Principal != m.ran.kind:
		m.t.Errorf("%s: the guard's Shape names kind %s for a principal of kind %s", at, shapeNames[m.ran.shape.Principal], shapeNames[m.ran.kind])
	case !sameShape(m.ran.shape, ep, c):
		m.t.Errorf("%s ran the row as principal %s %q, want the credential's", at, shapeNames[m.ran.shape.Principal], m.ran.shape.Scopes)
	}
}

// sameShape reports whether s holds c's principal on ep: any shape on a
// Public row, whose anonymous kind the binder and the kind check already
// hold, else a session or a key holding exactly c's scopes. cell sends a
// None or KeyInvalid credential here only on a Public row.
func sameShape(s httpwire.Shape, ep *httpwire.Endpoint, c Credential) bool {
	if ep.Access.Class == httpwire.Public {
		return true
	}
	kind := httpwire.ShapeSession
	if c.Kind == Key {
		kind = httpwire.ShapeKey
	}
	return s.Principal == kind && slices.Equal(s.Scopes, slices.Sorted(slices.Values(c.Scopes)))
}

// answerCode is an error answer's code, "" for one with no envelope. The
// matrix sends each row's own method, never HEAD.
func answerCode(rec *httptest.ResponseRecorder) errcode.Code {
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		return ""
	}
	return env.Code
}

var shapeNames = map[httpwire.ShapeKind]string{0: "none", httpwire.ShapeAnonymous: "anonymous", httpwire.ShapeSession: "session", httpwire.ShapeKey: "key"}
