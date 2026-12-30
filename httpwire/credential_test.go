package httpwire_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// headerKey is a table scheme carried in a header of its own, beside the
// fixture's session cookie and keyScheme's bearer token.
var headerKey = httpwire.Scheme{Name: "hkey", Kind: httpwire.SchemeAPIKeyHeader, Param: "X-Api-Key"}

// seenCredentials is what a handler read of the request's credentials:
// its cookie names, every key naming Cookie, Authorization,
// Proxy-Authorization or X-Api-Key that reached it, since r.Cookies reads
// the canonical key alone, and whether a form a middleware parsed or a
// body it could replay did.
func seenCredentials(r *http.Request) []string {
	var seen []string
	for _, ck := range r.Cookies() {
		seen = append(seen, "cookie "+ck.Name)
	}
	for k := range r.Header {
		if slices.Contains([]string{"Cookie", "Authorization", "Proxy-Authorization", headerKey.Param}, http.CanonicalHeaderKey(k)) {
			seen = append(seen, k)
		}
	}
	if r.Form != nil || r.PostForm != nil || r.MultipartForm != nil {
		seen = append(seen, "a parsed form")
	}
	if r.GetBody != nil {
		seen = append(seen, "GetBody")
	}
	slices.Sort(seen)
	return seen
}

// parsedBefore is r as a middleware in front of the API leaves it after
// parsing a sign-in form: its values parsed and its body replayable.
func parsedBefore(r *http.Request) *http.Request {
	r.Form = url.Values{"password": {"hunter2"}}
	r.PostForm = r.Form
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("password=hunter2")), nil }
	return r
}

// On every row the handler's request carries no cookie, no Authorization,
// no Proxy-Authorization, no scheme header and no form or replayable body
// a middleware left, the admitting credential's included: the fleet's apps
// share a host, and RFC 6265 cookies do not isolate by port, so another
// app's session cookie arrives on every request.
func TestAHandlerSeesNoCredential(t *testing.T) {
	session := []string{"Cookie", "sid=s1; theme=dark", "X-Api-Key", "k2", "Proxy-Authorization", "Basic cDpw", "Scheme", "session", "Sec-Fetch-Site", "same-origin"}
	bearer := []string{"Authorization", "Bearer k1", "Cookie", "other_sid=o1", "X-Api-Key", "k2", "Scheme", "key"}
	for name, tc := range map[string]struct {
		access httpwire.Access
		header []string
	}{
		"a session cookie on a Session row": {httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}, session},
		"a bearer token on a Key row":       {httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}}, bearer},
		"a session cookie on a Public row":  {httpwire.Access{Class: httpwire.Public}, session},
		"a bearer token on a Public row":    {httpwire.Access{Class: httpwire.Public}, bearer},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			acceptKey(t, c)
			c.tb.Schemes = append(c.tb.Schemes, headerKey)
			row(c.tb, "job.get").Access.Schemes = []string{"session", "key", "hkey"}
			ep := row(c.tb, "archive.export")
			ep.Access, ep.PersonActions = tc.access, nil
			var seen []string
			c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = seenCredentials(r)
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
			}))
			rec := answer(c.mustBuild(t), parsedBefore(request(http.MethodPost, "/api/archive/export", "", tc.header...)))
			if rec.Code != http.StatusOK || len(seen) != 0 {
				t.Errorf("answered %d %s; the handler saw %v, want nothing", rec.Code, rec.Body, seen)
			}
		})
	}
}

// The strip deletes a credential under every key naming its field, in any
// ASCII case, as net/http reads a name, so a lowercase key a middleware set
// goes too; a key folding to one only outside ASCII names no field and
// reaches the handler as set.
func TestAHandlerSeesNoCredentialInAnyCase(t *testing.T) {
	c := newCase(t)
	acceptKey(t, c)
	c.tb.Schemes = append(c.tb.Schemes, headerKey)
	row(c.tb, "job.get").Access.Schemes = []string{"session", "key", "hkey"}
	ep := row(c.tb, "archive.export")
	ep.Access, ep.PersonActions = httpwire.Access{Class: httpwire.Public}, nil
	var seen, lookalike []string
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, lookalike = seenCredentials(r), r.Header["X-Api-\u212aey"]
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	}))
	r := request(http.MethodPost, "/api/archive/export", "")
	r.Header["cookie"] = []string{"sid=s1"}
	r.Header["authorization"] = []string{"Bearer k1"}
	r.Header["proxy-authorization"] = []string{"Basic cDpw"}
	r.Header["x-api-key"] = []string{"k2"}
	r.Header["X-Api-\u212aey"] = []string{"k3"}
	rec := answer(c.mustBuild(t), r)
	if rec.Code != http.StatusOK || len(seen) != 0 || !slices.Equal(lookalike, []string{"k3"}) {
		t.Errorf("answered %d %s; the handler saw %v and the lookalike %q, want nothing and k3", rec.Code, rec.Body, seen, lookalike)
	}
}

// A Public row of an API with no guard runs the same strip: no
// Authorization and no cookie reach its handler.
func TestAGuardlessPublicRowSeesNoCredential(t *testing.T) {
	c := newCase(t)
	c.tb.Endpoints = []httpwire.Endpoint{*row(c.tb, "auth.sso")}
	c.tb.ClientVersion = false
	c.tb.Schemes, c.tb.Lists = nil, httpwire.Access{}
	var seen []string
	c.binds = map[string]httpwire.Binding{"auth.sso": bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = seenCredentials(r)
		http.Redirect(w, r, "/signed-in", http.StatusFound)
	}))}
	c.opts = map[string]httpwire.Option{"schema": httpwire.WithSchema(publicDoc(t))}
	r := request(http.MethodGet, "/api/sso", "", "Cookie", "theme=dark", "Authorization", "Bearer key-a")
	if rec := answer(c.mustBuild(t), r); rec.Code != http.StatusFound || len(seen) != 0 {
		t.Errorf("answered %d; the handler saw %v, want nothing", rec.Code, seen)
	}
}

// A request a SetsCredential producer dispatches to another API inside its
// run does not inherit its report: the inner row cannot set a credential
// or name the outer answer's hint.
func TestANestedDispatchSetsNoCredential(t *testing.T) {
	inner := producing(t, nil, "archive.export", func(w http.ResponseWriter, r *http.Request) error {
		if httpwire.SetsCredential(r.Context()) {
			t.Error("the inner row's producer may set a credential")
		}
		httpwire.SetAccountHint(r.Context(), newHint)
		w.Header().Set("Content-Type", "application/zip")
		_, err := w.Write([]byte("PK"))
		return err
	})
	outer := producing(t, setsCredential("archive.export"), "archive.export", func(w http.ResponseWriter, r *http.Request) error {
		inner.ServeHTTP(httptest.NewRecorder(), gated(request(http.MethodPost, "/api/archive/export", "").WithContext(r.Context())))
		w.Header().Set("Content-Type", "application/zip")
		_, err := w.Write([]byte("PK"))
		return err
	})
	rec := answer(outer, request(http.MethodPost, "/api/archive/export", ""))
	if rec.Code != http.StatusOK || rec.Header().Get("Account-Hint") != fixtureExpect {
		t.Errorf("answered %d Account-Hint %q, want 200 and the admitted %q", rec.Code, rec.Header().Get("Account-Hint"), fixtureExpect)
	}
}

// A hold runs only on a Held row, a JSON row, which never sets a
// credential, so its report names no hint and logs.
func TestAHoldNamesNoHint(t *testing.T) {
	c := newCase(t)
	c.opts["hold"] = httpwire.WithHold(func(r *http.Request) (func(), *httpwire.Error) {
		httpwire.SetAccountHint(r.Context(), newHint)
		return nil, nil
	})
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/events/wait", ""))
	if rec.Code != http.StatusOK || rec.Header().Get("Account-Hint") != fixtureExpect || !sink.has("ERROR", "httpwire.hint.misplaced") {
		t.Errorf("answered %d Account-Hint %q, logged %v; want 200, the admitted hint and an ERROR", rec.Code, rec.Header().Get("Account-Hint"), sink.all())
	}
}

// reportingGuard is the fixture guard reporting newHint from Admit, which
// runs before any producer.
type reportingGuard struct{ fixtureGuard }

func (g reportingGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	httpwire.SetAccountHint(r.Context(), newHint)
	return g.fixtureGuard.Admit(r, row, a, holds)
}

// A SetsCredential answer leaves as written only on a successful return,
// and only the producer's report during its run names its hint, on a
// status below 400.
func TestACredentialAnswerLeavesOnlyOnSuccess(t *testing.T) {
	admitted := fixtureExpect
	for name, tc := range map[string]struct {
		edit   func(*apiCase)
		do     string
		expect string // the request's Account-Expect, the session's when ""
		status int
		cookie bool
		hint   string
		logged bool // SetAccountHint logged at ERROR
	}{
		"a report and a 200":                  {do: "report", status: http.StatusOK, cookie: true, hint: `"` + newHint + `"`},
		"a report, a flush, then an error":    {do: "report-flush-error", status: http.StatusInternalServerError, hint: admitted},
		"a report, a flush, then a panic":     {do: "report-flush-panic", status: http.StatusInternalServerError, hint: admitted},
		"a success with no report":            {do: "cookie", status: http.StatusOK, cookie: true, hint: admitted},
		"a wrong password's 401, no report":   {do: "401", status: http.StatusUnauthorized, hint: admitted},
		"a report beside a 401":               {do: "report-401", status: http.StatusUnauthorized, hint: admitted},
		"a report after the producer returns": {do: "late", status: http.StatusOK, cookie: true, hint: admitted, logged: true},
		"a report from the guard": {
			edit: func(c *apiCase) { c.opts["guard"] = httpwire.WithGuard(reportingGuard{}) },
			do:   "cookie", status: http.StatusOK, cookie: true, hint: admitted, logged: true,
		},
		"an account_mismatch after the guard's report": {
			edit: func(c *apiCase) { c.opts["guard"] = httpwire.WithGuard(reportingGuard{}) },
			do:   "report", expect: `"` + hintB + `"`, status: http.StatusConflict, hint: admitted, logged: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			row(c.tb, "archive.export").SetsCredential = true
			if tc.edit != nil {
				tc.edit(c)
			}
			var late context.Context
			var mu sync.Mutex
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
				do := r.Header.Get("Do")
				if strings.HasPrefix(do, "report") {
					httpwire.SetAccountHint(r.Context(), newHint)
				}
				if strings.HasSuffix(do, "401") {
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusUnauthorized)
					_, err := io.WriteString(w, "wrong password")
					return err
				}
				w.Header().Set("Set-Cookie", "session=new; Path=/; HttpOnly")
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
				switch do {
				case "report-flush-error":
					_ = http.NewResponseController(w).Flush()
					return errors.New("the sign-in failed to commit")
				case "report-flush-panic":
					_ = http.NewResponseController(w).Flush()
					panic("the sign-in failed to commit")
				case "late":
					mu.Lock()
					late = r.Context()
					mu.Unlock()
				}
				return nil
			})
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			overEach(t, c.mustBuild(t), func(t *testing.T, srv *httptest.Server) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Do", tc.do)
				if tc.expect != "" {
					req.Header.Set("Account-Expect", tc.expect)
				}
				expectSession(req)
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatalf("the client read no answer: %v", err)
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				mu.Lock()
				if late != nil {
					httpwire.SetAccountHint(late, newHint)
				}
				mu.Unlock()
				h := resp.Header
				if resp.StatusCode != tc.status || (h.Get("Set-Cookie") != "") != tc.cookie || h.Get("Account-Hint") != tc.hint {
					t.Errorf("answered %d Set-Cookie %q Account-Hint %q (%s), want %d, cookie %v, hint %s", resp.StatusCode, h.Get("Set-Cookie"), h.Get("Account-Hint"), body, tc.status, tc.cookie, tc.hint)
				}
				if tc.status == http.StatusUnauthorized && string(body) != "wrong password" {
					t.Errorf("the 401 answered %q, want it as written", body)
				}
				if got := sink.has("ERROR", "httpwire.hint."); got != tc.logged {
					t.Errorf("logged SetAccountHint at ERROR: %v, want %v; log %v", got, tc.logged, sink.all())
				}
			})
		})
	}
}

// SetsCredential reports true only on the context a SetsCredential row's
// producer is handed, during its run, so access's cookie writer refuses
// anywhere else.
func TestSetsCredentialIsTheProducersRun(t *testing.T) {
	for name, tc := range map[string]struct {
		sets bool
		want []bool // in the guard, in the producer, after it returned
	}{
		"a SetsCredential row":        {true, []bool{false, true, false}},
		"a row setting no credential": {false, []bool{false, false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			ep := row(c.tb, "archive.export")
			ep.SetsCredential, ep.PersonActions = tc.sets, nil
			var got []bool
			var producer context.Context
			c.opts["guard"] = httpwire.WithGuard(funcGuard{admit: func(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
				if row == "archive.export" {
					got = append(got, httpwire.SetsCredential(r.Context()))
				}
				return fixtureGuard{}.Admit(r, row, a, holds)
			}})
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
				producer = r.Context()
				got = append(got, httpwire.SetsCredential(producer))
				httpwire.SetAccountHint(producer, newHint)
				w.Header().Set("Content-Type", "application/zip")
				_, err := w.Write([]byte("PK"))
				return err
			})
			rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/archive/export", ""))
			if producer != nil {
				got = append(got, httpwire.SetsCredential(producer))
			}
			if rec.Code != http.StatusOK || !slices.Equal(got, tc.want) {
				t.Errorf("answered %d %s; SetsCredential read %v, want %v", rec.Code, rec.Body, got, tc.want)
			}
		})
	}
}
