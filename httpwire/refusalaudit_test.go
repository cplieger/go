package httpwire_test

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

const (
	// codeNotOwned is a binding's own 403, as jobhttp's job_not_owned is.
	codeNotOwned errcode.Code = "fixture_not_owned"
	// codeSignedOut is a catalog 401, which no row answers.
	codeSignedOut errcode.Code = "fixture_signed_out"
	// codeHeldOff is a hold's 403.
	codeHeldOff errcode.Code = "fixture_held_off"
	// codeCountedOut is a guard's 401 that still counts the request:
	// PreLookup without NoEffect.
	codeCountedOut errcode.Code = "fixture_counted_out"
)

// refusalCall is one Refused call as the auditor saw it.
type refusalCall struct {
	row     string
	code    errcode.Code
	message string
	kind    httpwire.ShapeKind
	method  string
	remote  string
	extra   []string // beyondProjection of the request it was handed
	sent    bool     // the answer's status had gone out when it was called
	ended   bool     // the admission's context had ended when it was called
}

// sentWatch is a recorder that notes when the answer's status goes out.
type sentWatch struct {
	*httptest.ResponseRecorder
	sent bool
}

func (w *sentWatch) WriteHeader(code int) {
	w.sent = true
	w.ResponseRecorder.WriteHeader(code)
}

func (w *sentWatch) Write(p []byte) (int, error) {
	w.sent = true
	return w.ResponseRecorder.Write(p)
}

// auditingGuard is the fixture guard with a RefusalAuditor recording each
// call, a Person that answers person's refusal when set, hook, run inside
// each call when set, and more codes on every row but a Public one.
type auditingGuard struct {
	fixtureGuard
	calls  *[]refusalCall
	rec    *sentWatch
	person *httpwire.Error
	hook   func(*http.Request, *httpwire.Error)
	more   []errcode.Code
}

// Admit ends its context with the call, as a guard that counts does.
func (g auditingGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	ctx, end := context.WithCancel(r.Context())
	return g.fixtureGuard.Admit(r.WithContext(ctx), row, a, holds).OnEnd(end)
}

func (g auditingGuard) Codes(a httpwire.Access) []errcode.Code {
	codes := g.fixtureGuard.Codes(a)
	if a.Class != httpwire.Public {
		codes = append(codes, g.more...)
	}
	return codes
}

func (g auditingGuard) Person(context.Context, string) error {
	if g.person != nil {
		return g.person
	}
	return nil
}

func (g auditingGuard) Refused(r *http.Request, row string, e *httpwire.Error) {
	*g.calls = append(*g.calls, refusalCall{
		row: row, code: e.Code, message: e.Message, kind: httpwire.PrincipalOf(r.Context()).Kind(),
		method: r.Method, remote: r.RemoteAddr, extra: beyondProjection(r), sent: g.rec.sent, ended: r.Context().Err() != nil,
	})
	// The auditor's edits reach neither the answer nor the refusal.
	e.Message = "edited by the auditor"
	for i := range e.Fields {
		if rg := e.Fields[i].Range; rg != nil && rg.Max != nil {
			*rg.Max = 0
		}
	}
	e.Fields = append(e.Fields[:0], errcode.Field{Path: "edited", Code: errcode.FieldMalformed})
	if g.hook != nil {
		g.hook(r, e)
	}
}

// auditCase is the fixture with archive.export under access, its producer
// answering do's outcome, and an auditing guard.
func auditCase(t *testing.T, access httpwire.Access, do func(context.Context) error) (*apiCase, *[]refusalCall, *sentWatch) {
	t.Helper()
	c := newCase(t)
	acceptKey(t, c)
	c.tb.Schemes = append(c.tb.Schemes, headerKey, httpwire.Scheme{Name: "cert", Kind: httpwire.SchemeMutualTLS}, httpwire.Scheme{Name: "enrol", Kind: httpwire.SchemeNone})
	row(c.tb, "job.get").Access.Schemes = []string{"session", "key", "hkey", "cert", "enrol"}
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{
		codeNotOwned:   {Status: http.StatusForbidden, Remediation: "Ask the job's starter.", NoEffect: true},
		codeSignedOut:  {Status: http.StatusUnauthorized, Remediation: "Sign in again."},
		codeHeldOff:    {Status: http.StatusForbidden, Remediation: "Wait for the hold.", NoEffect: true, PreLookup: true},
		codeCountedOut: {Status: http.StatusUnauthorized, Remediation: "Sign in again.", PreLookup: true},
	})
	ep := row(c.tb, "archive.export")
	ep.Access, ep.Codes, ep.PersonActions = access, []errcode.Code{codeNotOwned}, nil
	if access.Class != httpwire.Public {
		ep.PersonActions = []string{"accounts_archive"}
	}
	calls, rec := &[]refusalCall{}, &sentWatch{ResponseRecorder: httptest.NewRecorder()}
	c.opts["guard"] = httpwire.WithGuard(auditingGuard{calls: calls, rec: rec})
	catalog := c.tb.Catalog
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
		if err := do(r.Context()); err != nil {
			if e, ok := errors.AsType[*httpwire.Error](err); ok {
				catalog.WriteError(w, r, e)
				return nil
			}
			return err
		}
		w.Header().Set("Content-Type", "application/zip")
		_, err := w.Write([]byte("PK"))
		return err
	})
	return c, calls, rec
}

func notOwned(context.Context) error {
	return &httpwire.Error{Code: codeNotOwned, Message: "another caller started the job", Fields: []errcode.Field{{Path: "id", Code: errcode.FieldRequired}}}
}

// A binding's own 403 reaches the guard's RefusalAuditor once, just before
// the answer is sent, with the row, a copy of the refusal and a request
// carrying no credential of any scheme kind, no body and no trailer,
// under the admitted principal.
func TestARowsOwnRefusalReachesTheAuditor(t *testing.T) {
	cookie := []string{"Cookie", "sid=s1; theme=dark", "Proxy-Authorization", "Basic cDpw", "Scheme", "session"}
	keyed := func(scheme string) httpwire.Access {
		return httpwire.Access{Class: httpwire.Key, Schemes: []string{scheme}}
	}
	for name, tc := range map[string]struct {
		access httpwire.Access
		body   string
		header []string
		tls    bool
		kind   httpwire.ShapeKind
	}{
		"a session cookie":              {session, `{"secret":1}`, cookie, false, httpwire.ShapeSession},
		"a bearer token":                {keyed("key"), `{"secret":1}`, []string{"Authorization", "Bearer k1", "Cookie", "other_sid=o1", "Scheme", "key"}, false, httpwire.ShapeKey},
		"a header key":                  {keyed("hkey"), `{"secret":1}`, []string{"X-Api-Key", "k2", "Cookie", "other_sid=o1", "Scheme", "hkey", "Kind", "key", "No-Expect", "1"}, false, httpwire.ShapeKey},
		"a client certificate":          {keyed("cert"), `{"secret":1}`, []string{"Authorization", "Basic cDpw", "Scheme", "cert", "Kind", "key", "No-Expect", "1"}, true, httpwire.ShapeKey},
		"a token in the body":           {keyed("enrol"), `{"token":"t1"}`, []string{"Scheme", "enrol", "Kind", "key", "No-Expect", "1"}, false, httpwire.ShapeKey},
		"no credential on a Public row": {public, `{"secret":1}`, cookie, false, httpwire.ShapeAnonymous},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, tc.access, notOwned)
			// An upload row, so the handler's own request carries the body.
			row(c.tb, "archive.export").RequestTypes = []string{"application/zip"}
			r := parsedBefore(request(http.MethodPost, "/api/archive/export", tc.body, append([]string{"Content-Type", "application/zip"}, tc.header...)...))
			r.Trailer = http.Header{"Checksum": nil}
			if tc.tls {
				r = withClientCertificate(r)
			}
			c.mustBuild(t).ServeHTTP(rec, r)
			env := envelopeOf(t, rec.ResponseRecorder)
			want := []refusalCall{{row: "archive.export", code: codeNotOwned, message: "another caller started the job", kind: tc.kind}}
			if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
				t.Fatalf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, want)
			}
			if env.Message != "another caller started the job" || len(env.Fields) != 1 || env.Fields[0].Path != "id" {
				t.Errorf("the answer %+v carries the auditor's edits", env)
			}
		})
	}
}

// The auditor's request is built from the method, the client's address
// and the handler's context only: a request carrying a credential in
// every other part, its path and its escaped spelling, its query,
// userinfo, host, any header, its TLS state, a parsed form, a trailer and
// a client redirect's response, hands it none of them.
func TestTheAuditorReadsOnlyTheProjectedRequest(t *testing.T) {
	c, calls, rec := auditCase(t, session, notOwned)
	row(c.tb, "job.get").Codes = []errcode.Code{codeNotOwned}
	c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{}, &httpwire.Error{Code: codeNotOwned}
	})
	r := request(http.MethodGet, "http://u:pw@ticket.example/api/jobs/t1%2Dsecret?token=t2", "",
		"Cookie", "sid=s1", "Referer", "https://ticket.example/enrol?token=t3", "X-Enrolment-Key", "k9")
	r.MultipartForm = &multipart.Form{Value: map[string][]string{"token": {"t4"}}}
	r.Trailer = http.Header{"Checksum": {"t5"}}
	r.Response = &http.Response{Header: http.Header{"Set-Cookie": {"sid=t6"}}}
	r = withClientCertificate(r)
	r.TLS.ServerName = "ticket.example"
	r.RemoteAddr, r.Close, r.TransferEncoding = "198.51.100.7:4321", true, []string{"chunked"}
	c.mustBuild(t).ServeHTTP(rec, r)
	want := []refusalCall{{row: "job.get", code: codeNotOwned, kind: httpwire.ShapeSession, method: http.MethodGet, remote: "198.51.100.7:4321"}}
	if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
		t.Fatalf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, want)
	}
}

func TestOnlyTheGuardsUndecidedRefusalsReachTheAuditor(t *testing.T) {
	mixed := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
	requirePerson := func(ctx context.Context) error { return httpwire.RequirePerson(ctx, "accounts_archive") }
	rewritten := func(rewrite func(*httpwire.Error) error) func(context.Context) error {
		return func(ctx context.Context) error {
			e, ok := errors.AsType[*httpwire.Error](requirePerson(ctx))
			if !ok {
				return errors.New("Person passed")
			}
			return rewrite(e)
		}
	}
	recode := rewritten(func(e *httpwire.Error) error {
		e.Code, e.Message = codeNotOwned, "recoded by the handler"
		return e
	})
	copied := rewritten(func(e *httpwire.Error) error { return new(*e) })
	stepUp := func() *httpwire.Error {
		return &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"}
	}
	for name, tc := range map[string]struct {
		do     func(context.Context) error
		person *httpwire.Error
		header []string
		status int
		code   errcode.Code
		want   []refusalCall
	}{
		"Admit's 401": {do: notOwned, header: []string{"Refuse", "1"}, status: http.StatusUnauthorized},
		"Admit's 403": {do: notOwned, header: []string{"Without-Scope", "1", "Scheme", "key"}, status: http.StatusForbidden},
		"Person's refusal": {
			do: requirePerson, person: &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"},
			status: http.StatusForbidden,
		},
		"Person's refusal of the binding's code": {
			do: requirePerson, person: &httpwire.Error{Code: codeNotOwned, Message: "the guard's"},
			status: http.StatusForbidden,
		},
		"a binding's own refusal after Person's of the same code": {
			do: func(ctx context.Context) error {
				if err := httpwire.RequirePerson(ctx, "accounts_archive"); err == nil {
					return errors.New("Person passed")
				}
				return &httpwire.Error{Code: codeNotOwned, Message: "the binding's own"}
			},
			person: &httpwire.Error{Code: codeNotOwned, Message: "the guard's"},
			status: http.StatusForbidden,
			want:   []refusalCall{{row: "archive.export", code: codeNotOwned, message: "the binding's own", kind: httpwire.ShapeSession}},
		},
		"person_required for a key": {
			do: requirePerson, header: []string{"Scheme", "key"}, status: http.StatusForbidden,
			want: []refusalCall{{row: "archive.export", code: httpwire.CodePersonRequired, kind: httpwire.ShapeKey}},
		},
		"Person's refusal its handler recodes": {
			do: recode, person: stepUp(), status: http.StatusForbidden, code: "auth_recent_auth_required",
		},
		"person_required for a key its handler recodes": {
			do: recode, header: []string{"Scheme", "key"}, status: http.StatusForbidden, code: httpwire.CodePersonRequired,
			want: []refusalCall{{row: "archive.export", code: httpwire.CodePersonRequired, message: "this action needs a signed-in session", kind: httpwire.ShapeKey}},
		},
		"a copy of Person's refusal": {do: copied, person: stepUp(), status: http.StatusInternalServerError},
		"a copy of person_required for a key": {
			do: copied, header: []string{"Scheme", "key"}, status: http.StatusInternalServerError,
		},
		"a binding's 401, which only the guard answers": {
			do:     func(context.Context) error { return &httpwire.Error{Code: codeSignedOut, Message: "the session ended"} },
			status: http.StatusInternalServerError,
		},
		"Person's 401, which carries no challenge": {
			do: requirePerson, person: &httpwire.Error{Code: "auth_required", Message: "sign in again"},
			status: http.StatusInternalServerError,
		},
		"a 404": {
			do:     func(context.Context) error { return &httpwire.Error{Code: "job_missing"} },
			status: http.StatusNotFound,
		},
		"an error of no code": {
			do:     func(context.Context) error { return errors.New("the export failed") },
			status: http.StatusInternalServerError,
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, mixed, tc.do)
			if s := mixed; tc.person != nil {
				s.RecentAuth = httpwire.RecentStepUp
				row(c.tb, "archive.export").Access = s
			}
			row(c.tb, "archive.export").Codes = []errcode.Code{codeNotOwned, "job_missing"}
			c.opts["guard"] = httpwire.WithGuard(auditingGuard{calls: calls, rec: rec, person: tc.person})
			c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", tc.header...))
			if rec.Code != tc.status || !slices.EqualFunc(*calls, tc.want, equalCall) || tc.code != "" && envelopeOf(t, rec.ResponseRecorder).Code != tc.code {
				t.Errorf("answered %d %s; Refused saw %+v, want %d %q and %+v", rec.Code, rec.Body, *calls, tc.status, tc.code, tc.want)
			}
		})
	}
}

// A bound row's refusal, as jobhttp's job_not_owned is answered, reaches
// the auditor; a code outside the row's union, which the binder answers
// internal_error, does not.
func TestABoundRowsRefusalReachesTheAuditor(t *testing.T) {
	for name, tc := range map[string]struct {
		code   errcode.Code
		status int
		want   []refusalCall
	}{
		"a code of the row":                 {codeNotOwned, http.StatusForbidden, []refusalCall{{row: "job.get", code: codeNotOwned, kind: httpwire.ShapeSession}}},
		"a code outside its union":          {"auth_recent_auth_required", http.StatusInternalServerError, nil},
		"a code of a row read with a query": {codeNotOwned, http.StatusForbidden, []refusalCall{{row: "jobs.list", code: codeNotOwned, kind: httpwire.ShapeSession}}},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			row(c.tb, "job.get").Codes = []errcode.Code{codeNotOwned}
			row(c.tb, "jobs.list").Codes = []errcode.Code{codeNotOwned}
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
				return job{}, &httpwire.Error{Code: tc.code}
			})
			c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
				return httpwire.List[job]{}, &httpwire.Error{Code: tc.code}
			})
			target := "/api/jobs/one"
			if tc.want != nil && tc.want[0].row == "jobs.list" {
				target = "/api/jobs?state=t1-secret"
			}
			c.mustBuild(t).ServeHTTP(rec, request(http.MethodGet, target, "", "Cookie", "sid=s1"))
			if rec.Code != tc.status || !slices.EqualFunc(*calls, tc.want, equalCall) {
				t.Errorf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, tc.want)
			}
		})
	}
}

// The auditor is handed the refusal the writer sends, however the
// producer reaches the catalog, and nothing for a refusal the writer
// replaces before it is sent: a Redirect row's answer is held whole until
// its producer returns, so a failure replaces it.
func TestTheAuditorIsHandedTheRefusalTheWriterSends(t *testing.T) {
	refusal := func() *httpwire.Error { return &httpwire.Error{Code: codeNotOwned, Message: "not yours"} }
	sent := []refusalCall{{row: "archive.export", code: codeNotOwned, message: "not yours", kind: httpwire.ShapeSession}}
	for name, tc := range map[string]struct {
		produce func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error
		row     string
		body    string // a part the answer's body holds, when set
		status  int
		want    []refusalCall
	}{
		"WriteError with no request": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, _ *http.Request) error {
				c.WriteError(w, nil, refusal())
				return nil
			},
			row: "archive.export", status: http.StatusForbidden, want: sent,
		},
		"a writer behind an opaque wrapper": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(opaqueWriter{w: w}, r, refusal())
				return nil
			},
			row: "archive.export", status: http.StatusForbidden, want: sent,
		},
		"a held refusal sent": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(w, r, refusal())
				return nil
			},
			row: "auth.sso", status: http.StatusForbidden,
			want: []refusalCall{{row: "auth.sso", code: codeNotOwned, message: "not yours", kind: httpwire.ShapeAnonymous}},
		},
		"a held refusal the producer's failure replaces": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(w, r, refusal())
				return errors.New("the sign-in failed after its answer")
			},
			row: "auth.sso", status: http.StatusInternalServerError,
		},
		"a 403 whose detail cannot be written": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(w, r, &httpwire.Error{Code: codeNotOwned, Message: "not yours", Detail: job{ID: "a"}})
				return nil
			},
			row: "archive.export", body: `"code":"internal_error"`, status: http.StatusInternalServerError,
		},
		"a 403 whose field cannot be written": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(w, r, &httpwire.Error{Code: codeNotOwned, Message: "not yours", Fields: []errcode.Field{{Path: "id", Code: "no_such_code"}}})
				return nil
			},
			row: "archive.export", body: `"code":"internal_error"`, status: http.StatusInternalServerError,
		},
		"a refusal an inner http.TimeoutHandler forwards in time": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				inner(func(w http.ResponseWriter, r *http.Request) { c.WriteError(w, r, refusal()) }).ServeHTTP(w, r)
				return nil
			},
			row: "archive.export", status: http.StatusForbidden, want: sent,
		},
		"a refusal over a value the handler set in the mark's field": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Httpwire-Refusal", "echoed")
				c.WriteError(w, r, refusal())
				return nil
			},
			row: "archive.export", status: http.StatusForbidden, want: sent,
		},
		"a success carrying two values the handler set in the mark's field": {
			produce: func(_ *httpwire.Catalog, w http.ResponseWriter, _ *http.Request) error {
				w.Header()["Httpwire-Refusal"] = []string{"a", "b"}
				w.Header().Set("Content-Type", "application/zip")
				_, err := w.Write([]byte("PK"))
				return err
			},
			row: "archive.export", status: http.StatusOK,
		},
		"a held refusal a wrapper forwards, its header copied at the status and again with the body": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(copyingWriter{w: w, h: http.Header{}}, r, refusal())
				return nil
			},
			row: "auth.sso", body: `"code":"fixture_not_owned"`, status: http.StatusForbidden,
			want: []refusalCall{{row: "auth.sso", code: codeNotOwned, message: "not yours", kind: httpwire.ShapeAnonymous}},
		},
		"a success after a discarded refusal, carrying its token spelled another way": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(discardWriter{http.Header{}}, r, &httpwire.Error{Code: codeNotOwned, Message: "discarded"})
				w.Header().Set("Httpwire-Refusal", "01")
				w.Header().Set("Content-Type", "application/zip")
				_, err := w.Write([]byte("PK"))
				return err
			},
			row: "archive.export", body: "PK", status: http.StatusOK,
		},
		"a success carrying the tokens of two refusals a wrapper merged": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				a, b := http.Header{}, http.Header{}
				c.WriteError(discardWriter{a}, r, &httpwire.Error{Code: codeNotOwned, Message: "discarded"})
				c.WriteError(discardWriter{b}, r, refusal())
				w.Header()["Httpwire-Refusal"] = append(a["Httpwire-Refusal"], b["Httpwire-Refusal"]...)
				w.Header().Set("Content-Type", "application/zip")
				_, err := w.Write([]byte("PK"))
				return err
			},
			row: "archive.export", body: `"code":"internal_error"`, status: http.StatusInternalServerError,
		},
		"a refusal a wrapper forwards under lowercase keys": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(lowerWriter{w: w, h: http.Header{}}, r, refusal())
				return nil
			},
			row: "archive.export", status: http.StatusForbidden, want: sent,
		},
		"a held refusal, then one a wrapper discards": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				c.WriteError(w, r, refusal())
				c.WriteError(discardWriter{http.Header{}}, r, &httpwire.Error{Code: codeNotOwned, Message: "discarded"})
				return nil
			},
			row: "auth.sso", status: http.StatusForbidden,
			want: []refusalCall{{row: "auth.sso", code: codeNotOwned, message: "not yours", kind: httpwire.ShapeAnonymous}},
		},
		"a success, then a refusal, inside an inner http.TimeoutHandler": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				inner(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/zip")
					_, _ = w.Write([]byte("PK"))
					c.WriteError(w, r, refusal())
				}).ServeHTTP(w, r)
				return nil
			},
			row: "archive.export", status: http.StatusInternalServerError,
		},
		"two refusals of one status inside an inner http.TimeoutHandler": {
			produce: func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
				inner(func(w http.ResponseWriter, r *http.Request) {
					c.WriteError(w, r, refusal())
					c.WriteError(w, r, refusal())
				}).ServeHTTP(w, r)
				return nil
			},
			row: "archive.export", status: http.StatusInternalServerError,
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			row(c.tb, "auth.sso").Codes = []errcode.Code{codeNotOwned}
			catalog := c.tb.Catalog
			c.binds[tc.row] = httpwire.BindProducer(tc.row, func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
				return tc.produce(catalog, w, r)
			})
			r := request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1")
			if tc.row == "auth.sso" {
				r = request(http.MethodGet, "/api/sso", "")
			}
			c.mustBuild(t).ServeHTTP(rec, r)
			if rec.Code != tc.status || !slices.EqualFunc(*calls, tc.want, equalCall) || !strings.Contains(rec.Body.String(), tc.body) {
				t.Errorf("answered %d %s; Refused saw %+v, want %d holding %q, %+v", rec.Code, rec.Body, *calls, tc.status, tc.body, tc.want)
			}
			if got := rec.Result().Header["Httpwire-Refusal"]; got != nil {
				t.Errorf("the answer carries the refusal's mark %q", got)
			}
		})
	}
}

// A 401 written through the catalog after admission answers
// internal_error, logged, whoever writes it: a handler returning one from
// its row's union, a producer writing one its row does not list, or the
// guard's PersonGuard, before the handler runs internal_not_run unless its
// code may have acted; a Keyed run settles its handler's as any answer it
// cannot keep. None goes out or reaches an auditor: only Admit answers a
// 401, with its challenge.
func TestOnlyTheGuardAnswersA401(t *testing.T) {
	for name, tc := range map[string]struct {
		row    string
		bind   func(c *apiCase) httpwire.Binding
		req    func(c *apiCase, api http.Handler) *http.Request
		person *httpwire.Error
		status int
		code   errcode.Code
		log    string
	}{
		"a PersonOnly row's PersonGuard 401": {
			row:    "settings.save",
			person: &httpwire.Error{Code: "auth_required", Message: "sign in again"},
			req: func(*apiCase, http.Handler) *http.Request {
				return request(http.MethodPut, "/api/settings", `{"name":"x"}`, "Cookie", "sid=s1", "If-Match", fixtureIfMatch)
			},
			status: http.StatusInternalServerError, code: "internal_not_run", log: "httpwire.refusal.unauthorized_late",
		},
		"a PersonOnly row's PersonGuard 401 that may have acted": {
			row:    "settings.save",
			person: &httpwire.Error{Code: codeCountedOut, Message: "sign in again"},
			req: func(*apiCase, http.Handler) *http.Request {
				return request(http.MethodPut, "/api/settings", `{"name":"x"}`, "Cookie", "sid=s1", "If-Match", fixtureIfMatch)
			},
			status: http.StatusInternalServerError, code: "internal_error", log: "httpwire.refusal.unauthorized_late",
		},
		"a GET row returning the guard's 401": {
			row: "job.get",
			bind: func(*apiCase) httpwire.Binding {
				return httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
					return job{}, &httpwire.Error{Code: "auth_required", Message: "sign in"}
				})
			},
			req: func(*apiCase, http.Handler) *http.Request {
				return request(http.MethodGet, "/api/jobs/one", "", "Cookie", "sid=s1")
			},
			status: http.StatusInternalServerError, code: "internal_error", log: "httpwire.refusal.unauthorized_late",
		},
		"a Keyed row returning the guard's 401": {
			row: "jobs.start",
			bind: func(*apiCase) httpwire.Binding {
				return httpwire.Bind("jobs.start", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (job, error) {
					return job{}, &httpwire.Error{Code: "auth_required", Message: "sign in"}
				})
			},
			req:    func(_ *apiCase, api http.Handler) *http.Request { return startJob(api, "f") },
			status: http.StatusBadGateway, code: "outcome_unknown", log: "httpwire.refusal.unauthorized_late",
		},
		"a producer writing a catalog 401 its row does not list": {
			row: "archive.export",
			bind: func(c *apiCase) httpwire.Binding {
				catalog := c.tb.Catalog
				return httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
					catalog.WriteError(w, r, &httpwire.Error{Code: codeSignedOut, Message: "the session ended"})
					return nil
				})
			},
			req: func(*apiCase, http.Handler) *http.Request {
				return request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1")
			},
			status: http.StatusInternalServerError, code: "internal_error", log: "httpwire.refusal.unauthorized_late",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			if tc.bind != nil {
				c.binds[tc.row] = tc.bind(c)
			}
			if tc.person != nil {
				c.opts["guard"] = httpwire.WithGuard(auditingGuard{calls: calls, rec: rec, person: tc.person, more: []errcode.Code{codeCountedOut}})
			}
			api := c.mustBuild(t)
			api.ServeHTTP(rec, tc.req(c, api))
			env := envelopeOf(t, rec.ResponseRecorder)
			if rec.Code != tc.status || env.Code != tc.code || len(*calls) != 0 || rec.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("answered %d %s, challenge %q; Refused saw %+v, want %d %s and no call", rec.Code, rec.Body, rec.Header().Get("WWW-Authenticate"), *calls, tc.status, tc.code)
			}
			if id := rec.Header().Get("X-Request-Id"); id == "" || env.RequestID != id {
				t.Errorf("the refusal in its place holds the request id %q, want the header's %q", env.RequestID, id)
			}
			if !sink.has("ERROR", tc.log) {
				t.Errorf("logged %q, want a line holding %q", sink.all(), tc.log)
			}
		})
	}
}

// A producer that writes a 401, 403 or 429 itself, past the catalog, meets
// the rules of a refusal written through it: a 401 answers internal_error,
// a 403 reaches the auditor, with no code since it has none, and a 429 goes
// out as written, logged when it says no time to come back.
func TestAStatusAProducerWritesItselfMeetsTheRulesOfARefusal(t *testing.T) {
	writes := func(code int, header ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			for i := 0; i < len(header); i += 2 {
				w.Header().Set(header[i], header[i+1])
			}
			w.WriteHeader(code)
			_, _ = w.Write([]byte("by hand"))
		}
	}
	const unchallenged, noWait = "httpwire.refusal.unauthorized_late", "httpwire.producer.retry_after_missing"
	for name, tc := range map[string]struct {
		row     string
		produce http.HandlerFunc
		status  int
		body    string
		log     string // part of the one ERROR line, "" for none
		want    []refusalCall
	}{
		"a 401 on a Raw row": {
			"archive.export", writes(http.StatusUnauthorized, "WWW-Authenticate", "Basic"), http.StatusInternalServerError, `"code":"internal_error"`, unchallenged, nil,
		},
		"a 401 on a Stream row": {
			"live.stream", writes(http.StatusUnauthorized), http.StatusInternalServerError, `"code":"internal_error"`, unchallenged, nil,
		},
		"a 403 on a Raw row": {
			"archive.export", writes(http.StatusForbidden), http.StatusForbidden, "by hand", "", []refusalCall{{row: "archive.export", kind: httpwire.ShapeSession}},
		},
		"a 403 on a Stream row": {
			"live.stream", writes(http.StatusForbidden), http.StatusForbidden, "by hand", "", []refusalCall{{row: "live.stream", kind: httpwire.ShapeSession}},
		},
		"a 429 that says no time": {"archive.export", writes(http.StatusTooManyRequests), http.StatusTooManyRequests, "by hand", noWait, nil},
		"a 429 that says one":     {"archive.export", writes(http.StatusTooManyRequests, "Retry-After", "7"), http.StatusTooManyRequests, "by hand", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			r := request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1")
			if tc.row == "live.stream" {
				c.binds[tc.row] = httpwire.BindStream(tc.row, tc.produce)
				r = request(http.MethodGet, "/api/stream", "", "Cookie", "sid=s1")
			} else {
				c.binds[tc.row] = bindHandler(tc.row, tc.produce)
			}
			c.mustBuild(t).ServeHTTP(rec, r)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.body) || rec.Header().Get("WWW-Authenticate") != "" || !slices.EqualFunc(*calls, tc.want, equalCall) {
				t.Errorf("answered %d %q with %q; Refused saw %+v, want %d holding %q, no challenge and %+v", rec.Code, rec.Body, rec.Header(), *calls, tc.status, tc.body, tc.want)
			}
			if sink.has("ERROR") != (tc.log != "") || tc.log != "" && !sink.has("ERROR", tc.log, "row="+tc.row) {
				t.Errorf("logged %q, want an ERROR line holding %q (none for \"\")", sink.all(), tc.log)
			}
		})
	}
}

// A guardless API admits its Public rows as Anonymous, so a 401 its
// producer writes through the catalog is refused too.
func TestAGuardlessAPIRefusesA401(t *testing.T) {
	c := newCase(t)
	delete(c.opts, "guard")
	delete(c.opts, "floor")
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{codeSignedOut: {Status: http.StatusUnauthorized, Remediation: "Sign in again."}})
	c.tb.Endpoints = []httpwire.Endpoint{*row(c.tb, "auth.sso")}
	c.tb.ClientVersion = false
	c.tb.Schemes, c.tb.Lists = nil, httpwire.Access{}
	catalog := c.tb.Catalog
	c.binds = map[string]httpwire.Binding{"auth.sso": httpwire.BindProducer("auth.sso", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
		catalog.WriteError(w, r, &httpwire.Error{Code: codeSignedOut, Message: "the session ended"})
		return nil
	})}
	c.opts["schema"] = httpwire.WithSchema(publicDoc(t))
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	rec := httptest.NewRecorder()
	c.mustBuild(t).ServeHTTP(rec, request(http.MethodGet, "/api/sso", ""))
	if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || !sink.has("ERROR", "httpwire.refusal.unauthorized_late") {
		t.Errorf("answered %d %s, logged %q; want internal_error and the 401 named", rec.Code, rec.Body, sink.all())
	}
}

// inner is h behind an http.TimeoutHandler whose deadline it meets.
func inner(h http.HandlerFunc) http.Handler { return http.TimeoutHandler(h, time.Minute, "timed out") }

// A HEAD's refusal reaches the auditor as the GET's does, and its mark stays
// inside: a HEAD answer has its header alone to carry it out.
func TestAHeadsRefusalReachesTheAuditor(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			row(c.tb, "job.get").Codes = []errcode.Code{codeNotOwned}
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
				return job{}, &httpwire.Error{Code: codeNotOwned, Message: "not yours"}
			})
			c.mustBuild(t).ServeHTTP(rec, request(method, "/api/jobs/one", "", "Cookie", "sid=s1"))
			want := []refusalCall{{row: "job.get", code: codeNotOwned, message: "not yours", kind: httpwire.ShapeSession}}
			if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
				t.Errorf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, want)
			}
			if got := rec.Result().Header["Httpwire-Refusal"]; got != nil {
				t.Errorf("the answer carries the refusal's mark %q", got)
			}
		})
	}
}

// A refusal that a handler wrote just before http.TimeoutHandler gave up on
// it was never sent, so the auditor hears nothing of it.
func TestARefusalATimeoutOvertakesReachesNoAuditor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, calls, rec := auditCase(t, session, notOwned)
		catalog := c.tb.Catalog
		late := func(w http.ResponseWriter, r *http.Request) {
			catalog.WriteError(w, r, &httpwire.Error{Code: codeNotOwned, Message: "not yours"})
			<-r.Context().Done()
		}
		c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
			inner(late).ServeHTTP(w, r)
			return nil
		})
		c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
		if rec.Code < http.StatusInternalServerError || len(*calls) != 0 || strings.Contains(rec.Body.String(), string(codeNotOwned)) {
			t.Errorf("answered %d %s; Refused saw %+v, want the timeout's failure and no call", rec.Code, rec.Body, *calls)
		}
		if got := rec.Result().Header["Httpwire-Refusal"]; got != nil {
			t.Errorf("the answer carries the refusal's mark %q", got)
		}
	})
}

// A hold's refusal reaches the auditor. An auditor that panics is logged
// by the panic's type only, and the refusal still goes out: the hold runs
// before the row's own recovery.
func TestAHoldsRefusalReachesTheAuditor(t *testing.T) {
	for name, panics := range map[string]bool{"an auditor that records": false, "an auditor that panics": true} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			row(c.tb, "events.wait").Codes = []errcode.Code{codeHeldOff}
			c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) {
				return nil, &httpwire.Error{Code: codeHeldOff, Message: "held off"}
			})
			g := auditingGuard{calls: calls, rec: rec}
			if panics {
				g.hook = func(*http.Request, *httpwire.Error) { panic("secret-in-panic") }
			}
			c.opts["guard"] = httpwire.WithGuard(g)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			c.mustBuild(t).ServeHTTP(rec, request(http.MethodGet, "/api/events/wait", "", "Cookie", "sid=s1"))
			want := []refusalCall{{row: "events.wait", code: codeHeldOff, message: "held off", kind: httpwire.ShapeSession}}
			if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
				t.Fatalf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, want)
			}
			logged := strings.Join(sink.all(), "\n")
			if panicked := sink.has("ERROR", "httpwire.auditor.panicked", "row=events.wait"); panicked != panics || strings.Contains(logged, "secret-in-panic") {
				t.Errorf("panics %v; logged %q", panics, logged)
			}
		})
	}
}

// keyedAudit is auditCase with jobs.start's handler answering run.
func keyedAudit(t *testing.T, run func(ctx context.Context, store committer) error) (*apiCase, *[]refusalCall, *sentWatch) {
	t.Helper()
	c, calls, rec := auditCase(t, session, notOwned)
	row(c.tb, "jobs.start").Codes = []errcode.Code{"job_running", codeNotOwned}
	c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(ctx context.Context, _ httpwire.Call[noP, noQ, startRequest, noH]) (job, error) {
		return job{}, run(ctx, c.store)
	})
	return c, calls, rec
}

// startJob is a jobs.start request with key, naming api's Wire-Version.
func startJob(api http.Handler, key string) *http.Request {
	read := httptest.NewRecorder()
	api.ServeHTTP(read, request(http.MethodGet, "/api/jobs", ""))
	return request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Idempotency-Key", testKey(key), "Wire-Version", read.Header().Get("Wire-Version"))
}

// A Keyed run hands the auditor the refusal it sends, once: the one
// settlement picks, never one KeepAnswer prepared that the run did not
// send, nothing when the run cannot settle, and nothing on a replay.
func TestAKeyedRunHandsTheRefusalItSends(t *testing.T) {
	first := &httpwire.Error{Code: codeNotOwned, Message: "first"}
	second := &httpwire.Error{Code: codeNotOwned, Message: "second"}
	t.Run("a refusal KeepAnswer prepared, then another returned", func(t *testing.T) {
		c, calls, rec := keyedAudit(t, func(ctx context.Context, _ committer) error {
			_, _, _ = httpwire.KeepAnswer(ctx, nil, first)
			return second
		})
		api := c.mustBuild(t)
		api.ServeHTTP(rec, startJob(api, "a"))
		want := []refusalCall{{row: "jobs.start", code: codeNotOwned, message: "second", kind: httpwire.ShapeSession}}
		if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
			t.Errorf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, want)
		}
	})
	t.Run("a refusal committed, then another returned", func(t *testing.T) {
		c, calls, rec := keyedAudit(t, func(ctx context.Context, store committer) error {
			_ = keepRefusal(ctx, store, first)
			return second
		})
		api := c.mustBuild(t)
		api.ServeHTTP(rec, startJob(api, "e"))
		want := []refusalCall{{row: "jobs.start", code: codeNotOwned, message: "first", kind: httpwire.ShapeSession}}
		if rec.Code != http.StatusForbidden || envelopeOf(t, rec.ResponseRecorder).Message != "first" || !slices.EqualFunc(*calls, want, equalCall) {
			t.Errorf("answered %d %s; Refused saw %+v, want the committed refusal %+v", rec.Code, rec.Body, *calls, want)
		}
	})
	t.Run("a refusal committed, then one returned that reads the same", func(t *testing.T) {
		// The writer sends the byte that is no UTF-8 as U+FFFD.
		c, calls, rec := keyedAudit(t, func(ctx context.Context, store committer) error {
			_ = keepRefusal(ctx, store, &httpwire.Error{Code: codeNotOwned, Message: "kept \xff"})
			return &httpwire.Error{Code: codeNotOwned, Message: "kept \uFFFD"}
		})
		api := c.mustBuild(t)
		api.ServeHTTP(rec, startJob(api, "g"))
		want := []refusalCall{{row: "jobs.start", code: codeNotOwned, message: "kept \xff", kind: httpwire.ShapeSession}}
		if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
			t.Errorf("answered %d %s; Refused saw %+v, want the committed refusal %+v", rec.Code, rec.Body, *calls, want)
		}
	})
	t.Run("a refusal rolled back, then one returned that reads the same", func(t *testing.T) {
		c, calls, rec := keyedAudit(t, func(ctx context.Context, _ committer) error {
			_, _, _ = httpwire.KeepAnswer(ctx, nil, &httpwire.Error{Code: codeNotOwned, Message: "kept \xff"})
			return &httpwire.Error{Code: codeNotOwned, Message: "kept \uFFFD"}
		})
		api := c.mustBuild(t)
		api.ServeHTTP(rec, startJob(api, "h"))
		want := []refusalCall{{row: "jobs.start", code: codeNotOwned, message: "kept \uFFFD", kind: httpwire.ShapeSession}}
		if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
			t.Errorf("answered %d %s; Refused saw %+v, want the returned refusal, which was kept, %+v", rec.Code, rec.Body, *calls, want)
		}
	})
	t.Run("a kept refusal and its replay", func(t *testing.T) {
		c, calls, _ := keyedAudit(t, func(ctx context.Context, store committer) error { return keepRefusal(ctx, store, first) })
		api := c.mustBuild(t)
		for range 2 {
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, startJob(api, "b"))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("answered %d %s, want the kept 403", rec.Code, rec.Body)
			}
		}
		want := []refusalCall{{row: "jobs.start", code: codeNotOwned, message: "first", kind: httpwire.ShapeSession}}
		if !slices.EqualFunc(*calls, want, func(got, want refusalCall) bool { return got.code == want.code && got.message == want.message }) {
			t.Errorf("Refused saw %+v, want the first run's refusal once", *calls)
		}
	})
	t.Run("a refusal whose run cannot settle", func(t *testing.T) {
		c, calls, rec := keyedAudit(t, func(context.Context, committer) error { return first })
		c.opts["idempotency"] = httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}})
		api := c.mustBuild(t)
		api.ServeHTTP(rec, startJob(api, "c"))
		if rec.Code == http.StatusForbidden || len(*calls) != 0 {
			t.Errorf("answered %d %s; Refused saw %+v, want no call", rec.Code, rec.Body, *calls)
		}
	})
	t.Run("an auditor calling KeepAnswer", func(t *testing.T) {
		c, calls, rec := keyedAudit(t, func(context.Context, committer) error { return first })
		var keptByAuditor, returned, keyed bool
		c.opts["guard"] = httpwire.WithGuard(auditingGuard{calls: calls, rec: rec, hook: func(r *http.Request, e *httpwire.Error) {
			_, keyed = httpwire.Idempotency(r.Context())
			_, keptByAuditor, _ = httpwire.KeepAnswer(r.Context(), nil, e)
			returned = true
		}})
		api := c.mustBuild(t)
		api.ServeHTTP(rec, startJob(api, "d"))
		if rec.Code != http.StatusForbidden || len(*calls) != 1 || !returned || keptByAuditor || keyed {
			t.Errorf("answered %d %s; Refused saw %+v; KeepAnswer returned %v and kept %v, Idempotency ok %v, want true, false, false", rec.Code, rec.Body, *calls, returned, keptByAuditor, keyed)
		}
	})
}

// The auditor's edits to its copy, a field's range bound included, reach
// neither the answer nor the producer's refusal.
func TestTheAuditorsCopyIsItsOwn(t *testing.T) {
	lo, hi := int64(1), int64(9)
	orig := &httpwire.Error{Code: codeNotOwned, Message: "not yours", Fields: []errcode.Field{{Path: "size", Code: errcode.FieldRange, Range: &errcode.Range{Min: &lo, Max: &hi, Of: errcode.RangeValue}}}}
	c, calls, rec := auditCase(t, session, func(context.Context) error { return orig })
	c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
	env := envelopeOf(t, rec.ResponseRecorder)
	switch {
	case len(*calls) != 1:
		t.Fatalf("Refused saw %+v, want one call", *calls)
	case orig.Message != "not yours" || len(orig.Fields) != 1 || orig.Fields[0].Path != "size" || hi != 9 || *orig.Fields[0].Range.Max != 9:
		t.Errorf("the auditor's edits reached the producer's refusal: %+v (max %d)", orig, hi)
	case env.Message != "not yours" || len(env.Fields) != 1 || env.Fields[0].Range == nil || *env.Fields[0].Range.Max != 9:
		t.Errorf("the auditor's edits reached the answer: %+v", env)
	}
}

// equalCall compares a call with the one wanted: its row, code, principal
// and, when wanted, message, method and socket peer (httptest's by
// default), on a request holding nothing beyond the projection, before the
// answer's status went out.
func equalCall(got, want refusalCall) bool {
	return got.row == want.row && got.code == want.code && got.kind == want.kind &&
		(want.message == "" || got.message == want.message) && (got.method == want.method || want.method == "" && got.method != "") &&
		got.remote == cmp.Or(want.remote, "192.0.2.1:1234") && len(got.extra) == 0 && !got.sent && !got.ended
}

// beyondProjection names each part of r the auditor's request must not
// have: anything but its method, its client address and its context.
func beyondProjection(r *http.Request) []string {
	var extra []string
	for name, set := range map[string]bool{
		"URL":        r.URL == nil || *r.URL != url.URL{},
		"RequestURI": r.RequestURI != "",
		"Host":       r.Host != "",
		"Header":     r.Header == nil || len(r.Header) != 0,
		"TLS":        r.TLS != nil,
		"Body":       r.Body != http.NoBody || r.GetBody != nil || r.ContentLength != 0 || r.TransferEncoding != nil,
		"Trailer":    r.Trailer != nil,
		"Form":       r.Form != nil || r.PostForm != nil || r.MultipartForm != nil,
		"Pattern":    r.Pattern != "" || r.PathValue("id") != "",
		"Response":   r.Response != nil,
		"Proto":      r.Proto != "" || r.ProtoMajor != 0 || r.ProtoMinor != 0,
		"Close":      r.Close,
	} {
		if set {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	return extra
}

// withClientCertificate is r over TLS with a client certificate, as a
// mutual-TLS scheme admits it.
func withClientCertificate(r *http.Request) *http.Request {
	r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{{}}}
	return r
}
