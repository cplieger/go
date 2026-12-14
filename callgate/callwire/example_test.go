package callwire_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/callwire"
	"github.com/cplieger/go/httpwire"
)

func ExampleOwner() {
	catalog, err := httpwire.NewCatalog(callwire.Adapter().Specs)
	if err != nil {
		fmt.Println(err)
		return
	}
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	held := &callgate.RefusedError{
		Code:    callgate.CodeHeld,
		Service: "github",
		Until:   now.Add(90*time.Second + 400*time.Microsecond),
	}
	var w *httpwire.Error
	for _, oc := range callwire.Owner().Codes {
		if errors.Is(held, oc.Err) {
			w = oc.Answer(held, now)
			break
		}
	}
	rec := httptest.NewRecorder()
	catalog.WriteError(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody), w)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(rec.Code, rec.Header().Get("Retry-After"), env.RetryAfterMS, env.Code, env.Upstream.Service)
	// Output: 503 91 90001 upstream_held github
}

func ExampleAdapter() {
	specs := callwire.Adapter().Specs
	for _, c := range slices.Sorted(maps.Keys(specs)) {
		fmt.Println(c, specs[c].Status)
	}
	// Output:
	// cooldown_active 429
	// destination_refused 502
	// upstream_cooling 503
	// upstream_credential_disabled 503
	// upstream_credential_wait 503
	// upstream_held 503
	// upstream_paced 429
	// upstream_reserve 429
	// write_cap_reached 429
	// write_redirect 502
}
