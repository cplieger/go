package jobhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
)

func TestEndpoints(t *testing.T) {
	type row struct {
		name, method, path string
		access             httpwire.Access
		list, keyed        bool
		changes            []string
	}
	a, err := jobhttp.Adapter(executorOf(t, scanSpec(nil)), jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, canRead)
	if err != nil {
		t.Fatal(err)
	}
	want := []row{
		{"jobs.list", http.MethodGet, "/jobs", wirefixture.Read, true, false, []string{"jobs", "job_counts"}},
		{"jobs.get", http.MethodGet, "/jobs/{id}", wirefixture.Read, false, false, []string{"jobs", "job_counts"}},
		{"jobs.history", http.MethodGet, "/jobs/ended/history", wirefixture.Read, true, false, []string{"jobs"}},
		{"jobs.cancel", http.MethodPost, "/jobs/{id}/cancel", wirefixture.Write, false, false, nil},
		{"jobs.dismiss", http.MethodPost, "/jobs/{id}/lines/{n}/dismiss", wirefixture.Write, false, false, nil},
		{"jobs.wake", http.MethodPost, "/jobs/{id}/wake", wirefixture.Write, false, false, nil},
	}
	if len(a.Endpoints) != len(want) {
		t.Fatalf("the adapter has %d rows, want %d", len(a.Endpoints), len(want))
	}
	byName := map[string]httpwire.Endpoint{}
	for _, ep := range a.Endpoints {
		byName[ep.Name] = ep
	}
	for _, w := range want {
		ep, ok := byName[w.name]
		switch {
		case !ok:
			t.Errorf("the adapter has no %s row", w.name)
			continue
		case ep.Method != w.method || ep.Path != w.path || !reflect.DeepEqual(ep.Access, w.access) || ep.List != w.list || !slices.Equal(ep.Changes, w.changes) || ep.Keyed != w.keyed:
			t.Errorf("%s = %s %s %+v list %v changes %v keyed %v, want %+v", ep.Name, ep.Method, ep.Path, ep.Access, ep.List, ep.Changes, ep.Keyed, w)
		}
		if ep.Summary == "" || ep.Description == "" {
			t.Errorf("%s has no summary or description", ep.Name)
		}
	}
	if dismiss := byName["jobs.dismiss"]; dismiss.Response != nil {
		t.Errorf("jobs.dismiss answers %v, want 204 with none", dismiss.Response)
	}
	if wake := byName["jobs.wake"]; wake.Response != reflect.TypeFor[jobhttp.Job]() {
		t.Errorf("jobs.wake answers %v, want the Job", wake.Response)
	}
}

func TestJobsRowsContract(t *testing.T) {
	r := newRig(t, newFaultStore())
	running := r.start(t, `{"target":"a","mode":"block"}`)
	queued := r.start(t, `{"target":"b","mode":"block"}`)
	review := r.startBatch(t, `{"target":"c","mode":"review","items":2}`)
	r.unblock()
	eventually(t, "every scan ends", func() bool {
		return r.state(t, running.ID) == scheduler.StateEnded && r.state(t, queued.ID) == scheduler.StateEnded && r.state(t, review.ID) == scheduler.StateEnded
	})
	blocked := newRig(t, r.store)
	live := blocked.start(t, `{"target":"d","mode":"block"}`)
	get := func(target string) *http.Request { return request(http.MethodGet, target, "", "") }
	post := func(target string) *http.Request { return request(http.MethodPost, target, "", "") }
	cases := []httpwiretest.Case{
		{Row: "jobs.list", Request: get("/api/jobs")},
		{Row: "jobs.list", Request: get("/api/jobs?kind=scan")},
		{Row: "jobs.list", Request: get("/api/jobs?idempotency_key=k1")},
		{Row: "jobs.get", Request: get("/api/jobs/" + review.ID)},
		{Row: "jobs.get", Request: get("/api/jobs/" + live.ID)},
		{Row: "jobs.get", Request: get("/api/jobs/nope")},
		{Row: "jobs.history", Request: get("/api/jobs/ended/history")},
		{Row: "jobs.history", Request: get("/api/jobs/ended/history?kind=scan&limit=1")},
		{Row: "jobs.history", Request: get("/api/jobs/ended/history?cursor=garbled")},
		{Row: "jobs.cancel", Request: post("/api/jobs/" + live.ID + "/cancel")},
		{Row: "jobs.cancel", Request: post("/api/jobs/" + review.ID + "/cancel")},
		{Row: "jobs.cancel", Request: post("/api/jobs/nope/cancel")},
		{Row: "jobs.wake", Request: request(http.MethodPost, "/api/jobs/"+live.ID+"/wake", "", "")},
		{Row: "jobs.wake", Request: request(http.MethodPost, "/api/jobs/nope/wake", "", "")},
		{Row: "jobs.dismiss", Request: post("/api/jobs/" + review.ID + "/lines/0/dismiss")},
		{Row: "jobs.dismiss", Request: post("/api/jobs/" + review.ID + "/lines/7/dismiss")},
		{Row: wirefixture.StartRow, Request: request(http.MethodPost, "/api/scans", `{"target":"e"}`, "")},
		{Row: wirefixture.StartRow, Request: request(http.MethodPost, "/api/scans", `{"target":"e"}`, "")},
		{Row: wirefixture.StartRow, Request: request(http.MethodPost, "/api/scans", `{"target":"e"}`, "")},
		{Row: wirefixture.BatchRow, Request: request(http.MethodPost, "/api/batches", `{"target":"f","items":2}`, "")},
	}
	httpwiretest.Contract(t, blocked.api, cases)
}

func TestJobsListLiveView(t *testing.T) {
	r := newRig(t, newFaultStore())
	running := r.start(t, `{"target":"a","mode":"progress"}`)
	eventually(t, "the first scan reports", func() bool { return r.ex.Live()[scheduler.ID(running.ID)].Total == 10 })
	second := r.start(t, `{"target":"b","mode":"block"}`)
	third := r.start(t, `{"target":"c","mode":"block"}`)
	if second.Position == nil || *second.Position != 0 || third.Position == nil || *third.Position != 1 {
		t.Errorf("queued starts answered positions %v and %v, want 0 and 1", second.Position, third.Position)
	}

	list := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs", "", ""))
	byID := map[string]jobhttp.Job{}
	for _, j := range list.Items {
		byID[j.ID] = j
	}
	if len(byID) != 3 {
		t.Fatalf("jobs.list answered %d jobs, want 3: %+v", len(byID), list.Items)
	}
	run := byID[running.ID]
	if run.State != scheduler.StateRunning || run.Position != nil || run.Done == nil || *run.Done != 3 || run.Total == nil || *run.Total != 10 {
		t.Errorf("the running job = %+v, want running with done 3 of 10 and no position", run)
	}
	q := byID[third.ID]
	if q.State != scheduler.StateQueued || q.Position == nil || *q.Position != jobhttp.Count(r.ex.Live()[scheduler.ID(third.ID)].Position) || q.Done != nil || q.Total != nil {
		t.Errorf("the queued job = %+v, want queued at its live position with no counts", q)
	}
	if run.Lines != nil {
		t.Errorf("the running scan carries line counts %+v, which only a batch has", run.Lines)
	}
	batch := r.startBatch(t, `{"target":"d","mode":"block","items":2}`)
	if batch.Lines == nil || *batch.Lines != (jobhttp.LineCounts{Queued: 2}) {
		t.Errorf("the started batch's line counts = %+v, want 2 queued", batch.Lines)
	}
	r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/cancel", "", "")
	lines := r.startBatch(t, `{"target":"l","mode":"line","items":2}`)
	eventually(t, "the batch's first line runs", func() bool {
		for _, j := range decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs", "", "")).Items {
			if j.ID == lines.ID {
				return j.Lines != nil && *j.Lines == (jobhttp.LineCounts{Queued: 1, Running: 1})
			}
		}
		return false
	})
	if body := r.do(http.MethodGet, "/api/jobs", "", "").Body.String(); strings.Contains(body, `"phases"`) || strings.Contains(body, `"facts"`) {
		t.Errorf("jobs.list carries phases or facts: %s", body)
	}

	if scans := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=other", "", "")); len(scans.Items) != 0 {
		t.Errorf("jobs.list?kind=other answered %d jobs, want 0", len(scans.Items))
	}
	if rec := r.do(http.MethodGet, "/api/jobs?idempotency_key=k2", "", ""); code(t, rec) != "bad_query" {
		t.Errorf("jobs.list?idempotency_key=k2 answered %d %s, want bad_query: the row takes no such parameter", rec.Code, rec.Body)
	}

	r.unblock()
	eventually(t, "every scan ends", func() bool { return r.state(t, third.ID) == scheduler.StateEnded })
	list = decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs", "", ""))
	for _, j := range list.Items {
		if j.State != scheduler.StateEnded || j.Position != nil || j.Done != nil || j.Total != nil || j.Until != nil || j.EndedAt == nil || j.Result == "" {
			t.Errorf("an ended job in the live view = %+v, want its end and no live counts", j)
		}
	}
	if len(list.Items) != 5 {
		t.Errorf("the live view holds %d ended jobs, want the 3 scans and the 2 batches", len(list.Items))
	}
}

func TestYieldedJobCarriesUntil(t *testing.T) {
	r := newRig(t, newFaultStore())
	j := r.start(t, `{"target":"y","mode":"yield"}`)
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(j.ID)].Until.IsZero() })
	got := decode[jobhttp.Detail](t, r.do(http.MethodGet, "/api/jobs/"+j.ID, "", ""))
	want := r.ex.Live()[scheduler.ID(j.ID)].Until
	if got.Until == nil || !got.Until.Equal(want) {
		t.Errorf("jobs.get until = %v, want the live part's %v", got.Until, want)
	}
}

func TestJobsGetAndHistory(t *testing.T) {
	r := newRig(t, newFaultStore())
	var ids []string
	for _, target := range []string{"a", "b", "c"} {
		j := r.startBatch(t, `{"target":"`+target+`","mode":"review","items":2}`)
		eventually(t, "the scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
		ids = append(ids, j.ID)
	}

	d := decode[jobhttp.Detail](t, r.do(http.MethodGet, "/api/jobs/"+ids[0], "", ""))
	rec := r.record(t, ids[0])
	if d.ID != ids[0] || d.State != scheduler.StateEnded || d.Result != jobhttp.ResultPartial || len(d.Reasons) != 1 || d.Reasons[0].Code != "needs_look" {
		t.Errorf("jobs.get = %+v, want the partial end with its reason", d)
	}
	if len(d.Lines) != 2 || d.Lines[0].Item != 0 || d.Lines[1].Item != 1 || d.Lines[0].State != jobhttp.LineReview || d.Lines[0].Reason != "needs_look" || string(d.Lines[0].Facts) != `{"item":1}` {
		t.Errorf("jobs.get lines = %+v, want two review lines with their facts", d.Lines)
	}
	if len(d.Phases) != len(rec.Phases) || string(d.Facts) != `{"seen":2}` || d.Step == nil || d.Step.Of != 2 {
		t.Errorf("jobs.get phases %+v facts %s step %+v, want the record's", d.Phases, d.Facts, d.Step)
	}
	for i, p := range rec.Phases {
		if i < len(d.Phases) && (d.Phases[i].Phase != string(p.Phase) || !d.Phases[i].At.Equal(p.At)) {
			t.Errorf("phase %d = %+v, want %+v", i, d.Phases[i], p)
		}
	}
	if d.StartedAt == nil || d.EndedAt == nil || !d.QueuedAt.Equal(rec.QueuedAt) {
		t.Errorf("jobs.get times %v %v %v, want the record's", d.QueuedAt, d.StartedAt, d.EndedAt)
	}

	page := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?limit=2", "", ""))
	if len(page.Items) != 2 || page.Items[0].ID != ids[2] || page.Items[1].ID != ids[1] || page.Total != 3 || page.Offset != 0 || page.NextCursor == "" || page.PrevCursor != "" {
		t.Fatalf("history page 1 = %+v, want the two newest of 3 with a next cursor", page)
	}
	if string(page.Items[0].Facts) != `{"seen":2}` || len(page.Items[0].Phases) == 0 || page.Items[0].Lines == nil || *page.Items[0].Lines != (jobhttp.LineCounts{Review: 2}) {
		t.Errorf("a history item = %+v, want its facts, phases and line counts", page.Items[0])
	}
	next := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?limit=2&cursor="+page.NextCursor, "", ""))
	if len(next.Items) != 1 || next.Items[0].ID != ids[0] || next.Offset != 2 || next.Total != 3 || next.NextCursor != "" || next.PrevCursor == "" {
		t.Fatalf("history page 2 = %+v, want the oldest at offset 2", next)
	}
	back := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?limit=2&cursor="+next.PrevCursor, "", ""))
	if len(back.Items) != 2 || back.Items[0].ID != ids[2] || back.Offset != 0 {
		t.Errorf("history back = %+v, want page 1 again", back)
	}
	if other := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?kind=other", "", "")); len(other.Items) != 0 || other.Total != 0 {
		t.Errorf("history?kind=other = %+v, want empty", other)
	}
	if rec := r.do(http.MethodGet, "/api/jobs/ended/history?limit=2&cursor="+page.NextCursor, "", "s:bob"); rec.Code != http.StatusBadRequest || code(t, rec) != "cursor_invalid" {
		t.Errorf("another principal's cursor answered %d %s, want cursor_invalid", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodGet, "/api/jobs/ended/history?kind=scan&limit=2&cursor="+page.NextCursor, "", ""); rec.Code != http.StatusBadRequest || code(t, rec) != "cursor_invalid" {
		t.Errorf("a cursor sent for another kind answered %d %s, want cursor_invalid", rec.Code, rec.Body)
	}
}

func TestCancelAndDismissRows(t *testing.T) {
	r := newRig(t, newFaultStore())
	running := r.start(t, `{"target":"a","mode":"block"}`)
	queued := r.start(t, `{"target":"b","mode":"block"}`)
	eventually(t, "the first scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })

	cancel := func(id string) jobhttp.Stopping {
		t.Helper()
		rec := r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("cancel %s = %d %s", id, rec.Code, rec.Body)
		}
		return decode[jobhttp.Stopping](t, rec)
	}
	if s := cancel(queued.ID); s.Stopping {
		t.Error("cancelling a queued job answered stopping")
	}
	if rec := r.record(t, queued.ID); rec.State != scheduler.StateEnded || rec.End.Result != scheduler.ResultCancelled {
		t.Errorf("the cancelled queued job = %s %+v, want ended cancelled", rec.State, rec.End)
	}
	if s := cancel(running.ID); !s.Stopping {
		t.Error("cancelling a running job answered not stopping")
	}
	eventually(t, "the running scan ends", func() bool { return r.state(t, running.ID) == scheduler.StateEnded })
	if s := cancel(queued.ID); s.Stopping {
		t.Error("a repeat cancel of the queued job answered stopping")
	}

	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`)
	eventually(t, "the batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	dismiss := func(n string) int {
		return r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/"+n+"/dismiss", "", "").Code
	}
	if c := dismiss("1"); c != http.StatusNoContent {
		t.Fatalf("dismiss line 1 = %d, want 204", c)
	}
	rec := r.record(t, batch.ID)
	if rec.Lines[1].State != scheduler.LineSkipped || rec.Lines[1].Reason != "needs_look" || rec.Lines[0].State != scheduler.LineReview {
		t.Errorf("lines after dismiss = %+v, want line 1 skipped with its reason", rec.Lines)
	}
	if c := dismiss("1"); c != http.StatusNoContent {
		t.Errorf("a repeat dismiss = %d, want 204", c)
	}
	d := decode[jobhttp.Detail](t, r.do(http.MethodGet, "/api/jobs/"+batch.ID, "", ""))
	if d.Lines[1].State != jobhttp.LineSkipped {
		t.Errorf("jobs.get after dismiss shows line 1 %s", d.Lines[1].State)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/-1/dismiss", "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("dismiss line -1 = %d, want 404", rec.Code)
	}
}

// TestCancelRepeatAfterEndAnswersNotStopping checks jobs.cancel passes
// Executor.Cancel's stopping through: false for a job a first cancel
// ended.
func TestCancelRepeatAfterEndAnswersNotStopping(t *testing.T) {
	r := newRig(t, newFaultStore())
	running := r.start(t, `{"target":"a","mode":"block"}`)
	eventually(t, "the scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	if rec := r.do(http.MethodPost, "/api/jobs/"+running.ID+"/cancel", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body)
	}
	eventually(t, "the scan ends", func() bool { return r.state(t, running.ID) == scheduler.StateEnded })
	rec := r.do(http.MethodPost, "/api/jobs/"+running.ID+"/cancel", "", "")
	if s := decode[jobhttp.Stopping](t, rec); rec.Code != http.StatusOK || s.Stopping {
		t.Errorf("a repeat cancel after the end = %d stopping %v, want 200 not stopping", rec.Code, s.Stopping)
	}
}

func TestWakeRow(t *testing.T) {
	r := newRig(t, newFaultStore())
	y := r.start(t, `{"target":"y","mode":"yield"}`)
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	rec := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("wake = %d %s, want 200", rec.Code, rec.Body)
	}
	woken := decode[jobhttp.Job](t, rec)
	if woken.ID != y.ID || woken.Until != nil && woken.Until.After(time.Now()) {
		t.Errorf("wake answered %+v, want the job with its until brought to now", woken)
	}
	eventually(t, "the woken scan ends", func() bool { return r.state(t, y.ID) == scheduler.StateEnded })

	failing := r.start(t, `{"target":"z","mode":"yield"}`)
	eventually(t, "the third scan yields", func() bool { return !r.ex.Live()[scheduler.ID(failing.ID)].Until.IsZero() })
	r.store.Fail(opGet, errDisk)
	if rec := r.do(http.MethodPost, "/api/jobs/"+failing.ID+"/wake", "", ""); rec.Code != http.StatusServiceUnavailable || code(t, rec) != "store_unavailable" {
		t.Errorf("waking over a failing read = %d %s, want 503 store_unavailable", rec.Code, rec.Body)
	}
	r.store.Fail(opGet, nil)
	if !r.ex.Live()[scheduler.ID(failing.ID)].Until.After(time.Now().Add(30 * time.Minute)) {
		t.Error("a wake that answered store_unavailable woke the job")
	}
	running := r.start(t, `{"target":"a","mode":"block"}`)
	eventually(t, "the second scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	if rec := r.do(http.MethodPost, "/api/jobs/"+running.ID+"/wake", "", ""); rec.Code != http.StatusConflict || code(t, rec) != "job_not_yielded" {
		t.Errorf("waking a running job = %d %s, want 409 job_not_yielded", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", ""); rec.Code != http.StatusConflict || code(t, rec) != "job_not_yielded" {
		t.Errorf("waking an ended job = %d %s, want 409 job_not_yielded", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/nope/wake", "", ""); rec.Code != http.StatusNotFound || code(t, rec) != "job_unknown" {
		t.Errorf("waking an unknown job = %d %s, want 404 job_unknown", rec.Code, rec.Body)
	}
}

// TestReadOnlyPrincipalCannotWrite serves a principal holding only the read
// access against every write row: each is refused before it acts.
func TestReadOnlyPrincipalCannotWrite(t *testing.T) {
	r := newRig(t, newFaultStore())
	y := r.start(t, `{"target":"y","mode":"yield"}`)
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`)
	eventually(t, "the batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	if rec := r.do(http.MethodGet, "/api/jobs/"+y.ID, "", readOnly); rec.Code != http.StatusOK {
		t.Fatalf("jobs.get as the reader = %d %s, want 200", rec.Code, rec.Body)
	}
	for _, w := range []struct{ row, target string }{
		{"jobs.cancel", "/api/jobs/" + y.ID + "/cancel"},
		{"jobs.wake", "/api/jobs/" + y.ID + "/wake"},
		{"jobs.dismiss", "/api/jobs/" + batch.ID + "/lines/1/dismiss"},
		{wirefixture.StartRow, "/api/scans"},
	} {
		body := ""
		if w.row == wirefixture.StartRow {
			body = `{"target":"r"}`
		}
		if rec := r.do(http.MethodPost, w.target, body, readOnly); rec.Code != http.StatusForbidden || code(t, rec) != "auth_forbidden" {
			t.Errorf("%s as the reader = %d %s, want 403 auth_forbidden", w.row, rec.Code, rec.Body)
		}
	}
	if !r.ex.Live()[scheduler.ID(y.ID)].Until.After(time.Now().Add(30*time.Minute)) || r.state(t, y.ID) == scheduler.StateEnded {
		t.Error("the reader's cancel or wake reached the yielded job")
	}
	if rec := r.record(t, batch.ID); rec.Lines[1].State != scheduler.LineReview {
		t.Errorf("the reader's dismiss reached line 1: %+v", rec.Lines[1])
	}
}

func TestInstantsAreRFC3339WithFraction(t *testing.T) {
	r := newRig(t, newFaultStore())
	j := r.startBatch(t, `{"target":"a","mode":"review","items":1}`)
	eventually(t, "the scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
	rec := r.record(t, j.ID)
	var raw map[string]any
	if err := json.Unmarshal(r.do(http.MethodGet, "/api/jobs/"+j.ID, "", "").Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]time.Time{"queued_at": rec.QueuedAt, "started_at": rec.StartedAt, "ended_at": rec.EndedAt} {
		s, ok := raw[name].(string)
		if !ok {
			t.Errorf("%s = %v, want an RFC 3339 string", name, raw[name])
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil || !parsed.Equal(at) {
			t.Errorf("%s = %q (%v), want the record's %v to the nanosecond", name, s, err, at)
		}
		if at.Nanosecond() != 0 && !strings.Contains(s, ".") {
			t.Errorf("%s = %q drops the record's fraction", name, s)
		}
	}
	phases, _ := raw["phases"].([]any)
	if len(phases) == 0 {
		t.Fatal("jobs.get carries no phases")
	}
	if at, _ := phases[0].(map[string]any)["at"].(string); at == "" {
		t.Errorf("a phase's at = %v, want an RFC 3339 string", phases[0])
	} else if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		t.Errorf("a phase's at %q: %v", at, err)
	}
}

// restated answers each record in its set state, as a read lands when the
// executor has moved on: a record already ended while its callback still
// reports, or one read queued just before its job starts. An empty state
// answers each record as stored.
type restated struct {
	scheduler.Records
	mu    sync.Mutex
	state string
}

func (s *restated) set(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
}

func (s *restated) as(rec scheduler.Record) scheduler.Record {
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	if state == "" {
		return rec
	}
	rec.State = state
	if state == scheduler.StateEnded && rec.End == nil {
		rec.End, rec.EndedAt = &scheduler.End{Result: scheduler.ResultOK}, time.Now()
	}
	return rec
}

func (s *restated) Get(ctx context.Context, id scheduler.ID) (scheduler.Record, bool, error) {
	rec, ok, err := s.Records.Get(ctx, id)
	return s.as(rec), ok, err
}

func (s *restated) Live(ctx context.Context, now time.Time) ([]scheduler.Record, error) {
	recs, err := s.Records.Live(ctx, now)
	for i := range recs {
		recs[i] = s.as(recs[i])
	}
	return recs, err
}

func TestLiveFieldsFollowTheRecordState(t *testing.T) {
	store := newFaultStore()
	recs := &restated{Records: store}
	r := newRigOver(t, store, recs)
	check := func(t *testing.T, id, what string) {
		t.Helper()
		defer recs.set("")
		for _, state := range []string{scheduler.StateEnded, scheduler.StateQueued} {
			recs.set(state)
			get := r.do(http.MethodGet, "/api/jobs/"+id, "", "")
			list := r.do(http.MethodGet, "/api/jobs", "", "")
			jobs := []jobhttp.JobCore{decode[jobhttp.Detail](t, get).JobCore}
			for _, j := range decode[httpwire.List[jobhttp.Job]](t, list).Items {
				jobs = append(jobs, j.JobCore)
			}
			for _, j := range jobs {
				if string(j.State) != state || j.Done != nil || j.Total != nil || j.Until != nil || (state == scheduler.StateEnded && j.Position != nil) {
					t.Errorf("%s job read %s = %+v, want %s with no running counts or until, and no position once ended", what, state, j, state)
				}
			}
		}
	}

	prog := r.start(t, `{"target":"p","mode":"progress"}`)
	eventually(t, "the scan reports", func() bool { return r.ex.Live()[scheduler.ID(prog.ID)].Total == 10 })
	check(t, prog.ID, "a reporting")
	r.unblock()
	eventually(t, "the scan ends", func() bool { return r.state(t, prog.ID) == scheduler.StateEnded })

	y := r.start(t, `{"target":"y","mode":"yield"}`)
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	check(t, y.ID, "a yielded")
}

func TestJobWritesAreTheOwnersOrAnAdmins(t *testing.T) {
	r := newRig(t, newFaultStore())
	cancel := func(id, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", cred)
	}
	wake := func(id, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/wake", "", cred)
	}
	dismiss := func(id, n, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/lines/"+n+"/dismiss", "", cred)
	}
	refused := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden || code(t, rec) != "job_not_owned" {
			t.Errorf("%s = %d %s, want 403 job_not_owned", what, rec.Code, rec.Body)
		}
	}
	yielded := func(id string) bool {
		return r.ex.Live()[scheduler.ID(id)].Until.After(time.Now().Add(30 * time.Minute))
	}

	mine := r.start(t, `{"target":"a","mode":"block"}`)
	eventually(t, "alice's scan runs", func() bool { return r.state(t, mine.ID) == scheduler.StateRunning })
	refused("bob cancelling alice's job", cancel(mine.ID, "s:bob"))
	if got := r.state(t, mine.ID); got != scheduler.StateRunning {
		t.Errorf("alice's job after bob's cancel is %s, want running", got)
	}
	if rec := cancel(mine.ID, ""); rec.Code != http.StatusOK {
		t.Errorf("alice cancelling her own job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's scan ends", func() bool { return r.state(t, mine.ID) == scheduler.StateEnded })

	other := r.start(t, `{"target":"b","mode":"block"}`)
	if rec := cancel(other.ID, admin); rec.Code != http.StatusOK {
		t.Errorf("the admin cancelling alice's job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "the admin's cancel ends alice's scan", func() bool { return r.state(t, other.ID) == scheduler.StateEnded })

	timer, err := r.ex.Start(t.Context(), scheduler.Job[payload]{Kind: scanKind, Scope: "target:t", Trigger: scheduler.TriggerSchedule, Payload: payload{Mode: modeBlock}})
	if err != nil {
		t.Fatal(err)
	}
	id := string(timer.Job)
	refused("alice cancelling a timer job", cancel(id, ""))
	if got := r.state(t, id); got == scheduler.StateEnded {
		t.Error("a refused cancel ended the timer job")
	}
	if rec := cancel(id, admin); rec.Code != http.StatusOK {
		t.Errorf("the admin cancelling a timer job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "the timer job ends", func() bool { return r.state(t, id) == scheduler.StateEnded })

	y := r.start(t, `{"target":"y","mode":"yield"}`)
	eventually(t, "alice's scan yields", func() bool { return yielded(y.ID) })
	refused("bob waking alice's job", wake(y.ID, "s:bob"))
	if !yielded(y.ID) {
		t.Error("bob's refused wake woke alice's job")
	}
	if rec := wake(y.ID, admin); rec.Code != http.StatusOK {
		t.Errorf("the admin waking alice's job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's woken scan ends", func() bool { return r.state(t, y.ID) == scheduler.StateEnded })

	ty, err := r.ex.Start(t.Context(), scheduler.Job[payload]{Kind: scanKind, Scope: "target:ty", Trigger: scheduler.TriggerSchedule, Payload: payload{Mode: modeYield}})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the timer job yields", func() bool { return yielded(string(ty.Job)) })
	refused("alice waking a timer job", wake(string(ty.Job), ""))
	if !yielded(string(ty.Job)) {
		t.Error("alice's refused wake woke the timer job")
	}

	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`)
	eventually(t, "alice's batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	refused("bob dismissing alice's line", dismiss(batch.ID, "1", "s:bob"))
	if rec := r.record(t, batch.ID); rec.Lines[1].State != scheduler.LineReview {
		t.Errorf("bob's refused dismiss moved line 1: %+v", rec.Lines[1])
	}
	if rec := dismiss(batch.ID, "1", admin); rec.Code != http.StatusNoContent {
		t.Errorf("the admin dismissing alice's line = %d %s, want 204", rec.Code, rec.Body)
	}
	if rec := r.record(t, batch.ID); rec.Lines[1].State != scheduler.LineSkipped {
		t.Errorf("line 1 after the admin's dismiss = %+v, want skipped", rec.Lines[1])
	}
}

// TestAdminIsAskedOnlyOfANonStarter checks the admin predicate runs only for
// a caller who did not start the job, once per write, so an app that records
// a refusal in its predicate records each job_not_owned and no starter's act.
func TestAdminIsAskedOnlyOfANonStarter(t *testing.T) {
	r := newRig(t, newFaultStore())
	var mu sync.Mutex
	var asked []string
	counting := func(ctx context.Context) bool {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, httpwire.PrincipalOf(ctx).Credential())
		return isAdmin(ctx)
	}
	r.api = apiWith(t, r, counting, canRead)
	askedOf := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}

	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`)
	eventually(t, "alice's batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	if rec := r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/0/dismiss", "", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("alice dismissing her own line = %d %s, want 204", rec.Code, rec.Body)
	}
	y := r.start(t, `{"target":"y","mode":"yield"}`)
	eventually(t, "alice's scan yields", func() bool {
		return r.ex.Live()[scheduler.ID(y.ID)].Until.After(time.Now().Add(30 * time.Minute))
	})
	if rec := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("alice waking her own job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's woken scan ends", func() bool { return r.state(t, y.ID) == scheduler.StateEnded })
	if got := askedOf(); len(got) != 0 {
		t.Errorf("the starter's dismiss and wake asked the predicate for %q, want never", got)
	}

	if rec := r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/1/dismiss", "", "s:bob"); rec.Code != http.StatusForbidden {
		t.Fatalf("bob dismissing alice's line = %d %s, want 403", rec.Code, rec.Body)
	}
	if got := askedOf(); !slices.Equal(got, []string{"s:bob"}) {
		t.Errorf("bob's refused dismiss asked the predicate for %q, want once for s:bob", got)
	}
}

// TestBypassPrincipalOwnsItsJobs pins access's bypass credential, the fixed
// string "bypass:admin": a job it starts is owned by that string, it acts on
// its own job, and on another credential's job only when the app's admin
// check says so.
func TestBypassPrincipalOwnsItsJobs(t *testing.T) {
	const bypass = "bypass:admin"
	r := newRig(t, newFaultStore())
	var adminOn atomic.Bool
	r.api = apiWith(t, r, func(ctx context.Context) bool {
		return httpwire.PrincipalOf(ctx).Credential() == bypass && adminOn.Load()
	}, canRead)
	cancel := func(id string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", bypass)
	}

	rec := r.do(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, bypass)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("the bypass credential starting a scan = %d %s, want 202", rec.Code, rec.Body)
	}
	own := decode[jobhttp.Job](t, rec)
	if got := r.record(t, own.ID).Owner; got != bypass {
		t.Errorf("the bypass credential's job has Owner %q, want %q", got, bypass)
	}
	if rec := cancel(own.ID); rec.Code != http.StatusOK {
		t.Errorf("the bypass credential cancelling its own job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "the bypass credential's scan ends", func() bool { return r.state(t, own.ID) == scheduler.StateEnded })

	alices := r.start(t, `{"target":"b","mode":"block"}`)
	if rec := cancel(alices.ID); rec.Code != http.StatusForbidden || code(t, rec) != "job_not_owned" {
		t.Errorf("the bypass credential cancelling alice's job, admin check false = %d %s, want 403 job_not_owned", rec.Code, rec.Body)
	}
	if got := r.state(t, alices.ID); got == scheduler.StateEnded {
		t.Error("a refused cancel ended alice's job")
	}
	adminOn.Store(true)
	if rec := cancel(alices.ID); rec.Code != http.StatusOK {
		t.Errorf("the bypass credential cancelling alice's job, admin check true = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "the admin cancel ends alice's scan", func() bool { return r.state(t, alices.ID) == scheduler.StateEnded })
}

// TestProposingJobIsCancelledByAnAdminOnly checks a proposing kind's job,
// which holds its starter's proposal, is cancelled by an admin only, while
// the starter of any other kind's job still cancels it.
func TestProposingJobIsCancelledByAnAdminOnly(t *testing.T) {
	r := newPlanRig(t, nil)
	cancel := func(id, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", cred)
	}
	plan := r.start(t, `{"target":"a","mode":"block"}`)
	eventually(t, "alice's plan runs", func() bool { return r.state(t, plan.ID) == scheduler.StateRunning })
	for _, c := range []struct{ who, cred string }{{"alice, its starter", ""}, {"bob", "s:bob"}} {
		if rec := cancel(plan.ID, c.cred); rec.Code != http.StatusForbidden || code(t, rec) != "job_not_owned" {
			t.Errorf("%s cancelling alice's plan = %d %s, want 403 job_not_owned", c.who, rec.Code, rec.Body)
		}
	}
	if got := r.state(t, plan.ID); got != scheduler.StateRunning {
		t.Errorf("alice's plan after the refused cancels is %s, want running", got)
	}
	if rec := cancel(plan.ID, admin); rec.Code != http.StatusOK {
		t.Errorf("the admin cancelling alice's plan = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "the admin's cancel ends alice's plan", func() bool { return r.state(t, plan.ID) == scheduler.StateEnded })

	batch := r.startBatch(t, `{"target":"b","mode":"line","items":2}`)
	eventually(t, "alice's batch runs", func() bool { return r.state(t, batch.ID) == scheduler.StateRunning })
	if rec := cancel(batch.ID, ""); rec.Code != http.StatusOK {
		t.Errorf("alice cancelling her own batch = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's cancel ends her batch", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
}

// TestHiddenKindsJobsAreAbsent checks jobs.get and the write rows answer a
// job of a kind the read check hides from the caller exactly as an id no
// record holds.
func TestHiddenKindsJobsAreAbsent(t *testing.T) {
	r := newRig(t, newFaultStore())
	scan := r.start(t, `{"target":"a"}`)
	batch := r.startBatch(t, `{"target":"b","mode":"review","items":2}`)
	eventually(t, "both jobs end", func() bool {
		return r.state(t, scan.ID) == scheduler.StateEnded && r.state(t, batch.ID) == scheduler.StateEnded
	})
	unknown := func(rec *httptest.ResponseRecorder) (int, httpwire.Envelope) {
		t.Helper()
		env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if err != nil {
			t.Fatalf("decode envelope from %d %q: %v", rec.Code, rec.Body, err)
		}
		env.RequestID = ""
		return rec.Code, env
	}
	for _, w := range []struct{ method, path string }{
		{http.MethodGet, "/api/jobs/%s"},
		{http.MethodPost, "/api/jobs/%s/cancel"},
		{http.MethodPost, "/api/jobs/%s/wake"},
		{http.MethodPost, "/api/jobs/%s/lines/0/dismiss"},
	} {
		wantCode, want := unknown(r.do(w.method, strings.Replace(w.path, "%s", "0123456789abcdef0123456789abcdef", 1), "", scanReader))
		gotCode, got := unknown(r.do(w.method, strings.Replace(w.path, "%s", batch.ID, 1), "", scanReader))
		if wantCode != http.StatusNotFound || gotCode != wantCode || !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s of the hidden batch = %d %+v, want %d %+v as an unknown id", w.method, w.path, gotCode, got, wantCode, want)
		}
	}
	if rec := r.record(t, batch.ID); rec.Lines[0].State != scheduler.LineReview {
		t.Errorf("the scan reader's dismiss moved the hidden batch's line 0: %+v", rec.Lines[0])
	}
}

// TestJobsListAsksReadOncePerKind lists a scan and two batch jobs as the
// scan reader, of every kind and of the scan kind: the read check is asked
// once for each kind, so an app that records each refused read records one
// line for the request.
func TestJobsListAsksReadOncePerKind(t *testing.T) {
	r := newRig(t, newFaultStore())
	var mu sync.Mutex
	asked := map[string]int{}
	r.api = apiWith(t, r, isAdmin, func(ctx context.Context, kind string) bool {
		if httpwire.PrincipalOf(ctx).Credential() == scanReader {
			mu.Lock()
			asked[kind]++
			mu.Unlock()
		}
		return canRead(ctx, kind)
	})
	scan := r.start(t, `{"target":"a"}`)
	r.startBatch(t, `{"target":"b","mode":"review","items":2}`)
	r.startBatch(t, `{"target":"c","mode":"review","items":2}`)
	if l := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs", "", scanReader)); len(l.Items) != 1 || l.Items[0].ID != scan.ID {
		t.Errorf("jobs.list as the scan reader = %+v, want only the scan %s", l.Items, scan.ID)
	}
	mu.Lock()
	if want := map[string]int{string(scanKind): 1, string(batchKind): 1}; !reflect.DeepEqual(asked, want) {
		t.Errorf("jobs.list asked read %v, want once per kind %v", asked, want)
	}
	clear(asked)
	mu.Unlock()
	if l := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=scan", "", scanReader)); len(l.Items) != 1 || l.Items[0].ID != scan.ID {
		t.Errorf("jobs.list?kind=scan as the scan reader = %+v, want only the scan %s", l.Items, scan.ID)
	}
	mu.Lock()
	if want := map[string]int{string(scanKind): 1}; !reflect.DeepEqual(asked, want) {
		t.Errorf("jobs.list?kind=scan asked read %v, want once for scan %v", asked, want)
	}
	mu.Unlock()
	for _, c := range []struct {
		path string
		want map[string]int
	}{
		{"/api/jobs/ended/history", map[string]int{"": 1, string(scanKind): 1, string(batchKind): 1}},
		{"/api/jobs?kind=scan&kind=scan", map[string]int{string(scanKind): 1}},
		{"/api/jobs/ended/history?kind=scan&kind=scan", map[string]int{string(scanKind): 1}},
		{"/api/jobs?kind=batch&kind=batch", map[string]int{string(batchKind): 1}},
		{"/api/jobs/ended/history?kind=batch&kind=batch", map[string]int{string(batchKind): 1}},
	} {
		mu.Lock()
		clear(asked)
		mu.Unlock()
		r.do(http.MethodGet, c.path, "", scanReader)
		mu.Lock()
		if !reflect.DeepEqual(asked, c.want) {
			t.Errorf("%s asked read %v, want %v", c.path, asked, c.want)
		}
		mu.Unlock()
	}
}

// TestHistoryPagesAKindSet pages jobs.history and jobs.list over a set of
// two kinds: the total counts the set exactly, the next cursor resumes under
// the same set in any order and with a kind repeated, and it does not open
// under another set.
func TestHistoryPagesAKindSet(t *testing.T) {
	r := newRig(t, newFaultStore())
	scan := r.start(t, `{"target":"a"}`)
	eventually(t, "the scan ends", func() bool { return r.state(t, scan.ID) == scheduler.StateEnded })
	batch := r.startBatch(t, `{"target":"b","mode":"review","items":2}`)
	eventually(t, "the batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	const set = "/api/jobs/ended/history?kind=scan&kind=batch&limit=1"
	first := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, set, "", ""))
	if len(first.Items) != 1 || first.Items[0].ID != batch.ID || first.Total != 2 || first.NextCursor == "" {
		t.Fatalf("%s = %+v, want the batch of 2 with a next cursor", set, first)
	}
	next := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, set+"&cursor="+first.NextCursor, "", ""))
	if len(next.Items) != 1 || next.Items[0].ID != scan.ID || next.Total != 2 || next.Offset != 1 || next.NextCursor != "" {
		t.Errorf("the set's page 2 = %+v, want the scan at offset 1 of 2", next)
	}
	for _, same := range []string{"kind=batch&kind=scan", "kind=scan&kind=batch&kind=scan"} {
		resent := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?"+same+"&limit=1&cursor="+first.NextCursor, "", ""))
		if len(resent.Items) != 1 || resent.Items[0].ID != scan.ID || resent.Total != 2 || resent.Offset != 1 {
			t.Errorf("the set's cursor under %s = %+v, want the scan at offset 1 of 2", same, resent)
		}
	}
	if rec := r.do(http.MethodGet, "/api/jobs/ended/history?kind=scan&limit=1&cursor="+first.NextCursor, "", ""); rec.Code != http.StatusBadRequest || code(t, rec) != "cursor_invalid" {
		t.Errorf("the set's cursor under one kind = %d %s, want cursor_invalid", rec.Code, rec.Body)
	}

	live := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=scan&kind=batch&limit=1", "", ""))
	if len(live.Items) != 1 || live.Items[0].ID != scan.ID || live.Total != 2 || live.NextCursor == "" {
		t.Fatalf("jobs.list?kind=scan&kind=batch&limit=1 = %+v, want the scan of 2 with a next cursor", live)
	}
	for _, same := range []string{"kind=scan&kind=batch", "kind=batch&kind=scan", "kind=batch&kind=scan&kind=batch"} {
		resent := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?"+same+"&limit=1&cursor="+live.NextCursor, "", ""))
		if len(resent.Items) != 1 || resent.Items[0].ID != batch.ID || resent.Total != 2 || resent.Offset != 1 {
			t.Errorf("the list cursor under %s = %+v, want the batch at offset 1 of 2", same, resent)
		}
	}
	if rec := r.do(http.MethodGet, "/api/jobs?kind=batch&limit=1&cursor="+live.NextCursor, "", ""); rec.Code != http.StatusBadRequest || code(t, rec) != "cursor_invalid" {
		t.Errorf("the list cursor under one kind = %d %s, want cursor_invalid", rec.Code, rec.Body)
	}
	// Page 2's prev_cursor opens backward, back to the first page.
	second := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=scan&kind=batch&limit=1&cursor="+live.NextCursor, "", ""))
	if second.PrevCursor == "" {
		t.Fatalf("jobs.list page 2 = %+v, want a prev cursor", second)
	}
	back := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=scan&kind=batch&limit=1&cursor="+second.PrevCursor, "", ""))
	if len(back.Items) != 1 || back.Items[0].ID != scan.ID || back.Total != 2 || back.Offset != 0 {
		t.Errorf("jobs.list page 2's prev cursor = %+v, want the scan at offset 0 of 2", back)
	}
	// Followed at a limit larger than the jobs before it, it answers the first
	// page at that limit, as its cursor promises.
	wide := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=scan&kind=batch&limit=2&cursor="+second.PrevCursor, "", ""))
	if len(wide.Items) != 2 || wide.Offset != 0 || wide.PrevCursor != "" {
		t.Errorf("jobs.list page 2's prev cursor at limit 2 = %+v, want the first page, both jobs", wide)
	}
}

// TestHistoryOfNoReadableKind checks jobs.history with no kind named, for a
// caller who may read none of the kinds jobhttp serves: an empty page, with
// no store read, since an empty kind list reads every kind. A caller who
// lost every kind between pages and replays a cursor it was sent gets that
// empty page too, never internal_error: the row opens the cursor before it.
func TestHistoryOfNoReadableKind(t *testing.T) {
	store := newFaultStore()
	r := newRig(t, store)
	var hidden atomic.Bool
	r.api = apiWith(t, r, isAdmin, func(ctx context.Context, kind string) bool {
		cred := httpwire.PrincipalOf(ctx).Credential()
		return cred != noReader && (cred != scanReader || !hidden.Load()) && canRead(ctx, kind)
	})
	scan := r.start(t, `{"target":"a"}`)
	again := r.start(t, `{"target":"b"}`)
	eventually(t, "the scans end", func() bool {
		return r.state(t, scan.ID) == scheduler.StateEnded && r.state(t, again.ID) == scheduler.StateEnded
	})
	first := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?limit=1", "", scanReader))
	if first.NextCursor == "" {
		t.Fatalf("jobs.history?limit=1 as the scan reader = %+v, want a next cursor", first)
	}
	store.Fail(opHistory, errDisk)
	rec := r.do(http.MethodGet, "/api/jobs/ended/history", "", noReader)
	if rec.Code != http.StatusOK {
		t.Fatalf("jobs.history as a reader of no kind = %d %s, want 200 with no store read", rec.Code, rec.Body)
	}
	if page := decode[httpwire.List[jobhttp.Ended]](t, rec); page.Items == nil || len(page.Items) != 0 || page.Total != 0 || page.NextCursor != "" || page.PrevCursor != "" {
		t.Errorf("jobs.history as a reader of no kind = %+v, want an empty page", page)
	}
	hidden.Store(true)
	rec = r.do(http.MethodGet, "/api/jobs/ended/history?limit=1&cursor="+first.NextCursor, "", scanReader)
	if rec.Code != http.StatusOK {
		t.Fatalf("a cursor replayed by a reader who lost every kind = %d %s, want 200 with no store read", rec.Code, rec.Body)
	}
	if page := decode[httpwire.List[jobhttp.Ended]](t, rec); len(page.Items) != 0 || page.Total != 0 || page.NextCursor != "" || page.PrevCursor != "" {
		t.Errorf("a cursor replayed by a reader who lost every kind = %+v, want an empty page", page)
	}
	hidden.Store(false)
	if rec := r.do(http.MethodGet, "/api/jobs/ended/history", "", scanReader); rec.Code != http.StatusServiceUnavailable || code(t, rec) != "store_unavailable" {
		t.Errorf("jobs.history as the scan reader with the store down = %d %s, want store_unavailable: its readable kinds are read", rec.Code, rec.Body)
	}
}

// TestUnreadableKindRefusedBeforeTheStore checks a set naming a kind the
// caller may not read is refused before either row reads the store: with
// every store read failing, the answer is still auth_forbidden.
func TestUnreadableKindRefusedBeforeTheStore(t *testing.T) {
	store := newFaultStore()
	r := newRig(t, store)
	store.Fail(opLive, errDisk)
	store.Fail(opHistory, errDisk)
	for _, path := range []string{"/api/jobs?kind=scan&kind=batch", "/api/jobs/ended/history?kind=batch"} {
		if rec := r.do(http.MethodGet, path, "", scanReader); rec.Code != http.StatusForbidden || code(t, rec) != "auth_forbidden" {
			t.Errorf("%s with the store down = %d %s, want 403 auth_forbidden", path, rec.Code, rec.Body)
		}
	}
}

// TestReadsByKind checks jobs.list and jobs.history against the read check,
// each for the full reader alice and the scan reader: no kind named pages
// every kind the caller may read; a named set of kinds the caller may read
// pages those kinds, whatever their order and repeats; a set naming a kind
// it may not read is refused whole with 403 auth_forbidden.
func TestReadsByKind(t *testing.T) {
	r := newRig(t, newFaultStore())
	scan := r.start(t, `{"target":"a"}`)
	eventually(t, "the scan ends", func() bool { return r.state(t, scan.ID) == scheduler.StateEnded })
	batch := r.startBatch(t, `{"target":"b","mode":"review","items":2}`)
	eventually(t, "the batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	for _, c := range []struct {
		name, path, cred string
		status           int
		code             string
		want             []string
	}{
		{"list every kind as alice", "/api/jobs", "", http.StatusOK, "", []string{scan.ID, batch.ID}},
		{"list every kind as the scan reader", "/api/jobs", scanReader, http.StatusOK, "", []string{scan.ID}},
		{"list a readable kind", "/api/jobs?kind=scan", scanReader, http.StatusOK, "", []string{scan.ID}},
		{"list a readable kind named twice", "/api/jobs?kind=scan&kind=scan", scanReader, http.StatusOK, "", []string{scan.ID}},
		{"list two kinds as alice", "/api/jobs?kind=batch&kind=scan", "", http.StatusOK, "", []string{scan.ID, batch.ID}},
		{"list two kinds in the other order as alice", "/api/jobs?kind=scan&kind=batch", "", http.StatusOK, "", []string{scan.ID, batch.ID}},
		{"list one of two kinds as alice", "/api/jobs?kind=batch&kind=other", "", http.StatusOK, "", []string{batch.ID}},
		{"list an unreadable kind", "/api/jobs?kind=batch", scanReader, http.StatusForbidden, "auth_forbidden", nil},
		{"list only unreadable kinds", "/api/jobs?kind=batch&kind=other", scanReader, http.StatusForbidden, "auth_forbidden", nil},
		{"list a readable and an unreadable kind", "/api/jobs?kind=scan&kind=batch", scanReader, http.StatusForbidden, "auth_forbidden", nil},
		{"history of every kind as alice", "/api/jobs/ended/history", "", http.StatusOK, "", []string{batch.ID, scan.ID}},
		{"history of every kind as the scan reader", "/api/jobs/ended/history", scanReader, http.StatusOK, "", []string{scan.ID}},
		{"history of a readable kind", "/api/jobs/ended/history?kind=scan", scanReader, http.StatusOK, "", []string{scan.ID}},
		{"history of a readable kind named twice", "/api/jobs/ended/history?kind=scan&kind=scan", scanReader, http.StatusOK, "", []string{scan.ID}},
		{"history of two kinds as alice", "/api/jobs/ended/history?kind=batch&kind=scan", "", http.StatusOK, "", []string{batch.ID, scan.ID}},
		{"history of two kinds in the other order as alice", "/api/jobs/ended/history?kind=scan&kind=batch&kind=scan", "", http.StatusOK, "", []string{batch.ID, scan.ID}},
		{"history of one of two kinds as alice", "/api/jobs/ended/history?kind=other&kind=scan", "", http.StatusOK, "", []string{scan.ID}},
		{"history of an unreadable kind", "/api/jobs/ended/history?kind=batch", scanReader, http.StatusForbidden, "auth_forbidden", nil},
		{"history of only unreadable kinds", "/api/jobs/ended/history?kind=batch&kind=other", scanReader, http.StatusForbidden, "auth_forbidden", nil},
		{"history of a readable and an unreadable kind", "/api/jobs/ended/history?kind=scan&kind=batch", scanReader, http.StatusForbidden, "auth_forbidden", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := r.do(http.MethodGet, c.path, "", c.cred)
			if c.code != "" {
				if rec.Code != c.status || code(t, rec) != c.code {
					t.Errorf("%s = %d %s, want %d %s", c.path, rec.Code, rec.Body, c.status, c.code)
				}
				return
			}
			page := decode[httpwire.List[jobhttp.Job]](t, rec)
			if got := ids(page.Items); !slices.Equal(got, c.want) || page.Total != int64(len(c.want)) {
				t.Errorf("%s = %v total %d, want %v", c.path, got, page.Total, c.want)
			}
		})
	}
}

// TestAStoreWrappedAnswerNeverAnswersAWrite checks a store fault holding an
// *httpwire.Error answers a start and a cancel as store_unavailable, never
// as that error's code or text.
func TestAStoreWrappedAnswerNeverAnswersAWrite(t *testing.T) {
	store := newFaultStore()
	r := newRig(t, store)
	wrapped := fmt.Errorf("disk: %w", &httpwire.Error{Code: "job_running", Message: "storemarker"})
	store.Fail(opInsert, wrapped)
	rec := r.do(http.MethodPost, "/api/scans", `{"target":"w"}`, "")
	if rec.Code != http.StatusServiceUnavailable || code(t, rec) != "store_unavailable" || strings.Contains(rec.Body.String(), "storemarker") {
		t.Errorf("a start whose record write fails with a wrapped answer = %d %s, want store_unavailable", rec.Code, rec.Body)
	}
	store.Fail(opInsert, nil)
	// A cancel of a job the executor no longer holds reads its record twice:
	// the row's owner check, then the executor's own read, which fails here.
	ended := seedEnded(t, store, "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0", scheduler.ResultOK)
	store.FailAfter(opGet, 1, fmt.Errorf("disk: %w", &httpwire.Error{Code: "job_unknown", Message: "storemarker"}))
	rec = r.do(http.MethodPost, "/api/jobs/"+ended+"/cancel", "", "")
	store.Fail(opGet, nil)
	if rec.Code != http.StatusServiceUnavailable || code(t, rec) != "store_unavailable" || strings.Contains(rec.Body.String(), "storemarker") {
		t.Errorf("a cancel whose record read fails with a wrapped answer = %d %s, want store_unavailable", rec.Code, rec.Body)
	}
}

// seedEnded writes an ended scan of s:alice, the fixture's default caller,
// straight into store, as an executor that no longer holds it left it, and
// answers its id.
func seedEnded(t *testing.T, store *faultStore, id string, result scheduler.Result, reasons ...scheduler.Reason) string {
	t.Helper()
	if _, _, err := store.Insert(t.Context(), scheduler.Record{ID: scheduler.ID(id), Kind: scanKind, Scope: "target:" + id[:4], Trigger: scheduler.TriggerAPI, Owner: "s:alice", State: scheduler.StateQueued, QueuedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.End(t.Context(), scheduler.ID(id), scheduler.End{Result: result, Reasons: reasons}); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestCoveringJobIDOnlyForAReaderOfEveryKind checks get, list and history
// answer a covered end's covering id only to a caller the read check lets
// read every kind, leave covered_by and the reason's subject out for any
// other, and ask the every-kind check once per request however many covered
// ends it answers.
func TestCoveringJobIDOnlyForAReaderOfEveryKind(t *testing.T) {
	store := newFaultStore()
	r := newRig(t, store)
	var everyKind atomic.Int32
	r.api = apiWith(t, r, isAdmin, func(ctx context.Context, kind string) bool {
		if kind == "" {
			everyKind.Add(1)
		}
		return canRead(ctx, kind)
	})
	const cover = "feedfacefeedfacefeedfacefeedface"
	covered := []scheduler.Reason{{Code: scheduler.ReasonCovered, Subject: cover}}
	one := seedEnded(t, store, "c0ffee00c0ffee00c0ffee00c0ffee00", scheduler.ResultSkipped, covered...)
	seedEnded(t, store, "c1ffee00c0ffee00c0ffee00c0ffee00", scheduler.ResultSkipped, covered...)
	for _, tc := range []struct {
		cred string
		show bool
	}{{"", true}, {scanReader, false}} {
		for _, target := range []string{"/api/jobs/" + one, "/api/jobs?kind=scan", "/api/jobs/ended/history?kind=scan"} {
			everyKind.Store(0)
			rec := r.do(http.MethodGet, target, "", tc.cred)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || strings.Count(body, `"code":"covered"`) == 0 {
				t.Fatalf("GET %s as %q = %d %s, want the covered scans", target, tc.cred, rec.Code, body)
			}
			if got := strings.Contains(body, `"covered_by":"`+cover+`"`) && strings.Contains(body, `"subject":"`+cover+`"`); got != tc.show {
				t.Errorf("GET %s as %q shows the covering id: %v, want %v: %s", target, tc.cred, got, tc.show, body)
			}
			if !tc.show && (strings.Contains(body, `"covered_by"`) || strings.Contains(body, cover)) {
				t.Errorf("GET %s as %q carries covered_by or the id: %s", target, tc.cred, body)
			}
			if n := everyKind.Load(); n != 1 {
				t.Errorf("GET %s as %q asked the every-kind check %d times, want once", target, tc.cred, n)
			}
		}
	}
}
