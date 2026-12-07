package httpwire_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// Each httpserver code is PreLookup exactly when httpserver flags it
// NoEffect and every httpserver writer of it answers before a handler runs
// (httpserver v2.0.0-dev.15): the router
// (ops.go, outage.go), the chain's middleware (hostallowlist.go,
// loopbackonly.go, ratelimit.go, keyedrate.go, crossorigin.go). A code a
// handler or a writer after it answers is not: recovery's internal_error
// (middleware.go:186), RouteTimeout's timeout (middleware.go:567),
// DecodeBody's bad_request (prelude.go:232, called inside a handler) and the
// SPA handler's own answers (spa.go:261, 321).
var serverPreLookupWant = map[httpserver.ErrorCode]bool{
	"cross_origin_refused":   true,
	"host_not_allowed":       false,
	"loopback_only":          false,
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

// PreLookup says nothing ran, so it implies NoEffect for every code a new
// catalog holds, httpserver's included: a chain code httpserver does not
// flag NoEffect is not PreLookup.
func TestPreLookupImpliesNoEffect(t *testing.T) {
	c := httpwire.NewCatalog()
	for _, code := range httpwire.CatalogCodes(c) {
		if spec, _ := c.Lookup(code); c.PreLookup(code) && !spec.NoEffect {
			t.Errorf("%q is PreLookup but not NoEffect", code)
		}
	}
}

func TestEveryServerCodeIsClassified(t *testing.T) {
	c := httpwire.NewCatalog()
	for code := range httpserver.CodeSpecs() {
		if _, ok := httpwire.ServerPreLookup[code]; !ok {
			t.Errorf("httpserver's code %q has no PreLookup classification in httpwire", code)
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
// codes, idempotency_in_flight and the codes answering for a run are not.
func TestLibraryCodesPreLookup(t *testing.T) {
	want := map[httpserver.ErrorCode]bool{
		"upgrade_required": true, "account_mismatch": true, "wire_mismatch": true, "maintenance": true,
		"accounts_unavailable": true, "store_unavailable": true, "held_limit": true, "person_required": true,
		"unsupported_media_type": true, "cursor_invalid": true, "if_match_required": true, "if_match_invalid": true,
		"idempotency_key_invalid": true, "idempotency_key_required": true, "idempotency_key_unsupported": true,
		"bad_body": true, "body_too_large": true, "internal_not_run": true, "idempotency_store_full": true,
		"sealing_key_unavailable": true,
		"invalid_body":            false, "invalid_path": false, "bad_query": false, "bad_header": false,
		"idempotency_key_reused": false, "idempotency_credential_changed": false, "idempotency_record_stale": false,
		"idempotency_record_expired": false, "idempotency_in_flight": false, "outcome_unknown": false,
		"stale_version": false, "upload_over_cap": false,
	}
	c := httpwire.NewCatalog()
	for _, code := range httpwire.CatalogCodes(c) {
		if _, server := httpserver.CodeSpecs()[code]; server {
			continue
		}
		w, ok := want[code]
		if !ok {
			t.Errorf("library code %q has no stated PreLookup", code)
			continue
		}
		spec, _ := c.Lookup(code)
		if got := c.PreLookup(code); got != w {
			t.Errorf("PreLookup(%q) = %v, want %v", code, got, w)
		}
		if c.PreLookup(code) && !spec.NoEffect {
			t.Errorf("%q is PreLookup without NoEffect; the flag implies NoEffect", code)
		}
	}
}

func TestSetPreLookup(t *testing.T) {
	c := httpwire.NewCatalog()
	for code, s := range map[httpserver.ErrorCode]httpserver.CodeSpec{
		"auth_required": {Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true},
		"job_busy":      {Status: http.StatusConflict, Remediation: "Wait."},
	} {
		if err := c.Add(code, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SetPreLookup("auth_required"); err != nil || !c.PreLookup("auth_required") {
		t.Errorf("SetPreLookup(auth_required) = %v, PreLookup %v; want nil, true", err, c.PreLookup("auth_required"))
	}
	for code, why := range map[httpserver.ErrorCode]string{
		"job_busy":       "a code without NoEffect",
		"nowhere":        "a code not in the catalog",
		"bad_query":      "httpwire's own code",
		"internal_error": "httpserver's code",
	} {
		if err := c.SetPreLookup(code); err == nil {
			t.Errorf("SetPreLookup(%q) = nil; want a refusal of %s", code, why)
		}
	}
	if c.PreLookup("job_busy") || c.PreLookup("bad_query") {
		t.Error("a refused SetPreLookup flagged its code")
	}
}

// At wire, before any slot is read, the writer lets out only a PreLookup
// code: another, here a hold answering an app code of a row's own, is a
// wiring bug answered internal_not_run and logged.
func TestTheWriterHoldsTheWireStageToPreLookupCodes(t *testing.T) {
	f := newDrive(t)
	rec := answer(f, request(http.MethodGet, "/api/events/wait", "", hHold, "job_busy"))
	if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_not_run" {
		t.Errorf("a hold's job_busy answered %d %s, want 500 internal_not_run", rec.Code, rec.Body)
	}
	if !f.log.has("ERROR", "PreLookup", "job_busy") {
		t.Errorf("the unflagged code at wire was not logged: %v", f.log.all())
	}
	rec = answer(f, request(http.MethodGet, "/api/events/wait", "", hHold, "auth_required"))
	if codeOf(t, rec) != "auth_required" {
		t.Errorf("a hold's PreLookup auth_required answered %d %s, want it unchanged", rec.Code, rec.Body)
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
	c.opts["guard"] = httpwire.WithGuard(codesGuard{fixtureGuard{}, []httpserver.ErrorCode{"auth_required", "job_busy"}})
	_, err := c.build()
	if err == nil || !strings.Contains(err.Error(), `"job_busy"`) || strings.Contains(err.Error(), `"auth_required"`) {
		t.Errorf("New = %v; want a refusal naming job_busy alone", err)
	}
}

type codesGuard struct {
	fixtureGuard
	codes []httpserver.ErrorCode
}

func (g codesGuard) Codes(httpwire.Access) []httpserver.ErrorCode { return g.codes }

// Derive refuses a row of the binder's whose own codes hold a PreLookup
// code, so a kept refusal never carries pre_lookup (replay-record "No
// effect", owner ruling 13).
func TestDeriveRefusesARowsOwnPreLookupCode(t *testing.T) {
	tb := fixtureTable(t)
	i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "jobs.start" })
	tb.Endpoints[i].Codes = append(tb.Endpoints[i].Codes, "auth_required")
	_, err := httpwire.Derive(tb, guardCodes)
	if err == nil || !strings.Contains(err.Error(), `"auth_required"`) {
		t.Errorf("Derive = %v; want a refusal naming auth_required", err)
	}
}

// outcome is what an answer says happened, stated apart from the catalog.
type outcome uint8

const (
	readNoSlot     outcome = iota + 1 // no slot read, nothing ran: NoEffect and PreLookup
	slotNoRun                         // reports the slot's or the typed stage's state, nothing ran: NoEffect only
	rowsOwn                           // the row's handler decided it: never PreLookup
	mayHaveRun                        // the request may have run: neither flag
	chainUnflagged                    // a chain code httpserver does not flag NoEffect: neither flag until it does
)

// statedOutcome is each code the refusal drive draws from the binder's rows,
// by replay-record "No effect".
var statedOutcome = map[httpserver.ErrorCode]outcome{
	"method_not_allowed": chainUnflagged, "not_found": chainUnflagged, "upgrade_required": readNoSlot, "account_mismatch": readNoSlot,
	"maintenance": readNoSlot, "accounts_unavailable": readNoSlot, "store_unavailable": readNoSlot,
	"internal_not_run": readNoSlot, "wire_mismatch": readNoSlot, "rate_limited": readNoSlot,
	"cross_origin_refused": readNoSlot, "auth_required": readNoSlot, "auth_forbidden": readNoSlot,
	"person_required": readNoSlot, "auth_recent_auth_required": readNoSlot,
	"idempotency_key_unsupported": readNoSlot, "unsupported_media_type": readNoSlot, "bad_body": readNoSlot,
	"body_too_large": readNoSlot, "if_match_required": readNoSlot, "if_match_invalid": readNoSlot,
	"held_limit": readNoSlot, "idempotency_key_required": readNoSlot, "idempotency_key_invalid": readNoSlot,
	"idempotency_store_full": readNoSlot, "sealing_key_unavailable": readNoSlot,
	"bad_query": slotNoRun, "invalid_path": slotNoRun, "invalid_body": slotNoRun,
	"idempotency_key_reused": slotNoRun, "idempotency_record_expired": slotNoRun, "idempotency_record_stale": slotNoRun,
	"idempotency_credential_changed": slotNoRun, "idempotency_in_flight": slotNoRun,
	"job_missing": rowsOwn, "job_busy": rowsOwn, "stale_version": rowsOwn, "auth_bad_request": rowsOwn,
	"internal_error": mayHaveRun, "outcome_unknown": mayHaveRun, "upload_over_cap": mayHaveRun,
}

// flagProblems lists each drawn code whose catalog flags disagree with its
// stated outcome. NoEffect of httpserver's codes is httpserver's to set;
// this judges the flags httpwire's catalog owns.
func flagProblems(c *httpwire.Catalog, drawn map[httpserver.ErrorCode]bool) []string {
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
		switch {
		case pre != (o == readNoSlot):
			out = append(out, string(code)+": PreLookup disagrees with its outcome")
		case server || o == rowsOwn:
		case noEffect != (o != mayHaveRun):
			out = append(out, string(code)+": NoEffect disagrees with its outcome")
		}
	}
	return out
}

func TestCatalogFlagsFollowEachAnswersOutcome(t *testing.T) {
	drawn := drawAll(t)
	if p := flagProblems(fixtureCatalog(t), drawn); len(p) > 0 {
		t.Errorf("the catalog's flags disagree with the drive: %v", p)
	}
	for code := range drawn {
		if _, server := httpserver.CodeSpecs()[code]; !server && statedOutcome[code] != rowsOwn {
			c := fixtureCatalog(t)
			spec, _ := c.Lookup(code)
			httpwire.SetFlags(c, code, !spec.NoEffect, c.PreLookup(code))
			if len(flagProblems(c, drawn)) == 0 {
				t.Errorf("NoEffect of %q mutated alone passes the check", code)
			}
		}
		c := fixtureCatalog(t)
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
	rec := answer(f, request(http.MethodPost, "/api/archive", "", "Wire-Version", "other"))
	if codeOf(t, rec) != "internal_not_run" {
		t.Errorf("an unflagged wire_mismatch at wire answered %d %s, want internal_not_run", rec.Code, rec.Body)
	}
}
