package httpwire_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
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
	before := maps.Clone(plainSet)
	got := httpwire.PlainSpecs(plainSet)
	if !maps.Equal(plainSet, before) {
		t.Errorf("PlainSpecs changed its input: %v, want %v", plainSet, before)
	}
	if len(got) != len(plainSet) {
		t.Fatalf("PlainSpecs answered %d entries, want %d", len(got), len(plainSet))
	}
	for code, p := range plainSet {
		want := httpwire.Spec{Status: p.Status, Remediation: p.Remediation, NoEffect: p.NoEffect}
		if g := got[code]; g != want {
			t.Errorf("PlainSpecs[%s] = %+v, want %+v", code, g, want)
		}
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

// The built-in catalog holds each of httpserver's codes with its status,
// words and NoEffect.
func TestBuiltinsLiftHTTPServersCodesAsPlainSpecs(t *testing.T) {
	c, err := httpwire.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	server := httpserver.CodeSpecs()
	if len(server) == 0 {
		t.Fatal("httpserver.CodeSpecs is empty")
	}
	for code, want := range server {
		if code == "internal_error" {
			continue // httpwire gives it its own words
		}
		if got, found := c.Lookup(code); !found || got != want {
			t.Errorf("Lookup(%s) = %+v, %t, want %+v", code, got, found, want)
		}
	}
}

// A plain set may re-word a built-in code, one flagged PreLookup included:
// the lifted entry takes the built-in flags, so NewCatalog admits it and
// answers the new words.
func TestPlainSpecsRewordsABuiltinCode(t *testing.T) {
	for _, code := range []errcode.Code{"rate_limited", "host_not_allowed", "auth_https_required"} {
		s := httpserver.CodeSpecs()[code]
		s.Remediation = "New words for " + string(code) + "."
		c, err := httpwire.NewCatalog(httpwire.PlainSpecs(map[errcode.Code]errcode.Spec{code: s}))
		if err != nil {
			t.Fatalf("NewCatalog re-wording %s: %v", code, err)
		}
		base, _ := httpwire.NewCatalog()
		want, _ := base.Lookup(code)
		got, _ := c.Lookup(code)
		want.Remediation = s.Remediation
		if got != want {
			t.Errorf("Lookup(%s) = %+v, want %+v", code, got, want)
		}
	}
}

// A plain set that changes a built-in PreLookup code's NoEffect is refused
// as a change to the built-in's fixed flags.
func TestPlainSpecsFlagChangeNamesTheBuiltin(t *testing.T) {
	for _, code := range []errcode.Code{"rate_limited", "auth_https_required"} {
		s := httpserver.CodeSpecs()[code]
		s.NoEffect = false
		_, err := httpwire.NewCatalog(httpwire.PlainSpecs(map[errcode.Code]errcode.Spec{code: s}))
		if err == nil || !strings.Contains(err.Error(), "is httpwire's or httpserver's, fixed at") {
			t.Errorf("NewCatalog with %s's NoEffect changed = %v, want it refused as the built-in's fixed flags", code, err)
		}
	}
}
