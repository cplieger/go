package httpwire_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

var plainSet = map[errcode.Code]errcode.Spec{
	"feed_closed":  {Status: http.StatusServiceUnavailable, Remediation: "Wait for the feed to open, then reconnect.", NoEffect: true},
	"feed_too_far": {Status: http.StatusGone, Remediation: "Read the list again from its start."},
}

// A lifted entry carries the plain set's status, words and NoEffect, and
// nothing the plain set cannot state.
func TestPlainSpecsCarriesOnlyThePlainFields(t *testing.T) {
	got := httpwire.PlainSpecs(plainSet)
	if len(got) != len(plainSet) {
		t.Fatalf("PlainSpecs answered %d entries, want %d", len(got), len(plainSet))
	}
	for code, p := range plainSet {
		want := httpwire.Spec{Status: p.Status, Remediation: p.Remediation, NoEffect: p.NoEffect}
		if g := got[code]; g != want {
			t.Errorf("PlainSpecs[%s] = %+v, want %+v", code, g, want)
		}
	}
	got["feed_closed"] = httpwire.Spec{}
	if plainSet["feed_closed"].Status != http.StatusServiceUnavailable {
		t.Error("PlainSpecs shares its map with the caller's set")
	}
}

func TestPlainSpecsJoinsTheCatalog(t *testing.T) {
	c, err := httpwire.NewCatalog(httpwire.PlainSpecs(plainSet), map[errcode.Code]httpwire.Spec{"job_running": {Status: http.StatusConflict, Remediation: "Wait for the job to end."}})
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	if s, ok := c.Lookup("feed_too_far"); !ok || s.Status != http.StatusGone || s.NoEffect {
		t.Errorf("Lookup(feed_too_far) = %+v, %t", s, ok)
	}
	_, err = httpwire.NewCatalog(httpwire.PlainSpecs(plainSet), map[errcode.Code]httpwire.Spec{"feed_closed": {Status: http.StatusServiceUnavailable, Remediation: "x.", NoEffect: true}})
	if err == nil || !strings.Contains(err.Error(), `"feed_closed" is given by sets[0] and sets[1]`) {
		t.Errorf("NewCatalog with a shared code = %v, want it refused as given by two sets", err)
	}
}

// The built-in catalog is httpserver's codes lifted as PlainSpecs lifts
// them, plus httpwire's own flags and delays.
func TestBuiltinsLiftHTTPServersCodesAsPlainSpecs(t *testing.T) {
	c, err := httpwire.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	lifted := httpwire.PlainSpecs(httpserver.CodeSpecs())
	if len(lifted) == 0 {
		t.Fatal("httpserver.CodeSpecs lifted to no entries")
	}
	for code, want := range lifted {
		if code == "internal_error" {
			continue // httpwire gives it its own words
		}
		got, found := c.Lookup(code)
		if !found || got.Status != want.Status || got.NoEffect != want.NoEffect || got.Remediation != want.Remediation {
			t.Errorf("Lookup(%s) = %+v, want the lifted %+v", code, got, want)
		}
	}
}
