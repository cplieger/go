package httpwiretest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

type thingOffers struct {
	Merge httpwire.Offer[httpwire.None] `offer:"pulls.merge"`
	Close httpwire.Offer[httpwire.None] `offer:"pulls.close"`
}

// A blocked offer is held to its call's own refusal, code and reason, and an
// open one is never served.
func TestOffersHoldsABlockedCallToItsRefusal(t *testing.T) {
	refuse := func(code errcode.Code, reason, detail string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/pulls.merge" {
				t.Errorf("served %s, want only the blocked call", r.URL.Path)
			}
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(httpwire.Envelope{Code: code, Reason: reason, Message: "No.", Remediation: "Wait.", RequestID: "r", Detail: json.RawMessage(detail)})
		})
	}
	merges := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"merged":true}`)) })
	request := func(call string) *http.Request { return httptest.NewRequest(http.MethodPost, "/"+call, http.NoBody) }
	blocked := `[{"call":"pulls.merge","blocked":"repo_archived","reason":"by_owner","detail":{"since":1}},{"call":"pulls.close"}]`
	for name, tc := range map[string]struct {
		api     http.Handler
		request func(string) *http.Request
		offers  string
		want    string
	}{
		"the same refusal":              {refuse("repo_archived", "by_owner", `{ "since": 1 }`), request, blocked, ""},
		"another code":                  {refuse("checks_red", "by_owner", `{"since":1}`), request, blocked, `answers 409 with "checks_red"`},
		"another reason":                {refuse("repo_archived", "", `{"since":1}`), request, blocked, `reason ""`},
		"another detail":                {refuse("repo_archived", "by_owner", `{"since":2}`), request, blocked, `detail {"since":2}`},
		"a call that acts":              {merges, request, blocked, `answers 200 with ""`},
		"no request for it":             {merges, func(string) *http.Request { return nil }, blocked, "no request to hold it to"},
		"one that only ends later":      {merges, func(string) *http.Request { return nil }, `[{"call":"pulls.merge","blocked":"repo_archived","blocked_from":"2026-12-27T14:15:00Z"}]`, ""},
		"offers that were never filled": {merges, request, "", "never filled"},
	} {
		var offers httpwire.Offers[thingOffers]
		if tc.offers != "" {
			if err := json.Unmarshal([]byte(tc.offers), &offers); err != nil {
				t.Fatal(err)
			}
		}
		rec := &recorder{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			httpwiretest.Offers(rec, tc.api, offers, tc.request)
		}()
		<-done
		if got := strings.Join(rec.failures, "\n"); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: failed with %q, want %q", name, got, tc.want)
		}
	}
}
