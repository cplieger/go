package httpwire_test

import (
	"bytes"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// libraryCodes is httpwire's own code set with each status and whether it
// answers without running the row's handler, as replay-record draft 33's
// "The refusals" and "No effect" state them.
var libraryCodes = map[errcode.Code]struct {
	status   int
	noEffect bool
}{
	"bad_body":                       {400, true},
	"bad_query":                      {400, true},
	"bad_header":                     {400, true},
	"body_too_large":                 {413, true},
	"upload_over_cap":                {413, false},
	"unsupported_media_type":         {415, true},
	"cursor_invalid":                 {400, true},
	"if_match_required":              {428, true},
	"if_match_invalid":               {400, true},
	"stale_version":                  {412, true},
	"wire_mismatch":                  {409, true},
	"idempotency_key_invalid":        {400, true},
	"idempotency_key_required":       {400, true},
	"idempotency_key_unsupported":    {400, true},
	"idempotency_key_reused":         {422, true},
	"idempotency_in_flight":          {409, true},
	"idempotency_store_full":         {503, true},
	"upgrade_required":               {400, true},
	"held_limit":                     {429, true},
	"person_required":                {403, true},
	"store_unavailable":              {503, true},
	"store_full":                     {http.StatusInsufficientStorage, true},
	"store_saves_failing":            {http.StatusServiceUnavailable, true},
	"store_damaged":                  {http.StatusServiceUnavailable, true},
	"accounts_unavailable":           {503, true},
	"sealing_key_unavailable":        {503, true},
	"http11_required":                {426, true},
	"outcome_unknown":                {502, false},
	"idempotency_credential_changed": {409, true},
	"internal_not_run":               {500, true},
	"account_mismatch":               {409, true},
	"invalid_body":                   {400, true},
	"invalid_path":                   {404, true},
	"action_unresolved":              {409, true},
}

// TestKeyReusedAsksForACorrectedRequest holds idempotency_key_reused's
// remediation to a corrected resend under the same key, since a new key
// would start a second run (draft-ietf-httpapi-idempotency-key-header-09
// section 2.7).
func TestKeyReusedAsksForACorrectedRequest(t *testing.T) {
	want := "This key was used for a different request, or by this program before it was updated. Read what the first request did; then correct the request and resend it under its own key, or use a new key only for a different action."
	if got, _ := newCatalog(t).Lookup("idempotency_key_reused"); got.Remediation != want {
		t.Errorf("remediation = %q, want %q", got.Remediation, want)
	}
}

// The key-state codes only a Keyed row answers name what the client does
// next (simplify build delta, "Endpoint.Result" and "Catalog").
func TestKeyedRemediations(t *testing.T) {
	for code, want := range map[errcode.Code]string{
		"idempotency_credential_changed": "This key's request was made under an earlier sign-in and was answered there. Check whether the action happened before doing it again.",
		"idempotency_store_full":         "Retry after earlier requests on this account finish.",
	} {
		t.Run(string(code), func(t *testing.T) {
			if got, _ := newCatalog(t).Lookup(code); got.Remediation != want {
				t.Errorf("remediation = %q, want %q", got.Remediation, want)
			}
		})
	}
}

// TestHeldLimitNamesStreams holds held_limit's remediation to both things
// an app's cap may count, since a guard refuses with it past its open
// streams' cap and a hold past its held requests'.
func TestHeldLimitNamesStreams(t *testing.T) {
	want := "Wait for an open request or stream to end, then retry."
	if got, _ := newCatalog(t).Lookup("held_limit"); got.Remediation != want {
		t.Errorf("remediation = %q, want %q", got.Remediation, want)
	}
}

// TestOutcomeUnknownIsTheLibrarysCode holds outcome_unknown to its spec: 502,
// not NoEffect, with method-neutral default words an app may replace, since
// an unkeyed write answers it too.
func TestOutcomeUnknownIsTheLibrarysCode(t *testing.T) {
	want := errcode.Spec{Status: http.StatusBadGateway, Remediation: "The request may have run. Read its result before you send it again."}
	if got, ok := newCatalog(t).Lookup("outcome_unknown"); !ok || got != want {
		t.Errorf("Lookup = %+v, %v; want %+v", got, ok, want)
	}
	words := "Check the arr's queue or history before retrying; the command may have run."
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{"outcome_unknown": {Status: http.StatusBadGateway, Remediation: words}})
	if got, _ := c.Lookup("outcome_unknown"); got.Remediation != words || got.Status != http.StatusBadGateway {
		t.Errorf("Lookup = %+v; want 502 with the app's words", got)
	}
}

func TestNewCatalogHoldsLibraryAndServerCodes(t *testing.T) {
	c := newCatalog(t)
	for code, want := range libraryCodes {
		t.Run(string(code), func(t *testing.T) {
			got, ok := c.Lookup(code)
			if !ok {
				t.Fatalf("Lookup(%q) found nothing", code)
			}
			if got.Status != want.status || got.NoEffect != want.noEffect {
				t.Errorf("Lookup(%q) = status %d, NoEffect %v; want %d, %v", code, got.Status, got.NoEffect, want.status, want.noEffect)
			}
			if got.Remediation == "" {
				t.Errorf("Lookup(%q) has no default remediation", code)
			}
		})
	}
	for code, want := range httpserver.CodeSpecs() {
		t.Run("server_"+string(code), func(t *testing.T) {
			if _, mine := libraryCodes[code]; mine {
				t.Fatalf("%q is owned by both httpserver and httpwire", code)
			}
			got, ok := c.Lookup(code)
			if code == "internal_error" {
				// httpwire gives it its own words (TestInternalErrorDoesNotAskForARetry).
				want.Remediation = got.Remediation
			}
			if !ok || got != want {
				t.Errorf("Lookup(%q) = %+v, %v; want httpserver's %+v", code, got, ok, want)
			}
		})
	}
	t.Run("no_substitute_code", func(t *testing.T) {
		if _, ok := c.Lookup(httpserver.InvalidErrorCode); ok {
			t.Errorf("the catalog holds %q", httpserver.InvalidErrorCode)
		}
	})
}

// TestNewCatalogRefusals holds NewCatalog to one refusal per rule of a
// catalog entry.
// Built-in statuses and flags come from libraryCodes above and
// httpserver.CodeSpecs.
func TestNewCatalogRefusals(t *testing.T) {
	good := httpwire.Spec{Status: http.StatusBadGateway, Remediation: "Check the Sonarr connection in Settings."}
	with := func(f func(*httpwire.Spec)) httpwire.Spec {
		s := good
		f(&s)
		return s
	}
	rate := httpserver.CodeSpecs()["rate_limited"]
	cases := []struct {
		name string
		code errcode.Code
		spec httpwire.Spec
	}{
		{"library_code_status", "stale_version", httpwire.Spec{Status: http.StatusConflict, Remediation: good.Remediation, NoEffect: true}},
		{"library_code_no_effect", "stale_version", httpwire.Spec{Status: http.StatusPreconditionFailed, Remediation: good.Remediation}},
		{"library_code_pre_lookup", "stale_version", httpwire.Spec{Status: http.StatusPreconditionFailed, Remediation: good.Remediation, NoEffect: true, PreLookup: true}},
		{"server_code_status", "not_found", httpwire.Spec{Status: http.StatusGone, Remediation: good.Remediation}},
		{"server_code_pre_lookup", "rate_limited", httpwire.Spec{Status: rate.Status, Remediation: rate.Remediation, NoEffect: rate.NoEffect}},
		{"empty_code", "", good},
		{"capital", "Arr_refused", good},
		{"hyphen", "arr-refused", good},
		{"substitute_code", httpserver.InvalidErrorCode, good},
		{"code_over_cap", errcode.Code(strings.Repeat("a", 4097)), good},
		{"status_below_400", "arr_refused", with(func(s *httpwire.Spec) { s.Status = 399 })},
		{"status_above_599", "arr_refused", with(func(s *httpwire.Spec) { s.Status = 600 })},
		{"empty_remediation", "arr_refused", with(func(s *httpwire.Spec) { s.Remediation = "" })},
		{"remediation_two_lines", "arr_refused", with(func(s *httpwire.Spec) { s.Remediation = "Check it.\nThen retry." })},
		{"remediation_control", "arr_refused", with(func(s *httpwire.Spec) { s.Remediation = "Check \x1b[31mit." })},
		{"remediation_bidi_override", "arr_refused", with(func(s *httpwire.Spec) { s.Remediation = "Check\u202e it." })},
		{"remediation_invalid_utf8", "arr_refused", with(func(s *httpwire.Spec) { s.Remediation = "Check \xffit." })},
		{"remediation_over_cap", "arr_refused", with(func(s *httpwire.Spec) { s.Remediation = strings.Repeat("a", 4097) })},
		{"a_429_without_a_wait", "arr_busy", with(func(s *httpwire.Spec) { s.Status = http.StatusTooManyRequests })},
		{"detail_not_a_struct", "arr_refused", with(func(s *httpwire.Spec) { s.Detail = reflect.TypeFor[string]() })},
		{"detail_pointer_to_struct", "arr_refused", with(func(s *httpwire.Spec) { s.Detail = reflect.TypeFor[*queueDetail]() })},
		{"detail_interface", "arr_refused", with(func(s *httpwire.Spec) { s.Detail = reflect.TypeFor[any]() })},
		{"detail_on_internal_error", "internal_error", httpwire.Spec{Status: http.StatusInternalServerError, Remediation: httpserver.CodeSpecs()["internal_error"].Remediation, Detail: reflect.TypeFor[queueDetail]()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{tc.code: tc.spec, "arr_fine": good})
			if err == nil {
				t.Fatalf("NewCatalog(%q: %+v) = nil error; want a refusal", tc.code, tc.spec)
			}
			if c != nil {
				t.Errorf("a refused NewCatalog answered a catalog")
			}
			if len(tc.code) <= 64 && !strings.Contains(err.Error(), strconv.Quote(string(tc.code))) {
				t.Errorf("error %q does not name %q", err, tc.code)
			}
		})
	}
	t.Run("every_refusal_named", func(t *testing.T) {
		_, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"Bad_one": good, "bad_two": {Status: 200, Remediation: "x"}})
		if err == nil || !strings.Contains(err.Error(), `"Bad_one"`) || !strings.Contains(err.Error(), `"bad_two"`) {
			t.Errorf("NewCatalog = %v; want both bad codes named", err)
		}
	})
}

// TestNewCatalogTakesEntries holds what an app may give NewCatalog: its own
// codes whole, and its words or detail type for a built-in code, whose
// status and flags stay.
func TestNewCatalogTakesEntries(t *testing.T) {
	own := httpwire.Spec{Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true, PreLookup: true, Detail: reflect.TypeFor[queueDetail]()}
	stale := httpwire.Spec{Status: http.StatusPreconditionFailed, Remediation: "Ask the admin of this server.", NoEffect: true}
	notFound := httpserver.CodeSpecs()["not_found"]
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"auth_required": own,
		"stale_version": stale,
		"not_found":     {Status: notFound.Status, Remediation: notFound.Remediation, NoEffect: notFound.NoEffect, Detail: reflect.TypeFor[queueDetail]()},
	})
	for _, tc := range []struct {
		code   errcode.Code
		want   errcode.Spec
		pre    bool
		detail reflect.Type
	}{
		{"auth_required", errcode.Spec{Status: own.Status, Remediation: own.Remediation, NoEffect: true}, true, own.Detail},
		{"stale_version", errcode.Spec{Status: stale.Status, Remediation: stale.Remediation, NoEffect: true}, false, nil},
		{"not_found", notFound, false, own.Detail},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			if got, ok := c.Lookup(tc.code); !ok || got != tc.want {
				t.Errorf("Lookup = %+v, %v; want %+v", got, ok, tc.want)
			}
			if got := c.PreLookup(tc.code); got != tc.pre {
				t.Errorf("PreLookup = %v; want %v", got, tc.pre)
			}
			if got, ok := c.Detail(tc.code); got != tc.detail || ok != (tc.detail != nil) {
				t.Errorf("Detail = %v, %v; want %v", got, ok, tc.detail)
			}
		})
	}
}

// Entries a library's or an app's code set gives NewCatalog.
var (
	arrSpec   = httpwire.Spec{Status: http.StatusBadGateway, Remediation: "Check the Sonarr connection in Settings."}
	queueSpec = httpwire.Spec{Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true}
	staleSpec = httpwire.Spec{Status: http.StatusPreconditionFailed, Remediation: "Reload the row, then save again.", NoEffect: true}
	nfSpec    = httpwire.Spec{Status: http.StatusNotFound, Remediation: "No such row.", NoEffect: httpserver.CodeSpecs()["not_found"].NoEffect}
)

// TestNewCatalogRefusesASharedCode holds NewCatalog to refusing a code two
// of its sets give, equal specs and built-in codes included, naming the code
// and both positions in the one joined error.
func TestNewCatalogRefusesASharedCode(t *testing.T) {
	type set = map[errcode.Code]httpwire.Spec
	for _, tc := range []struct {
		name  string
		sets  []set
		named []string
	}{
		{"equal_specs", []set{{"arr_refused": arrSpec}, {"arr_refused": arrSpec}}, []string{`"arr_refused"`, "sets[0]", "sets[1]"}},
		{"a_built_in_code", []set{{"not_found": nfSpec}, {"queue_full": queueSpec}, {"not_found": nfSpec}}, []string{`"not_found"`, "sets[0]", "sets[2]"}},
		{"beside_another_refusal", []set{{"arr_refused": arrSpec}, {"bad_status": {Status: 200, Remediation: "x"}}, {"arr_refused": arrSpec}}, []string{`"arr_refused"`, "sets[0]", "sets[2]", `"bad_status"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := httpwire.NewCatalog(tc.sets...)
			if err == nil || c != nil {
				t.Fatalf("NewCatalog = %v, %v; want a refusal and no catalog", c, err)
			}
			for _, s := range tc.named {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q does not name %s", err, s)
				}
			}
		})
	}
}

// TestNewCatalogBuildsFromSets holds what disjoint sets give: one catalog
// holding every set's entries, a set's own words for a built-in code kept.
func TestNewCatalogBuildsFromSets(t *testing.T) {
	type set = map[errcode.Code]httpwire.Spec
	for _, tc := range []struct {
		name string
		sets []set
		want map[errcode.Code]string
	}{
		{
			"three_disjoint_sets",
			[]set{{"arr_refused": arrSpec}, {"queue_full": queueSpec}, {"not_found": nfSpec}},
			map[errcode.Code]string{"arr_refused": arrSpec.Remediation, "queue_full": queueSpec.Remediation, "not_found": nfSpec.Remediation},
		},
		{
			"a_set_restates_a_built_in_remediation",
			[]set{{"arr_refused": arrSpec}, {"stale_version": staleSpec}},
			map[errcode.Code]string{"arr_refused": arrSpec.Remediation, "stale_version": staleSpec.Remediation},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := httpwire.NewCatalog(tc.sets...)
			if err != nil {
				t.Fatal(err)
			}
			for code, words := range tc.want {
				if got, ok := c.Lookup(code); !ok || got.Remediation != words {
					t.Errorf("Lookup(%q) = %+v, %v; want remediation %q", code, got, ok, words)
				}
			}
		})
	}
}

// writeOne answers e through a fresh catalog and returns the recorder and the
// decoded body.
func writeOne(t *testing.T, c *httpwire.Catalog, r *http.Request, e *httpwire.Error) (*httptest.ResponseRecorder, httpwire.Envelope) {
	t.Helper()
	rec := httptest.NewRecorder()
	c.WriteError(rec, r, e)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("DecodeEnvelope(%s) = %v", rec.Body.Bytes(), err)
	}
	return rec, env
}

func requestWithID(t *testing.T, id string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/rows", http.NoBody)
	return r.WithContext(httpserver.WithRequestID(r.Context(), id))
}

func TestWriteError(t *testing.T) {
	t.Run("catalog_status_and_words", func(t *testing.T) {
		c := newCatalog(t)
		rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: "stale_version", Message: "Another tab saved this row first.", Reason: "row_changed"})
		spec, _ := c.Lookup("stale_version")
		if rec.Code != spec.Status {
			t.Errorf("status = %d; want %d", rec.Code, spec.Status)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		want := httpwire.Envelope{Code: "stale_version", Message: "Another tab saved this row first.", Remediation: spec.Remediation, Reason: "row_changed", RequestID: "req-1"}
		if !envelopeEqual(env, want) {
			t.Errorf("envelope = %+v; want %+v", env, want)
		}
		if got := rec.Header().Get(httpserver.HeaderRequestID); got != "req-1" {
			t.Errorf("%s = %q; want req-1", httpserver.HeaderRequestID, got)
		}
	})
	t.Run("keeps_caller_headers", func(t *testing.T) {
		c := newCatalog(t)
		rec := httptest.NewRecorder()
		rec.Header().Set("WWW-Authenticate", `Bearer realm="app"`)
		rec.Header().Set("Cache-Control", "no-store")
		c.WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "person_required", Message: "Sign in."})
		if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="app"` {
			t.Errorf("WWW-Authenticate = %q; want the caller's challenge", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q; want the caller's no-store", got)
		}
	})
	for _, tc := range []struct {
		after  time.Duration
		header string
		ms     int64
	}{
		{1500 * time.Millisecond, "2", 1500},
		{time.Nanosecond, "1", 1},
		{5 * time.Second, "5", 5000},
		{1001 * time.Microsecond, "1", 2},
	} {
		t.Run("retry_after_"+tc.after.String(), func(t *testing.T) {
			rec, env := writeOne(t, newCatalog(t), requestWithID(t, "req-1"), &httpwire.Error{Code: "rate_limited", Message: "Slow down.", RetryAfter: tc.after})
			if got := rec.Header().Get("Retry-After"); got != tc.header {
				t.Errorf("Retry-After = %q; want %q", got, tc.header)
			}
			if env.RetryAfterMS != tc.ms {
				t.Errorf("retry_after_ms = %d; want %d", env.RetryAfterMS, tc.ms)
			}
		})
	}
	t.Run("an_unset_or_negative_wait_carries_the_codes_default", func(t *testing.T) {
		for _, d := range []time.Duration{0, -time.Second} {
			rec, env := writeOne(t, newCatalog(t), requestWithID(t, "req-1"), &httpwire.Error{Code: "rate_limited", Message: "Slow down.", RetryAfter: d})
			if got := rec.Header()["Retry-After"]; !slices.Equal(got, []string{"1"}) || env.RetryAfterMS != 1000 {
				t.Errorf("RetryAfter %v wrote Retry-After %q and retry_after_ms %d, want rate_limited's 1 s", d, got, env.RetryAfterMS)
			}
		}
	})
	t.Run("internal_error_says_internal_error", func(t *testing.T) {
		rec, env := writeOne(t, newCatalog(t), requestWithID(t, "req-1"), &httpwire.Error{Code: "internal_error", Message: "open /var/lib/app/store.db: permission denied", Reason: "disk"})
		if rec.Code != 500 || env.Message != "internal error" || env.Reason != "" {
			t.Errorf("internal_error answered %d %+v; want 500 with the message \"internal error\" and no reason", rec.Code, env)
		}
	})
	t.Run("fields_capped_at_100", func(t *testing.T) {
		fields := make([]errcode.Field, 150)
		for i := range fields {
			fields[i] = errcode.Field{Path: "items[" + strconv.Itoa(i) + "]", Code: errcode.FieldRequired}
		}
		_, env := writeOne(t, newCatalog(t), requestWithID(t, "req-1"), &httpwire.Error{Code: "bad_body", Message: "Fix the body.", Fields: fields})
		if len(env.Fields) != 100 {
			t.Fatalf("wrote %d fields; want the first 100", len(env.Fields))
		}
		if env.Fields[99].Path != "items[99]" {
			t.Errorf("wrote %d fields; want the first 100", len(env.Fields))
		}
	})
	t.Run("long_and_invalid_text_capped", func(t *testing.T) {
		long := strings.Repeat("\xff", 5000)
		_, env := writeOne(t, newCatalog(t), requestWithID(t, "req-1"), &httpwire.Error{Code: "bad_body", Message: long})
		if len(env.Message) > 4096 || !utf8.ValidString(env.Message) {
			t.Errorf("message is %d bytes, valid UTF-8 %v; want at most 4096 valid bytes", len(env.Message), utf8.ValidString(env.Message))
		}
	})
	t.Run("request_id_fresh_without_one", func(t *testing.T) {
		for name, r := range map[string]*http.Request{
			"no_id":       httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/rows", http.NoBody),
			"nil_request": nil,
			"invalid_id":  requestWithID(t, "bad id\n"),
		} {
			t.Run(name, func(t *testing.T) {
				rec, env := writeOne(t, newCatalog(t), r, &httpwire.Error{Code: "not_found", Message: "No such row."})
				if !httpserver.ValidRequestID(env.RequestID) {
					t.Errorf("request_id = %q; want a fresh valid id", env.RequestID)
				}
				if got := rec.Header().Get(httpserver.HeaderRequestID); got != env.RequestID {
					t.Errorf("%s = %q; want the body's %q", httpserver.HeaderRequestID, got, env.RequestID)
				}
			})
		}
	})
	t.Run("request_id_from_response_header", func(t *testing.T) {
		for spelling, key := range map[string]string{"canonical": httpserver.HeaderRequestID, "lowercase": strings.ToLower(httpserver.HeaderRequestID)} {
			t.Run(spelling, func(t *testing.T) {
				rec := httptest.NewRecorder()
				rec.Header()[key] = []string{"set-upstream"}
				newCatalog(t).WriteError(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody), &httpwire.Error{Code: "not_found"})
				env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
				if err != nil || env.RequestID != "set-upstream" || rec.Header().Get(httpserver.HeaderRequestID) != "set-upstream" {
					t.Errorf("request_id = %q, %v, header %q; want the response header's set-upstream on both", env.RequestID, err, rec.Header().Get(httpserver.HeaderRequestID))
				}
			})
		}
	})
	t.Run("request_id_context_wins_over_header", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rec.Header().Set(httpserver.HeaderRequestID, "stale")
		newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "not_found"})
		env, _ := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if env.RequestID != "req-1" || rec.Header().Get(httpserver.HeaderRequestID) != "req-1" {
			t.Errorf("body %q, header %q; want req-1 on both", env.RequestID, rec.Header().Get(httpserver.HeaderRequestID))
		}
	})
}

func TestRequestIDGenerator(t *testing.T) {
	rec := httptest.NewRecorder()
	newCatalog(t).WriteError(rec, nil, &httpwire.Error{Code: "not_found"})
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	id := env.RequestID
	if !httpserver.ValidRequestID(id) || len(id) != len(httpserver.NewRequestID()) || strings.Trim(id, "0123456789abcdef") != "" {
		t.Errorf("fresh request id %q, want one httpserver.NewRequestID writes", id)
	}
}

// TestWriteErrorUsesLogger swaps slog's default, so it is not parallel.
func TestWriteErrorUsesLogger(t *testing.T) {
	api, sink := errorAPI(t, &httpwire.Error{Code: "job_missing", Message: "gone", Reason: "Not A Code"})
	def := &logSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(def))
	t.Cleanup(func() { slog.SetDefault(prev) })
	if rec := serve(api, http.MethodGet, "/api/jobs/abc", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("answered %d %s, want 404", rec.Code, rec.Body)
	}
	if !sink.has("ERROR", "reason_bytes=10") {
		t.Errorf("WithLogger's handler heard %v, want the reason's wiring-bug line", sink.all())
	}
	if lines := def.all(); len(lines) != 0 {
		t.Errorf("slog's default heard %v, want nothing", lines)
	}
}

// TestWriteErrorWiringBugsLogToDefault swaps slog's default, so it is not
// parallel.
func TestWriteErrorWiringBugsLogToDefault(t *testing.T) {
	c := newCatalog(t)
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cases := []struct {
		name  string
		e     *httpwire.Error
		code  errcode.Code
		log   string
		check func(t *testing.T, env httpwire.Envelope)
	}{
		{"unlisted_code", &httpwire.Error{Code: "no_such_code", Message: "x"}, "internal_error", "code_bytes=12", func(t *testing.T, env httpwire.Envelope) {
			if env.Message != "internal error" {
				t.Errorf("message = %q", env.Message)
			}
		}},
		{"nil_error", nil, "internal_error", "httpwire.refusal.nil", func(t *testing.T, env httpwire.Envelope) {
			if env.Message != "internal error" {
				t.Errorf("message = %q", env.Message)
			}
		}},
		{"bad_reason", &httpwire.Error{Code: "stale_version", Message: "x", Reason: "Not A Code"}, "stale_version", "reason_bytes=10", func(t *testing.T, env httpwire.Envelope) {
			if env.Reason != "" {
				t.Errorf("reason = %q; want it dropped", env.Reason)
			}
		}},
		{"reason_over_cap", &httpwire.Error{Code: "stale_version", Message: "x", Reason: strings.Repeat("a", 65)}, "stale_version", "httpwire.refusal.reason_dropped", func(t *testing.T, env httpwire.Envelope) {
			if env.Reason != "" {
				t.Errorf("reason = %q; want it dropped", env.Reason)
			}
		}},
		{"negative_retry_after", &httpwire.Error{Code: "store_unavailable", Message: "x", RetryAfter: -time.Second}, "store_unavailable", "httpwire.refusal.wait_negative", func(t *testing.T, env httpwire.Envelope) {
			if env.RetryAfterMS != 5000 {
				t.Errorf("retry_after_ms = %d; want store_unavailable's 5000", env.RetryAfterMS)
			}
		}},
		{"bad_upstream_service", &httpwire.Error{Code: "stale_version", Message: "x", Upstream: &httpwire.Upstream{Service: "Sonarr", Status: 401}}, "stale_version", "service_bytes=6", func(t *testing.T, env httpwire.Envelope) {
			if env.Upstream != nil {
				t.Errorf("upstream = %+v; want it dropped", env.Upstream)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf.Reset()
			_, env := writeOne(t, c, requestWithID(t, "req-1"), tc.e)
			if env.Code != tc.code {
				t.Errorf("code = %q; want %q", env.Code, tc.code)
			}
			tc.check(t, env)
			line := buf.String()
			if !strings.Contains(line, "level=ERROR") || !strings.Contains(line, tc.log) {
				t.Errorf("log = %q; want an ERROR line naming %q", line, tc.log)
			}
		})
	}
}

// A guard code may be PreLookup without NoEffect, such as a refusal that
// still counts the request: PreLookup says where it is answered, NoEffect
// what its paths did.
func TestNewCatalogTakesAPreLookupCodeWithAnEffect(t *testing.T) {
	c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"ping_refused": {Status: http.StatusForbidden, Remediation: "Use a token this ping accepts.", PreLookup: true},
	})
	if err != nil {
		t.Fatalf("NewCatalog = %v, want a PreLookup 403 without NoEffect taken", err)
	}
	spec, _ := c.Lookup("ping_refused")
	if !c.PreLookup("ping_refused") || spec.NoEffect {
		t.Errorf("PreLookup %v, NoEffect %v; want true and false", c.PreLookup("ping_refused"), spec.NoEffect)
	}
}

// A listener writer's own Retry-After, a rate limiter's time to its next
// token, is the refusal's wait; with none, or a time that is over, the code's
// default goes out.
func TestListenerResponderKeepsTheWritersWait(t *testing.T) {
	respond := httpwire.ListenerResponder(newCatalog(t))
	for name, tc := range map[string]struct {
		set, header string
		ms          int64
	}{
		"the limiter's 7 s":             {"7", "7", 7000},
		"padded":                        {" 7\t", "7", 7000},
		"none takes rate_limited's 1 s": {"", "1", 1000},
		"zero takes the default":        {"0", "1", 1000},
		"two values take the default":   {"7|9", "1", 1000},
		"a date that is over":           {"Fri, 18 Dec 2026 22:00:00 GMT", "1", 1000},
		"the largest whole-second wait": {"9223372036", "9223372036", 9223372036000},
		"one past time.Duration":        {"9223372037", "1", 1000},
		"one that would wrap":           {"18446744075", "1", 1000},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if tc.set != "" {
				rec.Header()["Retry-After"] = strings.Split(tc.set, "|")
			}
			respond(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil), http.StatusTooManyRequests, "rate_limited", "slow down")
			env := envelopeOf(t, rec)
			if got := rec.Header().Values("Retry-After"); !slices.Equal(got, []string{tc.header}) || env.RetryAfterMS != tc.ms {
				t.Errorf("Retry-After %q, retry_after_ms %d; want %q and %d", got, env.RetryAfterMS, tc.header, tc.ms)
			}
		})
	}
}

func TestListenerResponderReadsADate(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Retry-After", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
	httpwire.ListenerResponder(newCatalog(t))(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil), http.StatusTooManyRequests, "rate_limited", "slow down")
	if got, ms := rec.Header().Get("Retry-After"), envelopeOf(t, rec).RetryAfterMS; ms < 3_500_000 || ms > 3_600_000 || len(got) != 4 {
		t.Errorf("Retry-After %q, retry_after_ms %d, want about an hour in both", got, ms)
	}
}

// What was set for a refusal goes with it when another one takes its place.
func TestAReplacedRefusalLeavesNoChallengeAndNoWait(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("WWW-Authenticate", `Bearer realm="app"`)
	rec.Header().Set("Retry-After", "7")
	newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "person_required", Message: "Sign in.", Detail: struct{ A int }{1}})
	if env := envelopeOf(t, rec); env.Code != "internal_error" || rec.Header().Get("WWW-Authenticate") != "" || rec.Header().Get("Retry-After") != "" || env.RetryAfterMS != 0 {
		t.Errorf("%d %s with the header %v, want internal_error alone", rec.Code, env.Code, rec.Header())
	}
}

// A listener's responder answers the catalog's status and words for a
// code, whatever status its caller passes.
func TestListenerResponderAnswersTheCatalogs(t *testing.T) {
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"host_not_allowed": builtinSpec("host_not_allowed", "Open the app at its configured address.", nil),
	})
	respond := httpwire.ListenerResponder(c)
	t.Run("catalog_status_and_words", func(t *testing.T) {
		rec := httptest.NewRecorder()
		respond(rec, requestWithID(t, "req-1"), http.StatusTeapot, "host_not_allowed", "This host is not served.")
		env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		want := httpwire.Envelope{Code: "host_not_allowed", Message: "This host is not served.", Remediation: "Open the app at its configured address.", RequestID: "req-1"}
		if rec.Code != http.StatusForbidden || !envelopeEqual(env, want) {
			t.Errorf("answered %d %+v; want 403 %+v", rec.Code, env, want)
		}
	})
	t.Run("missing_code_is_internal_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		respond(rec, requestWithID(t, "req-1"), http.StatusBadRequest, "no_such_code", "x")
		env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if err != nil || rec.Code != 500 || env.Code != "internal_error" {
			t.Errorf("answered %d %+v, %v; want 500 internal_error", rec.Code, env, err)
		}
	})
}

// internal_error is answered when a handler may have acted, so its words
// never ask for a plain retry, while internal_not_run, which ran nothing,
// does.
func TestInternalErrorDoesNotAskForARetry(t *testing.T) {
	c := newCatalog(t)
	internal, _ := c.Lookup("internal_error")
	notRun, _ := c.Lookup("internal_not_run")
	if strings.HasPrefix(internal.Remediation, "Retry") || !strings.Contains(internal.Remediation, "before") {
		t.Errorf("internal_error's remediation %q asks for a retry, want a check of the result first", internal.Remediation)
	}
	if !strings.Contains(notRun.Remediation, "Retry") {
		t.Errorf("internal_not_run's remediation %q, want a retry", notRun.Remediation)
	}
}

// A Retry-After that was set in front goes when the refusal has no wait, since
// the envelope would say none.
func TestWriteErrorSendsEachFieldOnce(t *testing.T) {
	c := newCatalog(t)
	const canon = "X-Request-Id"
	type ids = map[string][]string
	for _, tc := range []struct {
		name   string
		ids    ids
		wantID string // "" for a fresh id
	}{
		{"no id", nil, ""},
		{"a lowercase id", ids{"x-request-id": {"req-low"}}, "req-low"},
		{"a repeated canonical id", ids{canon: {"req-set", "req-set"}}, "req-set"},
		{"a canonical id beside an invalid spelling", ids{canon: {"req-set"}, "x-request-id": {"bad id!"}}, "req-set"},
		{"a canonical id beside another valid spelling", ids{canon: {"req-set"}, "x-request-id": {"req-low"}}, ""},
		{"an invalid canonical id beside a valid spelling", ids{canon: {"bad id!"}, "x-request-id": {"req-low"}}, "req-low"},
		{"two canonical ids", ids{canon: {"req-one", "req-two"}}, ""},
		{"two canonical ids beside a valid spelling", ids{canon: {"req-one", "req-two"}, "x-request-id": {"req-low"}}, ""},
		{"two spellings that differ", ids{"x-request-id": {"req-one"}, "X-REQUEST-ID": {"req-two"}}, ""},
		{"a key folding to the field only outside ASCII", ids{"X-Requeſt-Id": {"req-long-s"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h := rec.Header()
			h["content-type"] = []string{"text/plain"}
			h["content-length"] = []string{"99"}
			h["cache-control"] = []string{"public"}
			h["x-content-type-options"] = []string{"nosniff"}
			h.Set("Retry-After", "7")
			h["Trailer"] = []string{"X-Request-Id, X-Other", "cache-control", "X-Keep\u00a0"}
			h["trailer"] = []string{"x-request-id, Content-Type, X-Late"}
			h[http.TrailerPrefix+canon] = []string{"late"}
			h[http.TrailerPrefix+"x-request-id"] = []string{"late"}
			h[http.TrailerPrefix+"Cache-Control"] = []string{"public"}
			h[http.TrailerPrefix+"Content-Type"] = []string{"text/plain"}
			h[http.TrailerPrefix+"content-length"] = []string{"9"}
			h[http.TrailerPrefix+"X-Other"] = []string{"other"}
			h.Set("X-App", "kept")
			maps.Copy(h, tc.ids)
			c.WriteError(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/probe", nil), &httpwire.Error{Code: httpwire.CodeLoopbackOnly, Message: "loopback only"})
			env := envelopeOf(t, rec)
			if tc.wantID != "" && env.RequestID != tc.wantID || tc.wantID == "" && slices.Contains(slices.Concat(slices.Collect(maps.Values(tc.ids))...), env.RequestID) {
				t.Errorf("request_id %q, want %q (or a fresh one for \"\")", env.RequestID, tc.wantID)
			}
			want := http.Header{
				"Content-Type":           {"application/json"},
				"X-Content-Type-Options": {"nosniff"},
				canon:                    {env.RequestID},
				"Cache-Control":          {"no-store"},
				"X-App":                  {"kept"},
			}
			for k, vs := range tc.ids {
				if http.CanonicalHeaderKey(k) != canon {
					want[k] = vs
				}
			}
			res := rec.Result()
			if !maps.EqualFunc(res.Header, want, slices.Equal) {
				t.Errorf("sent the header %q, want %q", res.Header, want)
			}
			if len(res.Trailer) != 0 {
				t.Errorf("trailers %q, want none", res.Trailer)
			}
		})
	}
}

// A handler that writes its refusal through another API's catalog gets the
// judgement and the words of the API that serves the call: that catalog's
// flags, status and remediation count for nothing.
func TestTheServingAPIsCatalogJudgesARefusal(t *testing.T) {
	theirs := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"shared_after":  {Status: http.StatusGone, Remediation: "Theirs.", PreLookup: true, NoEffect: true},
		"shared_before": {Status: http.StatusConflict, Remediation: "Theirs."},
		"only_theirs":   {Status: http.StatusConflict, Remediation: "Theirs."},
	})
	for name, tc := range map[string]struct {
		code, want  errcode.Code
		status      int
		remediation string
	}{
		"a code the row may answer":                  {"shared_after", "shared_after", http.StatusConflict, "Ours."},
		"a code only the guard answers here":         {"shared_before", "internal_error", http.StatusInternalServerError, ""},
		"a code this API's catalog does not hold":    {"only_theirs", "internal_error", http.StatusInternalServerError, ""},
		"a code of httpwire's, the same in each one": {"not_found", "not_found", http.StatusNotFound, ""},
	} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, func(tb *httpwire.Table) {
				tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{
					"shared_after":  {Status: http.StatusConflict, Remediation: "Ours."},
					"shared_before": {Status: http.StatusConflict, Remediation: "Ours.", PreLookup: true, NoEffect: true},
				})
			}, func(w http.ResponseWriter, r *http.Request) {
				theirs.WriteError(w, r, &httpwire.Error{Code: tc.code, Message: "refused"})
			})
			rec := answer(api, request(http.MethodPost, "/api/archive/export", ""))
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.want || tc.remediation != "" && env.Remediation != tc.remediation {
				t.Errorf("answered %d %s, want %d %s with the remediation %q", rec.Code, rec.Body, tc.status, tc.want, tc.remediation)
			}
		})
	}
}

// A delay of WriteError's own replaces every key naming Retry-After, and
// no trailer carries one.
func TestWriteErrorOwnsRetryAfterWithADelay(t *testing.T) {
	rec := httptest.NewRecorder()
	h := rec.Header()
	h.Set("Retry-After", "60")
	h["retry-after"] = []string{"60"}
	h["Trailer"] = []string{"Retry-After"}
	h[http.TrailerPrefix+"retry-after"] = []string{"60"}
	newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "rate_limited", Message: "Slow down.", RetryAfter: 2 * time.Second})
	res := rec.Result()
	var got []string
	for k, vs := range res.Header {
		if name, _ := strings.CutPrefix(k, http.TrailerPrefix); http.CanonicalHeaderKey(name) == "Retry-After" {
			got = append(got, k+": "+strings.Join(vs, ", "))
		}
	}
	if !slices.Equal(got, []string{"Retry-After: 2"}) || len(res.Header["Trailer"]) != 0 || len(res.Trailer) != 0 {
		t.Errorf("sent %q, Trailer %q and trailers %q, want Retry-After: 2 alone", got, res.Header["Trailer"], res.Trailer)
	}
}
