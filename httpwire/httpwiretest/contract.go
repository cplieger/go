// Package httpwiretest checks an app's httpwire API from its handler tests:
// every answer against the row's declared shapes in the document the API
// runs with, and each owner package's sentinels against its code table.
package httpwiretest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/cond"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

const codeOutcomeUnknown = "outcome_unknown"

// Case is one request Contract serves. A case naming no row, a Stream row,
// or a request the API routes to another row fails.
type Case struct {
	// Request is built by the test, carrying its own principal.
	Request *http.Request
	// Row is a row name of the API's table, mount rows included.
	Row string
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
	pairs []SameShape
}

// WithSameShape serves every case of a read row with Changes and no Personal
// as both principals, and fails the row when the guard gives them two shapes
// or their answers differ as JSON values (a List answer's cursors left out).
// Every such row then needs a case. It may be passed more than once; each
// pair runs over every such case.
func WithSameShape(s SameShape) Option {
	return func(o *options) { o.pairs = append(o.pairs, s) }
}

// Contract serves each case through api and fails t, naming the row, on any
// answer outside the row's shapes in the document api was built with (a
// status, body, media type, envelope, Wire-Version, this request's
// X-Request-Id or Cache-Control, which a refusal sends as no-store; a refusal's request_id may name an earlier request, as a
// replay's does, and a HEAD answer's body is not read), and fails every
// write row, mount rows included, whose union holds outcome_unknown and that
// is not Keyed. docs/testing.md lists each check.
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
	c.unkeyedOutcomes()
	covered := map[string]bool{}
	for _, cs := range cases {
		ep, body, ok := c.admit(cs)
		if !ok {
			continue
		}
		c.serve(ep, withBody(cs.Request, body))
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
}

// sameShapeRow reports whether WithSameShape covers ep.
func sameShapeRow(ep *httpwire.Endpoint) bool {
	return len(ep.Changes) > 0 && !ep.Personal
}

type checker struct {
	t       testing.TB
	api     *httpwire.API
	schema  *httpwire.Schema
	guard   httpwire.Guard
	catalog *httpwire.Catalog
	rows    map[string]*httpwire.Endpoint
	mux     *http.ServeMux
	version string
	prefix  string
	order   []*httpwire.Endpoint
}

func newChecker(t testing.TB, api *httpwire.API) *checker {
	b := wirelink.Inspect(api)
	tb := api.Table()
	c := &checker{t: t, api: api, version: b.Version, catalog: tb.Catalog, rows: map[string]*httpwire.Endpoint{}, mux: http.NewServeMux(), prefix: tb.Prefix}
	c.schema, _ = b.Schema.(*httpwire.Schema)
	c.guard, _ = b.Guard.(httpwire.Guard)
	add := func(ep *httpwire.Endpoint) {
		c.rows[ep.Name] = ep
		c.order = append(c.order, ep)
		c.mux.Handle(pattern(tb.Prefix, ep), http.NotFoundHandler())
	}
	for i := range tb.Endpoints {
		add(&tb.Endpoints[i])
	}
	for _, m := range tb.Mounts {
		for i := range m.Rows {
			add(&m.Rows[i])
		}
	}
	return c
}

// unkeyedOutcomes fails every write row that can answer outcome_unknown
// and is not Keyed.
func (c *checker) unkeyedOutcomes() {
	for _, ep := range c.order {
		if ep.Method != http.MethodGet && ep.Method != http.MethodHead && !ep.Keyed && slices.Contains(ep.Errors, codeOutcomeUnknown) {
			c.t.Errorf("httpwiretest: row %q is a write whose union holds %s, so a resend may run it twice; make the row Keyed", ep.Name, codeOutcomeUnknown)
		}
	}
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
	case ep.Kind == httpwire.Stream:
		c.t.Errorf("httpwiretest: row %q is a Stream row, whose answer Contract cannot read", cs.Row)
		return nil, nil, false
	}
	if !c.reaches(ep, cs.Request) {
		c.t.Errorf("httpwiretest: row %q: the case's %s %s does not reach the row (%s %s)", cs.Row, cs.Request.Method, cs.Request.URL.Path, ep.Method, ep.Path)
		return nil, nil, false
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
	return got == pattern(c.prefix, ep)
}

func pattern(prefix string, ep *httpwire.Endpoint) string { return ep.Method + " " + prefix + ep.Path }

// withBody is a copy of r reading body.
func withBody(r *http.Request, body []byte) *http.Request {
	c := r.Clone(r.Context())
	if r.Body != nil {
		c.Body = io.NopCloser(bytes.NewReader(body))
		c.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	}
	return c
}

// answer is one served answer and the failure reporter naming it.
type answer struct {
	rec  *httptest.ResponseRecorder
	fail func(format string, args ...any)
}

func (c *checker) serve(ep *httpwire.Endpoint, r *http.Request) *httptest.ResponseRecorder {
	r, id := wirelink.RequestID(r)
	rec := httptest.NewRecorder()
	c.api.ServeHTTP(rec, r)
	a := answer{rec: rec, fail: func(format string, args ...any) {
		c.t.Errorf("httpwiretest: row %q, %s %s answered %d: %s", ep.Name, r.Method, r.URL.RequestURI(), rec.Code, fmt.Sprintf(format, args...))
	}}
	c.check(ep, r, id, a)
	return rec
}

func (c *checker) check(ep *httpwire.Endpoint, r *http.Request, id string, a answer) {
	c.headers(id, a)
	st := a.rec.Code
	if c.conditionalAnswer(ep, r, a) {
		return
	}
	statuses := successes(ep)
	resp, declared := statuses[st]
	switch {
	case declared && r.Method != http.MethodHead:
		c.success(ep, st, resp, a)
		if ep.List && st == wirelink.Primary(ep) {
			if p := wirelink.PageProblem(r, a.rec.Body.Bytes()); p != "" {
				a.fail("the page breaks a page rule: %s", p)
			}
		}
	case declared:
	case st >= 200 && st < 300, ep.Kind == httpwire.Redirect && st >= 300 && st < 400:
		a.fail("success status %d is not declared; the row declares %v", st, sortedKeys(statuses))
	case r.Method != http.MethodHead:
		c.refusal(ep, a)
	}
}

// headers checks what every answer carries: this API's Wire-Version, this
// request's X-Request-Id, and a Cache-Control, no-store on a refusal.
func (c *checker) headers(id string, a answer) {
	h := a.rec.Header()
	switch v := h.Get("Wire-Version"); {
	case v == "":
		a.fail("no Wire-Version header")
	case v != c.version:
		a.fail("Wire-Version %q; the API's is %q", v, c.version)
	}
	switch got := h.Get(httpserver.HeaderRequestID); {
	case got == "":
		a.fail("no X-Request-Id header")
	case got != id:
		a.fail("X-Request-Id %q is not this request's id %q", got, id)
	}
	switch cc := h.Get("Cache-Control"); {
	case cc == "":
		a.fail("no Cache-Control header")
	case a.rec.Code >= 400 && cc != "no-store":
		a.fail("a refusal with Cache-Control %q; a refusal is no-store", cc)
	}
}

// conditionalAnswer checks the conditional rule on a 304 or a Conditional
// row's 200, reporting whether the answer was a 304, which nothing else
// declares.
func (c *checker) conditionalAnswer(ep *httpwire.Endpoint, r *http.Request, a answer) bool {
	switch {
	case a.rec.Code == http.StatusNotModified:
		notModified(ep, r, a)
		if ep.Conditional && r.Header.Get(headerIfNoneMatch) != "" {
			c.validator(r, a)
		}
		return true
	case ep.Conditional && a.rec.Code == http.StatusOK:
		c.conditional(ep, r, a)
	}
	return false
}

// notModified checks a 304: only a Conditional row answers one, only to a
// request carrying If-None-Match, and with no body (RFC 9110 section
// 15.4.5).
func notModified(ep *httpwire.Endpoint, r *http.Request, a answer) {
	switch {
	case !ep.Conditional:
		a.fail("a 304 on a row that is not Conditional")
	case r.Header.Get(headerIfNoneMatch) == "":
		a.fail("a 304 to a request with no If-None-Match")
	}
	if n := a.rec.Body.Len(); n > 0 && r.Method != http.MethodHead {
		a.fail("a 304 with a body of %d bytes", n)
	}
}

// validator judges a Conditional row's 304 against the answer to r without
// If-None-Match: r must match its entity-tag, and the 304 sends the ETag,
// Cache-Control, Vary and Expires that 200 sends (RFC 9110 sections 13.1.2
// and 15.4.5).
func (c *checker) validator(r *http.Request, a answer) {
	plain := r.Clone(r.Context())
	plain.Header.Del(headerIfNoneMatch)
	if plain.Body != nil {
		plain.Body = http.NoBody
	}
	current := httptest.NewRecorder()
	c.api.ServeHTTP(current, plain)
	if current.Code != http.StatusOK {
		a.fail("a 304 while the request without If-None-Match answers %d", current.Code)
		return
	}
	if etag := current.Header().Get("ETag"); !cond.IfNoneMatch(r.Header, etag) {
		a.fail("a 304 to If-None-Match %s, which does not match the current ETag %s", strings.Join(r.Header.Values(headerIfNoneMatch), ", "), etag)
	}
	for _, name := range []string{"ETag", "Cache-Control", "Vary", "Expires"} {
		want, got := current.Header().Values(name), a.rec.Header().Values(name)
		switch {
		case len(want) == 0:
		case len(got) == 0:
			a.fail("a 304 with no %s; the 200 sends %s", name, strings.Join(want, ", "))
		case !slices.Equal(got, want):
			a.fail("a 304 with %s %s; the 200 sends %s", name, strings.Join(got, ", "), strings.Join(want, ", "))
		}
	}
}

// conditional checks that a Conditional row's 200 carries an entity-tag and,
// on a request with no If-None-Match, sends it again naming that tag and
// expects a 304.
func (c *checker) conditional(ep *httpwire.Endpoint, r *http.Request, a answer) {
	etag := a.rec.Header().Get("ETag")
	switch {
	case etag == "":
		a.fail("a 200 with no ETag on a Conditional row")
		return
	case !isEntityTag(etag):
		a.fail("ETag %q is not an entity-tag (RFC 9110 section 8.8.3)", etag)
		return
	case r.Header.Get(headerIfNoneMatch) != "":
		return
	}
	again := r.Clone(r.Context())
	again.Header.Set(headerIfNoneMatch, etag)
	if again.Body != nil {
		again.Body = http.NoBody
	}
	if rec := c.serve(ep, again); rec.Code != http.StatusNotModified {
		c.t.Errorf("httpwiretest: row %q, %s %s sent again with If-None-Match %s answered %d, want 304", ep.Name, r.Method, r.URL.RequestURI(), etag, rec.Code)
	}
}

const headerIfNoneMatch = "If-None-Match"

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

// successes are ep's success statuses, each to its Response type (nil for
// none).
func successes(ep *httpwire.Endpoint) map[int]reflect.Type {
	out := map[int]reflect.Type{wirelink.Primary(ep): ep.Response}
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

func (c *checker) success(ep *httpwire.Endpoint, status int, resp reflect.Type, a answer) {
	body := a.rec.Body.Bytes()
	switch {
	case ep.Kind == httpwire.Redirect:
		if a.rec.Header().Get("Location") == "" {
			a.fail("a redirect with no Location")
		}
	case ep.Kind == httpwire.Raw && status == wirelink.Primary(ep):
		mediaIn(a, ep.ContentTypes)
	case ep.Kind == httpwire.Raw || resp == nil:
		if len(body) != 0 {
			a.fail("a body of %d bytes on a status the row declares none for", len(body))
		}
	default:
		if mediaIs(a, mediaJSON, "the row declares") {
			decodes(a, body, resp)
			for _, fe := range c.schema.CheckBody(ep.Name, status, body) {
				a.fail("the body breaks the document at %q: %s (%s)", fe.Path, fe.Message, fe.Code)
			}
		}
	}
}

const mediaJSON = "application/json"

// mediaIn fails an answer whose media type is none of types.
func mediaIn(a answer, types []string) {
	ct := a.rec.Header().Get("Content-Type")
	media, _, err := mime.ParseMediaType(ct)
	if err == nil && slices.ContainsFunc(types, func(t string) bool {
		m, _, _ := mime.ParseMediaType(t)
		return m == media
	}) {
		return
	}
	a.fail("Content-Type %q; the row declares %s", ct, strings.Join(types, ", "))
}

// mediaIs reports whether the answer's media type is want, failing it when
// not.
func mediaIs(a answer, want, whose string) bool {
	ct := a.rec.Header().Get("Content-Type")
	media, _, err := mime.ParseMediaType(ct)
	if err != nil || media != want {
		a.fail("Content-Type %q; %s %s", ct, whose, want)
		return false
	}
	return true
}

// decodes fails a body that does not decode into a new value of rt. A
// member rt lacks is the document's to judge, since an answer is open; the
// schema check refuses data after the value.
func decodes(a answer, body []byte, rt reflect.Type) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(reflect.New(rt).Interface()); err != nil {
		a.fail("the body does not decode into %s: %v", rt, err)
		return
	}
}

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
	for _, fe := range c.schema.CheckBody(ep.Name, a.rec.Code, a.rec.Body.Bytes()) {
		a.fail("the envelope breaks the document at %q: %s (%s)", fe.Path, fe.Message, fe.Code)
	}
}

// sameShape serves r as both principals of p with one request id and fails
// the row when the guard tells their shapes apart or their answers differ.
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
	if c.guard != nil {
		if sa, sb := c.guard.Shape(ra), c.guard.Shape(rb); sa.Principal != sb.Principal || !slices.Equal(sa.Scopes, sb.Scopes) {
			c.t.Errorf("httpwiretest: row %q: the guard gives the two SameShape principals different shapes, %+v and %+v", ep.Name, sa, sb)
			return
		}
	}
	a, b := c.serve(ep, ra), c.serve(ep, rb)
	if a.Code != b.Code || !sameBody(ep.List, a.Body.Bytes(), b.Body.Bytes()) {
		c.t.Errorf("httpwiretest: row %q: the two SameShape principals' answers differ, so the row's reads differ per principal and it must be Personal: %d %s and %d %s",
			ep.Name, a.Code, clip(a.Body.Bytes()), b.Code, clip(b.Body.Bytes()))
	}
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
