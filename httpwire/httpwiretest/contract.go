// Package httpwiretest checks an app's httpwire API from its handler tests:
// every answer against its row's declared statuses, Go types and bounds,
// and each owner package's sentinels against its code table.
package httpwiretest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/field"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// Case is one request Contract serves. A case naming no row, a Stream or Socket row,
// or a request the API routes to another row fails.
type Case struct {
	// Request is built by the test, carrying its own principal.
	Request *http.Request
	// Row is a row name of the API's table.
	Row string
	// Refused says that the request must be refused before the row's handler
	// runs: a caller with no right to the row, or a request its types refuse.
	// The case then fails when the handler was entered, the request passed or
	// the server failed.
	Refused bool
}

// SameShape names two principals of one shape (two users of one role, two
// keys of one scope) that own different records in the fixture store.
type SameShape struct {
	// A and B each return a copy of the request carrying their principal.
	A, B func(*http.Request) *http.Request
}

// Option configures Contract.
type Option func(*options)

type options struct {
	leftOut map[string]string // nil without WithEveryRow
	logs    func() string
	secrets []string
	pairs   []SameShape
}

// WithSameShape serves every case of a read row with Changes and no Personal
// as both principals, and fails the row when the guard, which must be a
// ShapeGuard, gives the principals it admits or refuses two shapes, or
// their answers differ as JSON values (a List answer's cursors left out).
// Every such row then needs a case. It may be passed more than once; each
// pair runs over every such case.
func WithSameShape(s SameShape) Option {
	return func(o *options) { o.pairs = append(o.pairs, s) }
}

// Contract serves each case through api and fails t, naming the row, on any
// answer outside the row's declared shapes (a status, body, media type or
// envelope; a refusal's request_id may name an earlier request, as a
// replay's does, and a HEAD answer's body is not read). It judges the
// header the answer's status went out with, so a Raw producer whose type
// only net/http's sniffing of the body would give fails the type check:
// set the type before the status. docs/testing.md lists each check.
func Contract(t testing.TB, api *httpwire.API, cases []Case, opts ...Option) {
	t.Helper()
	if api == nil {
		t.Fatal("httpwiretest: Contract of a nil API")
		return
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	c := newChecker(t, api)
	c.logs, c.secrets = o.logs, o.secrets
	if !c.plainSecrets() {
		return
	}
	covered, ran := map[string]bool{}, map[string]bool{}
	for _, cs := range cases {
		ep, body, ok := c.admit(cs)
		if !ok {
			continue
		}
		ran[ep.Name] = c.serveCase(ep, cs, body).ran || ran[ep.Name]
		if len(o.pairs) == 0 || !sameShapeRow(ep) {
			continue
		}
		covered[ep.Name] = true
		for _, p := range o.pairs {
			c.sameShape(ep, cs.Request, body, p)
		}
	}
	if len(o.pairs) > 0 {
		c.uncovered(covered)
	}
	c.everyRow(o.leftOut, ran)
}

// sameShapeRow reports whether WithSameShape covers ep.
func sameShapeRow(ep *httpwire.Endpoint) bool {
	return len(ep.Changes) > 0 && !ep.Personal
}

type checker struct {
	t       testing.TB
	api     *httpwire.API
	guard   httpwire.Guard
	catalog *httpwire.Catalog
	rows    map[string]*httpwire.Endpoint
	mux     *http.ServeMux
	table   *httpwire.Table
	order   []*httpwire.Endpoint
	logs    func() string
	secrets []string
	// gateChecked is whether the binder refuses a write no gate covering
	// the table's credential names passed.
	gateChecked bool
}

func newChecker(t testing.TB, api *httpwire.API) *checker {
	b := wirelink.Inspect(api)
	tb := api.Table()
	c := &checker{t: t, api: api, catalog: tb.Catalog, rows: map[string]*httpwire.Endpoint{}, mux: http.NewServeMux(), table: tb}
	c.guard, _ = b.Guard.(httpwire.Guard)
	n := tb.CredentialNames()
	c.gateChecked = len(n.Cookies) > 0 || n.EveryWrite
	add := func(ep *httpwire.Endpoint) {
		c.rows[ep.Name] = ep
		c.order = append(c.order, ep)
		c.mux.Handle(pattern(tb, ep), http.NotFoundHandler())
	}
	for i := range tb.Endpoints {
		add(&tb.Endpoints[i])
	}
	return c
}

// uncovered fails every row WithSameShape covers that no case served.
func (c *checker) uncovered(covered map[string]bool) {
	for _, ep := range c.order {
		if sameShapeRow(ep) && !covered[ep.Name] {
			c.t.Errorf("httpwiretest: row %q has Changes and no Personal, so WithSameShape needs a case of it; it has no case", ep.Name)
		}
	}
}

// admit finds a case's row and reads its request body once, so the request
// can be served more than once.
func (c *checker) admit(cs Case) (ep *httpwire.Endpoint, body []byte, ok bool) {
	ep, ok = c.rows[cs.Row]
	switch {
	case !ok:
		c.t.Errorf("httpwiretest: case for %q: the API's table has no row of that name", cs.Row)
		return nil, nil, false
	case cs.Request == nil:
		c.t.Errorf("httpwiretest: row %q: the case has no Request", cs.Row)
		return nil, nil, false
	case cs.Refused && c.table.AdmittedBy(ep) != "":
		c.t.Errorf("httpwiretest: row %q: the case is Refused, and adapter %q decides in the row's handler who may call it, so the handler always runs", cs.Row, ep.Adapter)
		return nil, nil, false
	case ep.Kind == httpwire.Stream:
		c.t.Errorf("httpwiretest: row %q is a Stream row, whose answer Contract cannot read", cs.Row)
		return nil, nil, false
	case ep.Kind == httpwire.Socket:
		c.t.Errorf("httpwiretest: row %q is a Socket row, which Contract cannot open: give a case for its check, %s.check", cs.Row, cs.Row)
		return nil, nil, false
	}
	if !c.reaches(ep, cs.Request) {
		c.t.Errorf("httpwiretest: row %q: the case's %s %s does not reach the row (%s %s)", cs.Row, cs.Request.Method, cs.Request.URL.Path, ep.Method, ep.Path)
		return nil, nil, false
	}
	if c.gateChecked && ep.Method != http.MethodGet && ep.Method != http.MethodHead {
		if !httpserver.CrossOriginCovers(cs.Request, c.table.CredentialNames()) {
			c.t.Errorf("httpwiretest: row %q: the case's write passed no gate covering the table's credential names, so the binder would answer internal_not_run with no handler run and the case is not served; build its request under httpserver.WithTestAuthorityCovering(ctx, host, table.CredentialNames())", cs.Row)
			return nil, nil, false
		}
	}
	if cs.Request.Body != nil {
		var err error
		if body, err = io.ReadAll(cs.Request.Body); err != nil {
			c.t.Errorf("httpwiretest: row %q: reading the case's body: %v", cs.Row, err)
			return nil, nil, false
		}
	}
	return ep, body, true
}

// reaches reports whether the API's routing sends r to ep, so a literal
// row's path never reaches a parameter row beside it.
func (c *checker) reaches(ep *httpwire.Endpoint, r *http.Request) bool {
	_, got := c.mux.Handler(r)
	return got == pattern(c.table, ep)
}

func pattern(table *httpwire.Table, ep *httpwire.Endpoint) string {
	return ep.Method + " " + table.Path(ep)
}

func withBody(r *http.Request, body []byte) *http.Request {
	c := r.Clone(r.Context())
	if r.Body != nil {
		c.Body = io.NopCloser(bytes.NewReader(body))
		c.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	}
	return c
}

// served is an answer, and whether the row's handler was entered for it.
type served struct {
	*httptest.ResponseRecorder

	ran bool
}

// serveCase serves cs, and under WithSecrets a Keyed row's once more, which
// reads its kept answer.
func (c *checker) serveCase(ep *httpwire.Endpoint, cs Case, body []byte) served {
	serve := func() served {
		got := c.serve(ep, withBody(cs.Request, body))
		if cs.Refused {
			c.refusedFirst(ep, cs.Request, got)
		}
		return got
	}
	first := serve()
	if ep.Keyed && len(c.secrets) > 0 {
		serve()
	}
	return first
}

type answer struct {
	rec  *httptest.ResponseRecorder
	fail func(format string, args ...any)
}

func (c *checker) serve(ep *httpwire.Endpoint, r *http.Request) served {
	before := c.logged()
	out := c.ask(r)
	rec := out.ResponseRecorder
	a := answer{rec: rec, fail: func(format string, args ...any) {
		c.t.Errorf("httpwiretest: row %q, %s %s answered %d: %s", ep.Name, r.Method, r.URL.RequestURI(), rec.Code, fmt.Sprintf(format, args...))
	}}
	c.check(ep, r, a)
	c.keepsSecrets(ep, a, before)
	return out
}

// ask serves r and counts the entries into its row's handler.
func (c *checker) ask(r *http.Request) served {
	rec, ran := httptest.NewRecorder(), &atomic.Int32{}
	c.api.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), wirelink.Ran{}, ran)))
	return served{rec, ran.Load() > 0}
}

func (c *checker) check(ep *httpwire.Endpoint, r *http.Request, a answer) {
	st := a.rec.Code
	if c.conditionalAnswer(ep, r, a) {
		return
	}
	statuses := successes(ep)
	resp, declared := statuses[st]
	switch {
	case declared && r.Method != http.MethodHead:
		success(ep, r, st, resp, a)
		if ep.List && st == ep.Status {
			if p := wirelink.PageProblem(r, a.rec.Body.Bytes()); p != "" {
				a.fail("the page breaks a page rule: %s", p)
			}
		}
	case declared && ep.Kind == httpwire.Redirect:
		redirect(a)
	case declared:
	case st >= 200 && st < 300, ep.Kind == httpwire.Redirect && st >= 300 && st < 400:
		a.fail("success status %d is not declared; the row declares %v", st, sortedKeys(statuses))
	case r.Method != http.MethodHead:
		c.refusal(ep, a)
	}
}

// conditionalAnswer checks the conditional rule on a 304 or a Conditional
// row's 200, reporting whether the answer was a 304, which nothing else
// declares.
func (c *checker) conditionalAnswer(ep *httpwire.Endpoint, r *http.Request, a answer) bool {
	switch {
	case a.rec.Code == http.StatusNotModified:
		notModified(ep, r, a)
		if ep.Conditional && field.Given(r.Header, headerIfNoneMatch) {
			c.validator(r, a)
		}
		return true
	case ep.Conditional && a.rec.Code == http.StatusOK:
		c.conditional(ep, r, a)
	}
	return false
}

// notModified checks a 304: only a Conditional row answers one, and only
// to a request carrying If-None-Match. The binder sends no 304 body.
func notModified(ep *httpwire.Endpoint, r *http.Request, a answer) {
	switch {
	case !ep.Conditional:
		a.fail("a 304 on a row that is not Conditional")
	case !field.Given(r.Header, headerIfNoneMatch):
		a.fail("a 304 to a request with no If-None-Match")
	}
}

// validator judges a Conditional row's 304 against the answer to r without
// If-None-Match: that 200 carries one entity-tag, r must match it, and the
// 304 sends the ETag, Cache-Control, Vary and Expires that 200 sends (RFC
// 9110 sections 13.1.2 and 15.4.5).
func (c *checker) validator(r *http.Request, a answer) {
	plain := r.Clone(r.Context())
	field.Delete(plain.Header, headerIfNoneMatch)
	if plain.Body != nil {
		plain.Body = http.NoBody
	}
	current := httptest.NewRecorder()
	c.api.ServeHTTP(current, plain)
	if current.Code != http.StatusOK {
		a.fail("a 304 while the request without If-None-Match answers %d", current.Code)
		return
	}
	// The binder hands the handler a header with every spelling of a field
	// merged under its canonical key, which httpserver.IfNoneMatch reads,
	// so the case's values under every spelling are what it judges here.
	// It compares weakly against a strong tag, so a weak current tag goes
	// without its W/, which weak comparison ignores on both sides (RFC 9110
	// section 8.8.3.2).
	etag, problem := entityTag(current.Result().Header)
	if problem != "" {
		a.fail("a 304 while the request without If-None-Match answers %s", problem)
		return
	}
	inm := field.Values(r.Header, headerIfNoneMatch)
	if !httpserver.IfNoneMatch(http.Header{headerIfNoneMatch: inm}, strings.TrimPrefix(etag, "W/")) {
		a.fail("a 304 to If-None-Match %s, which does not match the current ETag %s", strings.Join(inm, ", "), etag)
	}
	for _, name := range []string{"ETag", "Cache-Control", "Vary", "Expires"} {
		want, got := current.Result().Header.Values(name), a.sent().Values(name)
		switch {
		case len(want) == 0:
		case len(got) == 0:
			a.fail("a 304 with no %s; the 200 sends %s", name, strings.Join(want, ", "))
		case !slices.Equal(got, want):
			a.fail("a 304 with %s %s; the 200 sends %s", name, strings.Join(got, ", "), strings.Join(want, ", "))
		}
	}
}

// conditional checks that a Conditional row's 200 carries one entity-tag,
// and that its request's If-None-Match, when it has one, does not match
// that tag, which asks a 304 (RFC 9110 section 13.1.2); a request with no
// If-None-Match it sends again naming that tag and expects a 304.
func (c *checker) conditional(ep *httpwire.Endpoint, r *http.Request, a answer) {
	etag, problem := entityTag(a.sent())
	switch {
	case problem != "":
		a.fail("%s", problem)
		return
	case field.Given(r.Header, headerIfNoneMatch):
		// IfNoneMatch compares weakly against the strong form of a tag
		// (RFC 9110 section 8.8.3.2), as validator does.
		if inm := field.Values(r.Header, headerIfNoneMatch); httpserver.IfNoneMatch(http.Header{headerIfNoneMatch: inm}, strings.TrimPrefix(etag, "W/")) {
			a.fail("a 200 to If-None-Match %s, which matches its ETag %s; want 304", strings.Join(inm, ", "), etag)
		}
		return
	}
	again := r.Clone(r.Context())
	field.Delete(again.Header, headerIfNoneMatch)
	again.Header.Set(headerIfNoneMatch, etag)
	if again.Body != nil {
		again.Body = http.NoBody
	}
	if rec := c.serve(ep, again); rec.Code != http.StatusNotModified {
		c.t.Errorf("httpwiretest: row %q, %s %s sent again with If-None-Match %s answered %d, want 304", ep.Name, r.Method, r.URL.RequestURI(), etag, rec.Code)
	}
}

const headerIfNoneMatch = "If-None-Match"

// entityTag is the one entity-tag a Conditional row's 200 sends in h, else
// why it sends none (RFC 9110 sections 8.8.3 and 13.1.2).
func entityTag(h http.Header) (tag, problem string) {
	tags := h.Values("ETag")
	switch {
	case len(tags) == 0:
		return "", "a 200 with no ETag on a Conditional row"
	case len(tags) > 1:
		return "", fmt.Sprintf("a 200 with %d ETag values (%s); an answer carries one", len(tags), strings.Join(tags, ", "))
	case !isEntityTag(tags[0]):
		return "", fmt.Sprintf("ETag %q is not an entity-tag (RFC 9110 section 8.8.3)", tags[0])
	}
	return tags[0], ""
}

// isEntityTag reports whether s is [W/] DQUOTE *etagc DQUOTE.
func isEntityTag(s string) bool {
	s = strings.TrimPrefix(s, "W/")
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	for _, ch := range []byte(s[1 : len(s)-1]) {
		if ch == '"' || ch < 0x21 || ch == 0x7f {
			return false
		}
	}
	return true
}

func successes(ep *httpwire.Endpoint) map[int]reflect.Type {
	out := map[int]reflect.Type{ep.Status: ep.Response}
	for _, s := range ep.Successes {
		out[s.Status] = s.Response
	}
	return out
}

func sortedKeys(m map[int]reflect.Type) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func success(ep *httpwire.Endpoint, r *http.Request, status int, resp reflect.Type, a answer) {
	body := a.rec.Body.Bytes()
	switch {
	case ep.Kind == httpwire.Redirect:
		redirect(a)
	case ep.Kind == httpwire.Raw && status == ep.Status:
		mediaIn(a, ep.ContentTypes)
	case ep.Kind == httpwire.Raw || resp == nil:
		if len(body) != 0 {
			a.fail("a body of %d bytes on a status the row declares none for", len(body))
		}
	default:
		if mediaIs(a, mediaJSON, "the row declares") {
			for _, p := range wirelink.Answer(resp, body, "") {
				a.fail("the body breaks %s %s", resp, p)
			}
			if o := wirelink.Unfilled(resp, body, r.URL.Query().Get("offers") == "true"); o != "" {
				a.fail("the body leaves out %s, which OffersOf fills", o)
			}
		}
	}
}

// redirect fails a redirect, a HEAD's included, that carries no one
// Location holding more than whitespace.
func redirect(a answer) {
	if locs := a.sent().Values("Location"); len(locs) != 1 || textproto.TrimString(locs[0]) == "" {
		a.fail("a redirect with the Location values %q; it carries one", locs)
	}
}

const mediaJSON = "application/json"

func mediaIn(a answer, types []string) {
	ct, ok := oneContentType(a)
	if !ok {
		return
	}
	media, _, err := mime.ParseMediaType(ct)
	if err == nil && slices.ContainsFunc(types, func(t string) bool {
		m, _, _ := mime.ParseMediaType(t)
		return m == media
	}) {
		return
	}
	a.fail("Content-Type %q; the row declares %s", ct, strings.Join(types, ", "))
}

func mediaIs(a answer, want, whose string) bool {
	ct, ok := oneContentType(a)
	if !ok {
		return false
	}
	media, _, err := mime.ParseMediaType(ct)
	if err != nil || media != want {
		a.fail("Content-Type %q; %s %s", ct, whose, want)
		return false
	}
	return true
}

// oneContentType is the answer's one Content-Type, failing it for two or
// more: the binder merges every spelling into the canonical key before the
// status goes out, so two values are two the producer set.
func oneContentType(a answer) (string, bool) {
	if vs := a.sent().Values("Content-Type"); len(vs) > 1 {
		a.fail("%d Content-Type values (%s); an answer carries one", len(vs), strings.Join(vs, ", "))
		return "", false
	}
	return a.sent().Get("Content-Type"), true
}

// sent is the header the answer went out with, as its status was written.
// The binder canonicalized it, so every read is under the canonical key.
func (a answer) sent() http.Header { return a.rec.Result().Header }

func (c *checker) refusal(ep *httpwire.Endpoint, a answer) {
	if !mediaIs(a, mediaJSON, "an error envelope is") {
		return
	}
	env, err := httpwire.DecodeEnvelope(a.rec.Body.Bytes())
	if err != nil {
		a.fail("the body is not an error envelope: %v", err)
		return
	}
	if !slices.Contains(ep.Errors, env.Code) {
		a.fail("code %q is outside the row's union", env.Code)
	}
	if spec, ok := c.catalog.Lookup(env.Code); ok && spec.Status != a.rec.Code {
		a.fail("code %q is answered at %d by the catalog", env.Code, spec.Status)
	}
	if !httpserver.ValidRequestID(env.RequestID) {
		a.fail("request_id %q is not a valid request id", env.RequestID)
	}
	dt, typed := c.catalog.Detail(env.Code)
	switch {
	case len(env.Detail) > 0 && !typed:
		a.fail("code %q carries a detail, which its catalog entry types none of", env.Code)
	case len(env.Detail) > 0:
		for _, p := range wirelink.Answer(dt, env.Detail, "detail") {
			a.fail("the detail breaks %s %s", dt, p)
		}
	}
}

// sameShape serves r as both principals of p with one request id and fails
// the row when the guard refuses either, tells their shapes apart, or their
// answers differ.
func (c *checker) sameShape(ep *httpwire.Endpoint, r *http.Request, body []byte, p SameShape) {
	id := httpserver.NewRequestID()
	as := func(f func(*http.Request) *http.Request) *http.Request {
		if f == nil {
			return nil
		}
		out := f(withBody(r, body))
		if out == nil {
			return nil
		}
		return out.WithContext(httpserver.WithRequestID(out.Context(), id))
	}
	ra, rb := as(p.A), as(p.B)
	if ra == nil || rb == nil {
		c.t.Errorf("httpwiretest: row %q: a SameShape principal function is nil or answered a nil request", ep.Name)
		return
	}
	if c.guard != nil && !c.sameAdmission(ep, ra, rb) {
		return
	}
	a, b := c.serve(ep, ra), c.serve(ep, rb)
	if a.Code != b.Code || !sameBody(ep.List, a.Body.Bytes(), b.Body.Bytes()) {
		c.t.Errorf("httpwiretest: row %q: the two SameShape principals' answers differ, so the row's reads differ per principal and it must be Personal: %d %s and %d %s",
			ep.Name, a.Code, clip(a.Body.Bytes()), b.Code, clip(b.Body.Bytes()))
	}
}

// sameAdmission reports whether the guard admits both of a SameShape pair's
// requests at one shape, failing the row when it does not.
func (c *checker) sameAdmission(ep *httpwire.Endpoint, ra, rb *http.Request) bool {
	sg, ok := c.guard.(httpwire.ShapeGuard)
	if !ok {
		c.t.Errorf("httpwiretest: row %q: WithSameShape needs a Guard implementing httpwire.ShapeGuard", ep.Name)
		return false
	}
	pa, okA := admitted(c.guard, ep, ra)
	pb, okB := admitted(c.guard, ep, rb)
	if sa, sb := sg.Shape(pa), sg.Shape(pb); sa.Principal != sb.Principal || !slices.Equal(sa.Scopes, sb.Scopes) {
		c.t.Errorf("httpwiretest: row %q: the guard gives the two SameShape principals different shapes, %+v and %+v", ep.Name, sa, sb)
		return false
	}
	if !okA || !okB {
		c.t.Errorf("httpwiretest: row %q: the guard refuses a SameShape principal, so the two answers compare no read", ep.Name)
		return false
	}
	return true
}

// admitted runs g's admission of a bodiless copy of r on ep, answering the
// principal it admits or refuses, and ok false for a refusal.
func admitted(g httpwire.Guard, ep *httpwire.Endpoint, r *http.Request) (httpwire.Principal, bool) {
	p, _, ok := decided(g, ep, r)
	return p, ok
}

// decided is admitted with the scheme g admits the principal by.
func decided(g httpwire.Guard, ep *httpwire.Endpoint, r *http.Request) (p httpwire.Principal, scheme string, ok bool) {
	c := r.Clone(r.Context())
	c.Body, c.GetBody, c.ContentLength = http.NoBody, nil, 0
	row, holds := wirelink.Heard(ep)
	adm := g.Admit(c, row, ep.Access, holds)
	defer wirelink.End(adm)
	v, ok := wirelink.Admitted(adm)
	p, _ = v.(httpwire.Principal)
	return p, wirelink.SchemeOf(adm), ok
}

// sameBody compares two bodies as JSON values, a List answer's sealed
// cursors left out, and as bytes when either is not JSON.
func sameBody(list bool, a, b []byte) bool {
	va, errA := jsonValue(a, list)
	vb, errB := jsonValue(b, list)
	if errA != nil || errB != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(va, vb)
}

func jsonValue(body []byte, list bool) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if m, ok := v.(map[string]any); ok && list {
		delete(m, "next_cursor")
		delete(m, "prev_cursor")
	}
	return v, nil
}

func clip(b []byte) string {
	const most = 256
	if len(b) > most {
		return fmt.Sprintf("%q…", b[:most])
	}
	return fmt.Sprintf("%q", b)
}
