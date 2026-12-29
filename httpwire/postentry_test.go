package httpwire_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// The handler of a row the binder does not key, once it ran, never answers
// one of the binder's own codes: internal_not_run or a PreLookup code of
// httpwire's own, returned or written, is answered internal_error.
func TestAnUnkeyedHandlerNeverAnswersABindersCode(t *testing.T) {
	returning := func(row string, code errcode.Code, ran *atomic.Int64) httpwire.Binding {
		e := &httpwire.Error{Code: code, Message: "downstream"}
		if row == "job.get" {
			return httpwire.Bind(row, func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
				ran.Add(1)
				return job{}, e
			})
		}
		return httpwire.Bind(row, func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
			ran.Add(1)
			return httpwire.None{}, e
		})
	}
	writing := func(c *apiCase, row string, code errcode.Code, ran *atomic.Int64) httpwire.Binding {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ran.Add(1)
			c.tb.Catalog.WriteError(w, r, &httpwire.Error{Code: code, Message: "downstream", RetryAfter: 5 * time.Second})
		})
		if row == "live.stream" {
			return httpwire.BindStream(row, h)
		}
		return bindHandler(row, h)
	}
	for name, tc := range map[string]struct {
		row, method, path, body string
		header                  []string
		code                    errcode.Code
		write                   bool // the handler writes the refusal through the catalog
	}{
		"a write returning internal_not_run":    {"settings.save", http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}, "internal_not_run", false},
		"a write returning account_mismatch":    {"settings.save", http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}, "account_mismatch", false},
		"a read returning account_mismatch":     {"job.get", http.MethodGet, "/api/jobs/a", "", nil, "account_mismatch", false},
		"a read returning internal_not_run":     {"job.get", http.MethodGet, "/api/jobs/a", "", nil, "internal_not_run", false},
		"a Raw read writing bad_body":           {"auth.sso", http.MethodGet, "/api/sso", "", nil, "bad_body", true},
		"a Stream row writing bad_body":         {"live.stream", http.MethodGet, "/api/stream", "", nil, "bad_body", true},
		"a Stream row writing held_limit":       {"live.stream", http.MethodGet, "/api/stream", "", nil, "held_limit", true},
		"a Stream row writing internal_not_run": {"live.stream", http.MethodGet, "/api/stream", "", nil, "internal_not_run", true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			var ran atomic.Int64
			if tc.write {
				c.binds[tc.row] = writing(c, tc.row, tc.code, &ran)
			} else {
				c.binds[tc.row] = returning(tc.row, tc.code, &ran)
			}
			rec := answer(c.mustBuild(t), request(tc.method, tc.path, tc.body, tc.header...))
			if ran.Load() != 1 || codeOf(t, rec) != "internal_error" {
				t.Errorf("answered %d %s after %d runs, want internal_error after one", rec.Code, rec.Body, ran.Load())
			}
		})
	}
}

// Derive refuses two rows whose literal segments differ only in percent
// escapes, since ServeMux unescapes them before it matches.
func TestDeriveRefusesOverlapThroughEscapes(t *testing.T) {
	for name, rows := range map[string][]httpwire.Endpoint{
		"an escaped wildcard row then a literal": {
			{Name: "teams.cancel", Method: http.MethodPost, Path: "/te%61ms/{id}", Params: reflect.TypeFor[jobParams]()},
			{Name: "teams.current", Method: http.MethodPost, Path: "/teams/current"},
		},
		"a literal then an escaped wildcard row": {
			{Name: "teams.current", Method: http.MethodPost, Path: "/teams/current"},
			{Name: "teams.cancel", Method: http.MethodPost, Path: "/te%61ms/{id}", Params: reflect.TypeFor[jobParams]()},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			for _, ep := range rows {
				addRow(ep)(tb)
			}
			if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Errorf("Derive = %v, want the two rows refused as overlapping", err)
			}
		})
	}
}

// The binder reads Client-Version, Account-Expect and Wire-Version
// in any ASCII case, so a map key a middleware set in lower case is held to
// the same rules as the wire's; a key folding to one only outside ASCII
// names no field, as net/http reads none, and is not read.
func TestPolicyHeadersMatchInAnyCase(t *testing.T) {
	for name, tc := range map[string]struct {
		method, path, body, key, value string
		header                         []string
		code                           errcode.Code // "" for no refusal
	}{
		"a client version below the floor": {http.MethodGet, "/api/jobs", "", "client-version", "0", nil, "upgrade_required"},
		"another account expected":         {http.MethodGet, "/api/jobs", "", "account-expect", `"NISyzff3B19vcZpParKaUw"`, []string{hNoExp, "1"}, "account_mismatch"},
		"another wire version":             {http.MethodPut, "/api/settings", `{"name":"x"}`, "wire-version", otherVersion, []string{"If-Match", fixtureIfMatch}, "wire_mismatch"},
		"a Wire-Version lookalike key":     {http.MethodPut, "/api/settings", `{"name":"x"}`, "Wire-Verſion", otherVersion, []string{"If-Match", fixtureIfMatch}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDrive(t)
			r := request(tc.method, tc.path, tc.body, tc.header...)
			r.Header[tc.key] = []string{tc.value}
			if rec := answer(f, r); codeOf(t, rec) != tc.code {
				t.Errorf("answered %d %s, want %s", rec.Code, rec.Body, tc.code)
			}
		})
	}
}

// A Public row signing a principal in or out needs a guard, which resolves
// the session it replaces, so its expected account is checked against it.
func TestNewRefusesAPublicSetsCredentialRowWithNoGuard(t *testing.T) {
	c := newCase(t)
	row(c.tb, "auth.sso").SetsCredential = true
	delete(c.opts, "guard")
	delete(c.opts, "floor")
	c.tb.Endpoints = []httpwire.Endpoint{*row(c.tb, "auth.sso")}
	c.tb.ClientVersion = false
	c.tb.Schemes = nil
	c.binds = map[string]httpwire.Binding{"auth.sso": c.binds["auth.sso"]}
	c.opts["schema"] = httpwire.WithSchema(publicDoc(t))
	if _, err := c.build(); err == nil || !strings.Contains(err.Error(), "WithGuard") {
		t.Errorf("New = %v, want a Public SetsCredential row refused with no guard", err)
	}
}
