package jobhttp_test

import (
	"net/http"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
)

// TestAdapter checks the adapter carries every job row, CodeSpecs as its
// codes and no stream topic, and that a table listing it folds its rows and
// codes in with jobhttp's provenance and binds every row from it.
func TestAdapter(t *testing.T) {
	r := newRig(t, newFaultStore())
	a, err := jobhttp.Adapter(r.ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, canRead)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for i := range a.Endpoints {
		rows = append(rows, a.Endpoints[i].Name)
	}
	want := []string{jobhttp.RowList, jobhttp.RowGet, jobhttp.RowHistory, jobhttp.RowCancel, jobhttp.RowDismiss, jobhttp.RowWake}
	if a.Name != "jobhttp" || !slices.Equal(rows, want) || len(a.Bindings) != len(want) {
		t.Errorf("Adapter = %q rows %q with %d bindings, want jobhttp rows %q, one binding each", a.Name, rows, len(a.Bindings), want)
	}
	if !reflect.DeepEqual(a.Specs, jobhttp.CodeSpecs()) {
		t.Errorf("Adapter's Specs = %v, want CodeSpecs()", a.Specs)
	}
	if a.Topics != nil || a.SessionTopics != nil {
		t.Errorf("Adapter grants topics %v, want none", a.Topics)
	}

	table, err := wirefixture.Table(a)
	if err != nil {
		t.Fatal(err)
	}
	d, err := httpwire.Derive(table, wirefixture.GuardCodes)
	if err != nil {
		t.Fatalf("Derive(the fixture table) = %v", err)
	}
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		if from := slices.Contains(want, ep.Name); from != (ep.Adapter == "jobhttp") {
			t.Errorf("derived row %s carries adapter %q", ep.Name, ep.Adapter)
		}
	}
	if got := d.Catalog.Adapter("queue_full"); got != "jobhttp" {
		t.Errorf("Catalog.Adapter(queue_full) = %q, want jobhttp", got)
	}
	if got := d.Catalog.Adapter("auth_forbidden"); got != "" {
		t.Errorf("Catalog.Adapter(auth_forbidden), the guard's, = %q, want none", got)
	}
	if _, err := httpwire.New(table, r.starts(t), fixtureOptions(t)...); err != nil {
		t.Errorf("New(the fixture table, the start rows' bindings) = %v, want the job rows bound from the adapter", err)
	}

	if _, err := jobhttp.Adapter[payload](nil, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, canRead); err == nil {
		t.Error("Adapter with no executor = nil error, want a refusal")
	}
	if _, err := jobhttp.Adapter(r.ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, nil, canRead); err == nil {
		t.Error("Adapter with no admin predicate = nil error, want a refusal")
	}
	if _, err := jobhttp.Adapter(r.ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, nil); err == nil {
		t.Error("Adapter with no read check = nil error, want a refusal")
	}
}

// TestNoYieldingKindSkipsTheWakeRow checks a table whose kinds never yield
// serves the job rows with jobs.wake skipped.
func TestNoYieldingKindSkipsTheWakeRow(t *testing.T) {
	r := newRig(t, newFaultStore())
	table := fixtureTable(t, r.ex)
	u := &table.Adapters[0]
	u.Mount = slices.DeleteFunc(u.Mount, func(row string) bool { return row == jobhttp.RowWake })
	u.Skip = []string{jobhttp.RowWake}
	var err error
	if r.api, err = httpwire.New(table, r.starts(t), fixtureOptions(t)...); err != nil {
		t.Fatalf("New(the rows with jobs.wake skipped) = %v", err)
	}
	j := r.start(t, `{"target":"a","mode":"block"}`)
	if rec := r.do(http.MethodGet, "/api/jobs/"+j.ID, "", ""); rec.Code != http.StatusOK {
		t.Errorf("jobs.get with jobs.wake skipped = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/"+j.ID+"/wake", "", ""); rec.Code != http.StatusNotFound || code(t, rec) == "job_unknown" || code(t, rec) == "job_not_yielded" {
		t.Errorf("POST wake with jobs.wake skipped = %d %s, want the table's 404 for no row", rec.Code, rec.Body)
	}
}

// TestAdapterOwner checks the adapter carries one owner, scheduler's,
// which httpwiretest.Sentinels holds to scheduler's source: a sentinel or an
// error type a scheduler release adds fails here until jobhttp maps it or
// says why it answers none.
func TestAdapterOwner(t *testing.T) {
	r := newRig(t, newFaultStore())
	a, err := jobhttp.Adapter(r.ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, canRead)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Owners) != 1 || a.Owners[0] == nil || a.Owners[0].Name != "scheduler" {
		t.Fatalf("Adapter's Owners = %v, want scheduler's owner alone", a.Owners)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/cplieger/go/scheduler/v3").Output()
	if err != nil {
		t.Fatalf("go list scheduler's module directory: %v", err)
	}
	t.Chdir(strings.TrimSpace(string(out)))
	httpwiretest.Sentinels(t, a.Owners[0])
}
