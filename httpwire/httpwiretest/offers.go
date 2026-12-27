package httpwiretest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire"
)

func sameJSON(a, b json.RawMessage) bool {
	var va, vb any
	if len(a) == 0 || len(b) == 0 || json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return len(a) == len(b)
	}
	return reflect.DeepEqual(va, vb)
}

// Offers holds what an answer says cannot be done to what the calls
// themselves answer: it serves request's request for each call that offers
// has as blocked, and fails t where the answer is another code, reason
// or detail than the offer's. request answers a request for the row named call, on the
// thing the offers are of and in the state they were read in. An offer that
// is open is not served, since its call would act.
func Offers[S any](t testing.TB, api http.Handler, offers httpwire.Offers[S], request func(call string) *http.Request) {
	t.Helper()
	b, err := json.Marshal(offers)
	if err != nil {
		t.Fatalf("httpwiretest: Offers: %v", err)
		return
	}
	var list []struct {
		httpwire.BlockedOffer

		Call string `json:"call"`
		From string `json:"blocked_from"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatalf("httpwiretest: Offers: %v", err)
		return
	}
	for i := range list {
		o := &list[i]
		if o.Code == "" || o.From != "" {
			continue
		}
		r := request(o.Call)
		if r == nil {
			t.Errorf("httpwiretest: %q is blocked with %s, and there is no request to hold it to", o.Call, o.Code)
			continue
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		var got httpwire.BlockedOffer
		if env, err := httpwire.DecodeEnvelope(rec.Body.Bytes()); err == nil && rec.Code >= http.StatusBadRequest {
			got = httpwire.BlockedOffer{Code: env.Code, Reason: env.Reason, Detail: env.Detail}
		}
		if got.Code != o.Code || got.Reason != o.Reason || !sameJSON(got.Detail, o.Detail) {
			t.Errorf("httpwiretest: %q is offered as blocked with %s, reason %q, detail %s, and answers %d with %q, reason %q, detail %s: run one rule in both",
				o.Call, o.Code, o.Reason, o.Detail, rec.Code, got.Code, got.Reason, got.Detail)
		}
	}
}
