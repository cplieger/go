package httpwire_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// codeNotOwned is a binding's own 403, as jobhttp's job_not_owned is.
const codeNotOwned errcode.Code = "fixture_not_owned"

// refusalCall is one Refused call as the auditor saw it.
type refusalCall struct {
	row     string
	code    errcode.Code
	kind    httpwire.ShapeKind
	seen    []string // seenCredentials of the request it was handed
	body    bool     // the request still had a body to read
	written bool     // the answer had started when it was called
}

// auditingGuard is the fixture guard with a RefusalAuditor recording each
// call, and a Person that answers person's refusal when set.
type auditingGuard struct {
	fixtureGuard
	calls  *[]refusalCall
	rec    *httptest.ResponseRecorder
	person *httpwire.Error
}

func (g auditingGuard) Person(context.Context, string) error {
	if g.person != nil {
		return g.person
	}
	return nil
}

func (g auditingGuard) Refused(r *http.Request, row string, e *httpwire.Error) {
	*g.calls = append(*g.calls, refusalCall{
		row: row, code: e.Code, kind: httpwire.PrincipalOf(r.Context()).Kind(), seen: seenCredentials(r),
		body: r.Body != nil && r.Body != http.NoBody, written: g.rec.Body.Len() > 0,
	})
	// The auditor's edits reach no answer.
	e.Message = "edited by the auditor"
	e.Fields = append(e.Fields[:0], errcode.Field{Path: "edited", Code: errcode.FieldMalformed})
}

// auditCase is the fixture with archive.export under access, its producer
// answering do's outcome, and an auditing guard.
func auditCase(t *testing.T, access httpwire.Access, do func(context.Context) error) (*apiCase, *[]refusalCall, *httptest.ResponseRecorder) {
	t.Helper()
	c := newCase(t)
	acceptKey(t, c)
	c.tb.Schemes = append(c.tb.Schemes, headerKey, httpwire.Scheme{Name: "cert", Kind: httpwire.SchemeMutualTLS})
	row(c.tb, "jobs.get").Access.Schemes = []string{"session", "key", "hkey", "cert"}
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{codeNotOwned: {Status: http.StatusForbidden, Remediation: "Ask the job's starter."}})
	ep := row(c.tb, "archive.export")
	ep.Access, ep.Codes, ep.PersonActions = access, []errcode.Code{codeNotOwned}, nil
	if access.Class != httpwire.Public {
		ep.PersonActions = []string{"accounts_archive"}
	}
	calls, rec := &[]refusalCall{}, httptest.NewRecorder()
	c.opts["guard"] = httpwire.WithGuard(auditingGuard{calls: calls, rec: rec})
	catalog := c.tb.Catalog
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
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

// A binding's own 403 reaches the guard's RefusalAuditor once, before the
// answer is written, with the row, a copy of the refusal and a request
// carrying no credential of any scheme kind under the admitted principal.
func TestARowsOwnRefusalReachesTheAuditor(t *testing.T) {
	cookie := []string{"Cookie", "sid=s1; theme=dark", "Proxy-Authorization", "Basic cDpw", "Scheme", "session"}
	keyed := func(scheme string) httpwire.Access {
		return httpwire.Access{Class: httpwire.Key, Schemes: []string{scheme}}
	}
	for name, tc := range map[string]struct {
		access httpwire.Access
		header []string
		tls    bool
		kind   httpwire.ShapeKind
	}{
		"a session cookie":              {session, cookie, false, httpwire.ShapeSession},
		"a bearer token":                {keyed("key"), []string{"Authorization", "Bearer k1", "Cookie", "other_sid=o1", "Scheme", "key"}, false, httpwire.ShapeKey},
		"a header key":                  {keyed("hkey"), []string{"X-Api-Key", "k2", "Cookie", "other_sid=o1", "Scheme", "hkey", "Kind", "key", "No-Expect", "1"}, false, httpwire.ShapeKey},
		"a client certificate":          {keyed("cert"), []string{"Authorization", "Basic cDpw", "Scheme", "cert", "Kind", "key", "No-Expect", "1"}, true, httpwire.ShapeKey},
		"no credential on a Public row": {public, cookie, false, httpwire.ShapeAnonymous},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, tc.access, notOwned)
			r := parsedBefore(request(http.MethodPost, "/api/archive", `{"secret":1}`, tc.header...))
			if tc.tls {
				r = withClientCertificate(r)
			}
			c.mustBuild(t).ServeHTTP(rec, r)
			env := envelopeOf(t, rec)
			want := []refusalCall{{row: "archive.export", code: codeNotOwned, kind: tc.kind}}
			if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) {
				t.Fatalf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, want)
			}
			if env.Message != "another caller started the job" || len(env.Fields) != 1 || env.Fields[0].Path != "id" {
				t.Errorf("the answer %+v carries the auditor's edits", env)
			}
		})
	}
}

// Only a 401 or 403 the guard did not decide reaches the auditor: its own
// Admit and Person refusals, any other status and a refusal the writer
// turns into internal_error do not, and the binder's person_required for
// a key does.
func TestOnlyTheGuardsUndecidedRefusalsReachTheAuditor(t *testing.T) {
	mixed := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
	requirePerson := func(ctx context.Context) error { return httpwire.RequirePerson(ctx, "accounts_archive") }
	for name, tc := range map[string]struct {
		do     func(context.Context) error
		person *httpwire.Error
		header []string
		status int
		want   []refusalCall
	}{
		"Admit's 401": {do: notOwned, header: []string{"Refuse", "1"}, status: http.StatusUnauthorized},
		"Admit's 403": {do: notOwned, header: []string{"Without-Scope", "1", "Scheme", "key"}, status: http.StatusForbidden},
		"Person's refusal": {
			do: requirePerson, person: &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"},
			status: http.StatusForbidden,
		},
		"person_required for a key": {
			do: requirePerson, header: []string{"Scheme", "key"}, status: http.StatusForbidden,
			want: []refusalCall{{row: "archive.export", code: httpwire.CodePersonRequired, kind: httpwire.ShapeKey}},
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
			c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive", "", tc.header...))
			if rec.Code != tc.status || !slices.EqualFunc(*calls, tc.want, equalCall) {
				t.Errorf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, tc.want)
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
		"a code of the row":        {codeNotOwned, http.StatusForbidden, []refusalCall{{row: "jobs.get", code: codeNotOwned, kind: httpwire.ShapeSession}}},
		"a code outside its union": {"auth_recent_auth_required", http.StatusInternalServerError, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, rec := auditCase(t, session, notOwned)
			row(c.tb, "jobs.get").Codes = []errcode.Code{codeNotOwned}
			c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
				return job{}, &httpwire.Error{Code: tc.code}
			})
			c.mustBuild(t).ServeHTTP(rec, request(http.MethodGet, "/api/jobs/one", "", "Cookie", "sid=s1"))
			if rec.Code != tc.status || !slices.EqualFunc(*calls, tc.want, equalCall) {
				t.Errorf("answered %d %s; Refused saw %+v, want %+v", rec.Code, rec.Body, *calls, tc.want)
			}
		})
	}
}

// equalCall compares a call with the one wanted: its row, code and
// principal, with no credential and no body seen, before the answer.
func equalCall(got, want refusalCall) bool {
	return got.row == want.row && got.code == want.code && got.kind == want.kind && len(got.seen) == 0 && !got.body && !got.written
}

// withClientCertificate is r over TLS with a client certificate, as a
// mutual-TLS scheme admits it.
func withClientCertificate(r *http.Request) *http.Request {
	r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{{}}}
	return r
}
