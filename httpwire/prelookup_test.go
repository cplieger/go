package httpwire_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// Each httpserver code httpserver.PreRouteCodes does not list is PreLookup
// exactly when httpserver flags it NoEffect and every httpserver writer of
// it answers before a handler runs: the key rates (ratelimit.go,
// keyedrate.go). A code a handler or a writer after it answers is not:
// recovery's internal_error, RouteTimeout's timeout, DecodeBody's
// bad_request (called inside a handler) and the SPA handler's own answers
// (spa.go). Nor is not_found, though NoEffect: a handler answers its own
// lookup miss with it.
var serverPreLookupWant = map[errcode.Code]bool{
	"method_not_allowed":     false,
	"not_found":              false,
	"rate_limited":           true,
	"too_many_auth_failures": true,
	"bad_request":            false,
	"internal_error":         false,
	"precondition_failed":    false,
	"timeout":                false,
	"ui_unbuilt":             false,
}

// Every built-in PreLookup code is NoEffect too, httpserver's included:
// the built-ins keep the flags they were published with, though an app's
// PreLookup code may lack NoEffect.
func TestBuiltinPreLookupCodesAreNoEffect(t *testing.T) {
	c := newCatalog(t)
	for _, code := range httpwire.CatalogCodes(c) {
		if spec, _ := c.Lookup(code); c.PreLookup(code) && !spec.NoEffect {
			t.Errorf("%q is PreLookup but not NoEffect", code)
		}
	}
}

// Every httpserver code is either one PreRouteCodes lists, which the gates
// answer before any route and so is PreLookup, or classified by httpwire.
func TestEveryServerCodeIsClassified(t *testing.T) {
	c := newCatalog(t)
	preRoute := httpserver.PreRouteCodes()
	for code := range httpserver.CodeSpecs() {
		_, classified := httpwire.ServerPreLookup[code]
		if pre := slices.Contains(preRoute, code); classified == pre {
			t.Errorf("httpserver's code %q: classified %v, in PreRouteCodes %v; want exactly one", code, classified, pre)
		}
	}
	for _, code := range preRoute {
		if _, ok := httpserver.CodeSpecs()[code]; !ok || !c.PreLookup(code) {
			t.Errorf("pre-route code %q: in CodeSpecs %v, PreLookup %v; want both", code, ok, c.PreLookup(code))
		}
	}
	for code, want := range httpwire.ServerPreLookup {
		if _, ok := httpserver.CodeSpecs()[code]; !ok {
			t.Errorf("httpwire classifies %q, which httpserver does not answer", code)
		}
		if got := c.PreLookup(code); got != want {
			t.Errorf("PreLookup(%q) = %v, the classification says %v", code, got, want)
		}
	}
	if !maps.Equal(httpwire.ServerPreLookup, serverPreLookupWant) {
		t.Errorf("httpserver's codes are classified %v, want %v", httpwire.ServerPreLookup, serverPreLookupWant)
	}
}

// httpwire's own codes split as replay-record "No effect" lists them: the
// chain's checks, the wire stage's readers and the binder's answers that
// report nothing a read found are flagged; the typed stage, the key-state
// codes, idempotency_in_flight, the three codes of a handler's store and the codes answering for a run are not.
func TestLibraryCodesPreLookup(t *testing.T) {
	want := map[errcode.Code]bool{
		"upgrade_required": true, "account_mismatch": true, "wire_mismatch": true,
		"accounts_unavailable": true, "held_limit": true, "person_required": true,
		"unsupported_media_type": true, "cursor_invalid": true, "if_match_required": true, "if_match_invalid": true,
		"idempotency_key_invalid": true, "idempotency_key_required": true, "idempotency_key_unsupported": true,
		"bad_body": true, "body_too_large": true, "internal_not_run": true, "idempotency_store_full": true,
		"sealing_key_unavailable": true, "http11_required": true, "websocket_required": true,
		"invalid_body": false, "invalid_path": false, "store_unavailable": false, "store_full": false, "store_damaged": false, "store_saves_failing": false, "bad_query": false, "bad_header": false,
		"idempotency_key_reused": false, "idempotency_credential_changed": false,
		"idempotency_in_flight": false, "outcome_unknown": false,
		"stale_version": false, "upload_over_cap": false, "action_unresolved": false,
	}
	c := newCatalog(t)
	for _, code := range httpwire.CatalogCodes(c) {
		if _, server := httpserver.CodeSpecs()[code]; server {
			continue
		}
		w, ok := want[code]
		if !ok {
			t.Errorf("library code %q has no stated PreLookup", code)
			continue
		}
		if got := c.PreLookup(code); got != w {
			t.Errorf("PreLookup(%q) = %v, want %v", code, got, w)
		}
	}
}

// Before the handler, a code its stage may answer leaves as written.
func TestTheStagesBeforeTheHandlerAnswerTheirCodes(t *testing.T) {
	f := newDrive(t)
	rec := answer(f, request(http.MethodGet, "/api/events/wait", "", hHold, "held_limit"))
	if codeOf(t, rec) != "held_limit" {
		t.Errorf("a hold's PreLookup held_limit answered %d %s, want it unchanged", rec.Code, rec.Body)
	}
	tb := f.api.Table()
	jobs := tb.Endpoints[slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "jobs.list" })]
	if !slices.Contains(jobs.Errors, "bad_query") {
		t.Fatal("jobs.list does not take a query")
	}
	rec = answer(f, request(http.MethodGet, "/api/jobs?state="+strings.Repeat("s", 17), ""))
	if codeOf(t, rec) != "bad_query" {
		t.Errorf("the typed stage's bad_query on an unkeyed row answered %d %s, want bad_query", rec.Code, rec.Body)
	}
}

// New refuses a guard declaring a code the catalog does not flag PreLookup,
// naming the code.
func TestNewRefusesAGuardCodeNotPreLookup(t *testing.T) {
	c := newCase(t)
	c.opts["guard"] = httpwire.WithGuard(codesGuard{fixtureGuard{}, []errcode.Code{"auth_required", "job_running"}})
	_, err := c.build()
	if err == nil || !strings.Contains(err.Error(), `"job_running"`) || strings.Contains(err.Error(), `"auth_required"`) {
		t.Errorf("New = %v; want a refusal naming job_running alone", err)
	}
}

// New refuses a guard declaring one of httpwire's own codes, which the
// binder answers, except those a guard answers by contract: binder.md
// step 2 has a guard refuse a key on a PersonOnly row with
// person_required, and Unknown() answer accounts_unavailable where the
// row's Codes list it. account_mismatch is the binder's step 3 check.
func TestNewRefusesAGuardDeclaringHTTPWiresOwnCode(t *testing.T) {
	cases := []struct {
		code    errcode.Code
		refused bool
	}{
		{"internal_not_run", true},
		{"internal_error", true},
		{"account_mismatch", true},
		{"bad_body", true},
		{"person_required", false},
		{"accounts_unavailable", false},
		{"auth_required", false},
	}
	for _, tc := range cases {
		t.Run(string(tc.code), func(t *testing.T) {
			c := newCase(t)
			c.opts["guard"] = httpwire.WithGuard(codesGuard{fixtureGuard{}, []errcode.Code{tc.code}})
			_, err := c.build()
			named := err != nil && strings.Contains(err.Error(), `"`+string(tc.code)+`", which is httpwire's own code that only the binder answers`)
			if named != tc.refused {
				t.Errorf("New = %v; refused naming %s = %t, want %t", err, tc.code, named, tc.refused)
			}
		})
	}
}

type codesGuard struct {
	fixtureGuard
	codes []errcode.Code
}

func (g codesGuard) Codes(httpwire.Access) []errcode.Code { return g.codes }

// New checks the codes a guard declares for each RecentAuth form
// PersonGuard.Person may ask on a row listing PersonActions as it checks
// those for a row's own Access, since the row's union holds both.
func TestNewChecksTheGuardCodesOfEachPersonForm(t *testing.T) {
	for name, tc := range map[string]struct {
		code errcode.Code
		want string
		form httpwire.Recency
	}{
		"a code only the binder answers, for a step-up": {"held_limit", "which is httpwire's own code that only the binder answers", httpwire.RecentStepUp},
		"a code not PreLookup, for a full sign-in":      {"job_running", "which the catalog does not flag PreLookup", httpwire.RecentFullSignIn},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["guard"] = httpwire.WithGuard(formGuard{code: tc.code, form: tc.form})
			_, err := c.build()
			if err == nil || !strings.Contains(err.Error(), `"`+string(tc.code)+`", `+tc.want) {
				t.Errorf("New = %v; want a refusal naming %s", err, tc.code)
			}
		})
	}
}

// changingGuard is the fixture guard whose Codes drop auth_required from the
// second time on that they are asked for an Access.
type changingGuard struct {
	fixtureGuard
	asked map[string]int
}

func (g changingGuard) Codes(a httpwire.Access) []errcode.Code {
	key := fmt.Sprintf("%#v", a)
	if g.asked[key]++; g.asked[key] == 1 {
		return guardCodes(a)
	}
	return slices.DeleteFunc(guardCodes(a), func(c errcode.Code) bool { return c == "auth_required" })
}

// New asks a guard once for its codes on each Access, so the union a row
// publishes, the check of the codes and the refusals the row may answer
// hold one list, also for a guard whose answer changes.
func TestNewReadsTheGuardsCodesOnce(t *testing.T) {
	c := newCase(t)
	g := changingGuard{asked: map[string]int{}}
	c.opts["guard"] = httpwire.WithGuard(g)
	api := c.mustBuild(t)
	for a, n := range g.asked {
		if n != 1 {
			t.Errorf("New asked the guard %d times for its codes on %s, want once", n, a)
		}
	}
	if u := row(api.Table(), "job.get").Errors; !slices.Contains(u, "auth_required") {
		t.Fatalf("job.get publishes %v, want auth_required among them", u)
	}
	rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "Refuse", "1"))
	if env := envelopeOf(t, rec); rec.Code != http.StatusUnauthorized || env.Code != "auth_required" {
		t.Errorf("answered %d %s, want the 401 auth_required the row publishes", rec.Code, rec.Body)
	}
}

// formGuard is the fixture guard that also declares code for the Access
// a person action's form asks, which names no scheme, unlike every session
// row's.
type formGuard struct {
	fixtureGuard
	code errcode.Code
	form httpwire.Recency
}

func (g formGuard) Codes(a httpwire.Access) []errcode.Code {
	if a.Schemes == nil && a.Class == httpwire.Session && a.RecentAuth == g.form {
		return slices.Concat(guardCodes(a), []errcode.Code{g.code})
	}
	return guardCodes(a)
}

// An owner's 401 is refused once, at the owner, on a Keyed row too, where
// the row's PreLookup check would name the code again.
func TestAnOwners401IsNamedOnce(t *testing.T) {
	tb := fixtureTable(t)
	o := jobOwner()
	o.Codes[0].Code = "auth_required"
	row(tb, "jobs.start").Owners = []*httpwire.Owner{o}
	_, err := httpwire.Derive(described(tb), guardCodes)
	if err == nil || strings.Count(err.Error(), `"auth_required"`) != 1 || !strings.Contains(err.Error(), `owner "jobs"`) {
		t.Errorf("Derive = %v; want one refusal, by the owner, naming auth_required", err)
	}
}

// outcome is what an answer says happened, stated apart from the catalog,
// where it was answered and what its paths did each on its own (flags).
type outcome uint8

const (
	readNoSlot      outcome = iota + 1 // no slot read, nothing ran: NoEffect and PreLookup
	readNoSlotActed                    // no slot read, and its path acted: PreLookup only
	slotNoRun                          // reports the slot's or the typed stage's state, nothing ran: NoEffect only
	notBegun                           // the handler's store could not begin, nothing committed: NoEffect only
	rowsOwn                            // the row's handler decided it: never PreLookup
	mayHaveRun                         // the request may have run: neither flag
	chainUnflagged                     // a code httpserver does not flag NoEffect: neither flag
	handlerToo                         // a chain code a handler also answers: never PreLookup
)

// statedOutcome is each code the refusal drive draws from the binder's rows,
// by replay-record "No effect".
var statedOutcome = map[errcode.Code]outcome{
	"method_not_allowed": chainUnflagged, "not_found": handlerToo, "upgrade_required": readNoSlot, "account_mismatch": readNoSlot,
	"accounts_unavailable": readNoSlot, "store_unavailable": notBegun,
	"internal_not_run": readNoSlot, "wire_mismatch": readNoSlot, "rate_limited": readNoSlot,
	"cross_origin_refused": readNoSlot, "auth_required": readNoSlot, "auth_forbidden": readNoSlot,
	"attempts_spent":  readNoSlotActed,
	"person_required": readNoSlot, "auth_recent_auth_required": readNoSlot,
	"idempotency_key_unsupported": readNoSlot, "unsupported_media_type": readNoSlot, "bad_body": readNoSlot,
	"body_too_large": readNoSlot, "if_match_required": readNoSlot, "if_match_invalid": readNoSlot,
	"held_limit": readNoSlot, "idempotency_key_required": readNoSlot, "idempotency_key_invalid": readNoSlot,
	"idempotency_store_full": readNoSlot, "http11_required": readNoSlot, "cursor_invalid": readNoSlot,
	"bad_query": slotNoRun, "invalid_path": slotNoRun, "invalid_body": slotNoRun,
	"idempotency_key_reused":         slotNoRun,
	"idempotency_credential_changed": slotNoRun, "idempotency_in_flight": slotNoRun,
	"job_missing": rowsOwn, "job_running": rowsOwn, "stale_version": rowsOwn, "auth_bad_request": rowsOwn,
	"internal_error": mayHaveRun, "outcome_unknown": mayHaveRun, "upload_over_cap": mayHaveRun,
}

// flags are the catalog flags o states: PreLookup where it is answered
// before any slot is read, NoEffect where none of its paths acts. judged is
// false where o says nothing of NoEffect: a row's own code is the app's to
// flag, and httpserver flags its chain codes.
func (o outcome) flags() (pre, noEffect, judged bool) {
	switch o {
	case readNoSlot:
		return true, true, true
	case readNoSlotActed:
		return true, false, true
	case slotNoRun, notBegun:
		return false, true, true
	case mayHaveRun:
		return false, false, true
	}
	return false, false, false
}

// flagProblems lists each drawn code whose catalog flags disagree with its
// stated outcome. NoEffect of httpserver's codes is httpserver's to set;
// this judges the flags httpwire's catalog owns.
func flagProblems(c *httpwire.Catalog, drawn map[errcode.Code]bool) []string {
	var out []string
	for _, code := range slices.Sorted(maps.Keys(drawn)) {
		o, ok := statedOutcome[code]
		if !ok {
			out = append(out, string(code)+": drawn with no stated outcome")
			continue
		}
		spec, _ := c.Lookup(code)
		_, server := httpserver.CodeSpecs()[code]
		pre, noEffect := c.PreLookup(code), spec.NoEffect
		wantPre, wantNoEffect, judged := o.flags()
		switch {
		case pre != wantPre:
			out = append(out, string(code)+": PreLookup disagrees with its outcome")
		case server || !judged:
		case noEffect != wantNoEffect:
			out = append(out, string(code)+": NoEffect disagrees with its outcome")
		}
	}
	return out
}

func TestCatalogFlagsFollowEachAnswersOutcome(t *testing.T) {
	drawn := drawAll(t)
	if p := flagProblems(driveCatalog(t), drawn); len(p) > 0 {
		t.Errorf("the catalog's flags disagree with the drive: %v", p)
	}
	for code := range drawn {
		if _, server := httpserver.CodeSpecs()[code]; !server && statedOutcome[code] != rowsOwn {
			c := driveCatalog(t)
			spec, _ := c.Lookup(code)
			httpwire.SetFlags(c, code, !spec.NoEffect, c.PreLookup(code))
			if len(flagProblems(c, drawn)) == 0 {
				t.Errorf("NoEffect of %q mutated alone passes the check", code)
			}
		}
		c := driveCatalog(t)
		spec, _ := c.Lookup(code)
		httpwire.SetFlags(c, code, spec.NoEffect, !c.PreLookup(code))
		if len(flagProblems(c, drawn)) == 0 {
			t.Errorf("PreLookup of %q mutated alone passes the check", code)
		}
	}
}

// The writer reads the catalog's flag, so a code mutated out of PreLookup
// stops leaving at wire.
func TestAWireCodeMutatedOutOfPreLookupAnswersInternalNotRun(t *testing.T) {
	f := newDrive(t)
	spec, _ := f.catalog.Lookup("wire_mismatch")
	httpwire.SetFlags(f.catalog, "wire_mismatch", spec.NoEffect, false)
	rec := answer(f, request(http.MethodPost, "/api/archive/export", "", "Wire-Version", "other"))
	if codeOf(t, rec) != "internal_not_run" {
		t.Errorf("an unflagged wire_mismatch at wire answered %d %s, want internal_not_run", rec.Code, rec.Body)
	}
}

// The handler of a row that is not Keyed, a GET or a write, answers a
// guard code its row lists in Codes as returned or written, with the
// catalog's status and remediation, whatever the guard gives the row's
// Access; a row that does not list it answers internal_error, logged.
func TestAnUnkeyedRowsGuardCode(t *testing.T) {
	forbidden := &httpwire.Error{Code: "auth_forbidden"}
	for name, tc := range map[string]struct {
		row, method, path, body string
		header                  []string
		listed, write           bool
		status                  int
		code                    errcode.Code
	}{
		"a listing GET row's handler returning it":   {"job.get", http.MethodGet, "/api/jobs/a", "", nil, true, false, http.StatusForbidden, "auth_forbidden"},
		"a listing Stream row's handler writing it":  {"live.stream", http.MethodGet, "/api/stream", "", nil, true, true, http.StatusForbidden, "auth_forbidden"},
		"a GET row that does not list it":            {"jobs.list", http.MethodGet, "/api/jobs", "", nil, false, false, http.StatusInternalServerError, "internal_error"},
		"a write row that does not list it":          {"settings.save", http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}, false, false, http.StatusInternalServerError, "internal_error"},
		"a listing write row's handler returning it": {"settings.save", http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}, true, false, http.StatusForbidden, "auth_forbidden"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			if tc.listed {
				row(c.tb, tc.row).Codes = append(row(c.tb, tc.row).Codes, "auth_forbidden")
			}
			switch {
			case tc.write:
				c.binds[tc.row] = httpwire.BindStream(tc.row, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					c.tb.Catalog.WriteError(w, r, forbidden)
				}))
			case tc.row == "job.get":
				c.binds[tc.row] = httpwire.Bind(tc.row, func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) { return job{}, forbidden })
			case tc.row == "jobs.list":
				c.binds[tc.row] = httpwire.Bind(tc.row, func(context.Context, httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
					return httpwire.List[job]{}, forbidden
				})
			default:
				c.binds[tc.row] = httpwire.Bind(tc.row, func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
					return httpwire.None{}, forbidden
				})
			}
			rec := answer(c.mustBuild(t), request(tc.method, tc.path, tc.body, tc.header...))
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code {
				t.Errorf("answered %d %s, want %d %s", rec.Code, env.Code, tc.status, tc.code)
			}
			if tc.listed && env.Remediation != "Sign in." {
				t.Errorf("remediation %q, want the catalog's", env.Remediation)
			}
			if logged := sink.has("ERROR"); logged == tc.listed {
				t.Errorf("an ERROR line logged = %v, want %v: %v", logged, !tc.listed, sink.all())
			}
		})
	}
}

// not_found stays a code a handler answers for its own lookup miss: an
// unkeyed write's handler answers 404 not_found, never internal_error.
// TestAKeyedHandlersOwnCheckIsKept holds a Keyed row's.
func TestAWritesHandlerAnswersNotFound(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, func(tb *httpwire.Table) { row(tb, "jobs.quick").Keyed = false })
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: httpwire.CodeNotFound, Message: "no such job"}
	}
	if rec := kf.quickJob(""); rec.Code != http.StatusNotFound || string(codeOf(t, rec)) != "not_found" || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("answered %d %s after %d runs, want 404 not_found after one", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
	}
}
