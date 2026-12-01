package callwire_test

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/callwire"
)

func ExampleRefusal() {
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	re := &callgate.RefusedError{
		Code:    callgate.CodeHeld,
		Service: "github",
		Until:   now.Add(90*time.Second + 400*time.Microsecond),
	}
	e := callwire.Refusal(re, now)
	// RetryAfter is rounded up to the whole millisecond.
	fmt.Println(e.Code, e.RetryAfter, e.Upstream.Service)
	// Output: upstream_held 1m30.001s github
}

func ExampleCodeSpecs() {
	specs := callwire.CodeSpecs()
	for _, c := range slices.Sorted(maps.Keys(specs)) {
		fmt.Println(c, specs[c].Status)
	}
	// Output:
	// cooldown_active 429
	// upstream_cooling 503
	// upstream_credential_disabled 503
	// upstream_credential_wait 503
	// upstream_held 503
	// upstream_paced 429
	// upstream_reserve 429
	// write_cap_reached 429
}
