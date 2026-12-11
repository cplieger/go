package jobhttp_test

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
)

// segment is one row-name segment in the API layer guide's 1.1 grammar:
// lowercase snake case, a letter first, no doubled or trailing "_".
var segment = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// TestRowsFollowTheGuidesVerbs checks every job row and both fixture start
// rows against the API layer guide's 1.1: a name of two or more segments, a
// reserved verb on its shape, and any other verb a GET or POST custom
// method whose path ends in the verb.
func TestRowsFollowTheGuidesVerbs(t *testing.T) {
	table, err := httpwire.Derive(fixtureTable(t, executorOf(t, scanSpec(nil), batchSpec(nil))), wirefixture.GuardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for i := range table.Endpoints {
		ep := &table.Endpoints[i]
		segs := strings.Split(ep.Name, ".")
		if len(segs) < 2 || slices.ContainsFunc(segs, func(s string) bool { return !segment.MatchString(s) }) {
			t.Errorf("%s: not two or more lowercase snake-case segments", ep.Name)
			continue
		}
		if problem := verbProblem(ep, segs[len(segs)-1]); problem != "" {
			t.Errorf("%s (%s %s): %s", ep.Name, ep.Method, ep.Path, problem)
		}
	}
}

// verbProblem names how ep breaks the shape the guide gives verb, or "".
func verbProblem(ep *httpwire.Endpoint, verb string) string {
	get := ep.Method == http.MethodGet
	switch verb {
	case "list":
		if !get || !ep.List {
			return "a list row is a GET row with List set"
		}
	case "get":
		if !get || ep.List || ep.Kind != httpwire.JSON || ep.Response == nil {
			return "a get row is a GET row that answers one resource"
		}
	case "create":
		if ep.Method != http.MethodPost || ep.Status != http.StatusCreated {
			return "a create row is a POST row that answers 201"
		}
	case "save":
		if ep.Method != http.MethodPut || !ep.IfMatch {
			return "a save row is a PUT row under If-Match"
		}
	case "delete":
		if ep.Method != http.MethodDelete {
			return "a delete row is a DELETE row"
		}
	case "start":
		if ep.Method != http.MethodPost || ep.Status != http.StatusAccepted || !slices.Contains(ep.Codes, "job_running") {
			return "a start row is a POST row that answers 202 with job_running in its union"
		}
	case "cancel":
		if ep.Method != http.MethodPost {
			return "a cancel row is a POST row"
		}
	case "stream":
		if !get || ep.Kind != httpwire.Stream {
			return "a stream row is a GET row of kind Stream"
		}
	default:
		if !get && ep.Method != http.MethodPost {
			return "a custom method is a GET or a POST row"
		}
		if last := ep.Path[strings.LastIndex(ep.Path, "/")+1:]; last != strings.ReplaceAll(verb, "_", "-") {
			return "a custom method's path ends in its verb"
		}
	}
	return ""
}

// reversedLive is a Records whose Live answers its records newest first,
// since Records.Live promises no order.
type reversedLive struct{ *faultStore }

func (s reversedLive) Live(ctx context.Context, now time.Time) ([]scheduler.Record, error) {
	recs, err := s.faultStore.Live(ctx, now)
	slices.Reverse(recs)
	return recs, err
}

// TestJobsListPages checks jobs.list is a List row over the live view:
// pages of limit 1 forward through next_cursor reach every job once in
// queue order, whatever order the store answers, with the right offset and
// total, and prev_cursor from the last page walks back to the first.
func TestJobsListPages(t *testing.T) {
	store := newFaultStore()
	r := newRigOver(t, store, reversedLive{store})
	want := []string{
		r.start(t, `{"target":"a","mode":"block"}`).ID,
		r.start(t, `{"target":"b","mode":"block"}`).ID,
		r.start(t, `{"target":"c","mode":"block"}`).ID,
	}
	var got []string
	target := "/api/jobs?limit=1"
	var last httpwire.List[jobhttp.Job]
	for i := range want {
		last = decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, target, "", ""))
		if len(last.Items) != 1 || last.Offset != int64(i) || last.Total != 3 || (last.PrevCursor == "") != (i == 0) || (last.NextCursor == "") != (i == 2) {
			t.Fatalf("page %d = %+v, want one job at offset %d of 3", i, last, i)
		}
		got = append(got, last.Items[0].ID)
		target = "/api/jobs?limit=1&cursor=" + url.QueryEscape(last.NextCursor)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pages answered %v, want the jobs in queue order %v", got, want)
	}
	for i := 1; i >= 0; i-- {
		last = decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?limit=1&cursor="+url.QueryEscape(last.PrevCursor), "", ""))
		if len(last.Items) != 1 || last.Items[0].ID != want[i] || last.Offset != int64(i) {
			t.Fatalf("back to page %d = %+v, want %s at offset %d", i, last, want[i], i)
		}
	}
	if whole := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs", "", "")); !slices.Equal(ids(whole.Items), want) || whole.NextCursor != "" {
		t.Errorf("jobs.list = %v next %q, want %v on one page", ids(whole.Items), whole.NextCursor, want)
	}
}
