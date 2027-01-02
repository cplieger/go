package httpwire_test

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The names and addresses on the page about jobs are a table that Derive takes.
func TestTheCallsOfTheJobsPage(t *testing.T) {
	page, err := os.ReadFile("docs/jobs.md")
	if err != nil {
		t.Fatal(err)
	}
	tb := httpwire.Table{Catalog: newCatalog(t), Areas: []httpwire.Area{{Name: "jobs", Description: "Jobs."}, {Name: "ended_jobs", Description: "Ended jobs."}}}
	for _, call := range regexp.MustCompile("(?m)^\\| `([a-z_.]+)` \\| `(GET|POST) (/[^`]+)` \\|").FindAllStringSubmatch(string(page), -1) {
		ep := httpwire.Endpoint{Name: call[1], Method: call[2], Path: call[3], Summary: "S", Description: "D.", Access: httpwire.Access{Class: httpwire.Public}, Response: reflect.TypeFor[job]()}
		if strings.Contains(ep.Path, "{id}") {
			ep.Params = reflect.TypeFor[jobParams]()
		}
		if strings.HasSuffix(ep.Name, ".list") {
			ep.List, ep.Query, ep.Response = true, reflect.TypeFor[jobsQuery](), reflect.TypeFor[httpwire.List[job]]()
		}
		tb.Endpoints = append(tb.Endpoints, ep)
	}
	if len(tb.Endpoints) != 4 {
		t.Fatalf("the page names %d calls, want 4", len(tb.Endpoints))
	}
	if _, err = httpwire.Derive(&tb, nil); err != nil {
		t.Error(err)
	}
}
