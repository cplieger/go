package jobhttp_test

import (
	"context"
	"encoding/json"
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
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

func TestEndpoints(t *testing.T) {
	eps := jobhttp.Endpoints(wirefixture.Read, wirefixture.Write)
	want := []struct {
		name, method, path string
		access             httpwire.Access
		list, keyed        bool
		changes            []string
	}{
		{"jobs.list", http.MethodGet, "/jobs", wirefixture.Read, false, false, []string{"jobs", "job_counts"}},
		{"jobs.get", http.MethodGet, "/jobs/{id}", wirefixture.Read, false, false, []string{"jobs", "job_counts"}},
		{"jobs.history", http.MethodGet, "/jobs/history", wirefixture.Read, true, false, []string{"jobs"}},
		{"jobs.cancel", http.MethodPost, "/jobs/{id}/cancel", wirefixture.Write, false, false, nil},
		{"jobs.wake", http.MethodPost, "/jobs/{id}/wake", wirefixture.Write, false, true, nil},
		{"jobs.dismiss", http.MethodPost, "/jobs/{id}/lines/{n}/dismiss", wirefixture.Write, false, false, nil},
	}
	if len(eps) != len(want) {
		t.Fatalf("Endpoints answered %d rows, want %d", len(eps), len(want))
	}
	for i, w := range want {
		ep := eps[i]
		if ep.Name != w.name || ep.Method != w.method || ep.Path != w.path || ep.Access != w.access || ep.List != w.list || !slices.Equal(ep.Changes, w.changes) || ep.Keyed != w.keyed {
			t.Errorf("row %d = %s %s %s %+v list %v changes %v keyed %v, want %+v", i, ep.Name, ep.Method, ep.Path, ep.Access, ep.List, ep.Changes, ep.Keyed, w)
		}
		if ep.Summary == "" || ep.Description == "" {
			t.Errorf("%s has no summary or description", ep.Name)
		}
	}
	if eps[5].Response != nil {
		t.Errorf("jobs.dismiss answers %v, want 204 with none", eps[5].Response)
	}
	if wake := eps[4]; wake.Response != reflect.TypeFor[jobhttp.Job]() || wake.Result != "" {
		t.Errorf("jobs.wake answers %v with result %q, want the Job and no result read", wake.Response, wake.Result)
	}
}

func TestNewRefusesHalfTheRows(t *testing.T) {
	r := newRig(t, memrecords.New())
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := httpwire.New(table, r.starts(t), fixtureOptions(t, fixtureKeys(t, r.ex))...); err == nil {
		t.Error("New(the job rows with no Bindings) answered no error")
	}
	table.Endpoints = table.Endpoints[len(jobhttp.Endpoints(wirefixture.Read, wirefixture.Write)):]
	if _, err := httpwire.New(table, append(bindings(t, r.ex), r.starts(t)...), fixtureOptions(t, fixtureKeys(t, r.ex))...); err == nil {
		t.Error("New(Bindings with no job rows) answered no error")
	}
}

func TestJobsRowsContract(t *testing.T) {
	r := newRig(t, memrecords.New())
	running := r.start(t, `{"target":"a","mode":"block"}`, "k1")
	queued := r.start(t, `{"target":"b","mode":"block"}`, "k2")
	review := r.startBatch(t, `{"target":"c","mode":"review","items":2}`, "k3")
	r.unblock()
	eventually(t, "every scan ends", func() bool {
		return r.state(t, running.ID) == scheduler.StateEnded && r.state(t, queued.ID) == scheduler.StateEnded && r.state(t, review.ID) == scheduler.StateEnded
	})
	blocked := newRig(t, r.store)
	live := blocked.start(t, `{"target":"d","mode":"block"}`, "k4")
	get := func(target string) *http.Request { return request(http.MethodGet, target, "", "", "") }
	post := func(target string) *http.Request { return request(http.MethodPost, target, "", "", "") }
	cases := []httpwiretest.Case{
		{Row: "jobs.list", Request: get("/api/jobs")},
		{Row: "jobs.list", Request: get("/api/jobs?kind=scan")},
		{Row: "jobs.list", Request: get("/api/jobs?idempotency_key=k1")},
		{Row: "jobs.get", Request: get("/api/jobs/" + review.ID)},
		{Row: "jobs.get", Request: get("/api/jobs/" + live.ID)},
		{Row: "jobs.get", Request: get("/api/jobs/nope")},
		{Row: "jobs.history", Request: get("/api/jobs/history")},
		{Row: "jobs.history", Request: get("/api/jobs/history?kind=scan&limit=1")},
		{Row: "jobs.history", Request: get("/api/jobs/history?cursor=garbled")},
		{Row: "jobs.cancel", Request: post("/api/jobs/" + live.ID + "/cancel")},
		{Row: "jobs.cancel", Request: post("/api/jobs/" + review.ID + "/cancel")},
		{Row: "jobs.cancel", Request: post("/api/jobs/nope/cancel")},
		{Row: "jobs.wake", Request: request(http.MethodPost, "/api/jobs/"+live.ID+"/wake", "", "", "w1")},
		{Row: "jobs.wake", Request: request(http.MethodPost, "/api/jobs/nope/wake", "", "", "w2")},
		{Row: "jobs.dismiss", Request: post("/api/jobs/" + review.ID + "/lines/0/dismiss")},
		{Row: "jobs.dismiss", Request: post("/api/jobs/" + review.ID + "/lines/7/dismiss")},
		{Row: wirefixture.StartRow, Request: request(http.MethodPost, "/api/scans", `{"target":"e"}`, "", "k5")},
		{Row: wirefixture.StartRow, Request: request(http.MethodPost, "/api/scans", `{"target":"e"}`, "", "k5")},
		{Row: wirefixture.StartRow, Request: request(http.MethodPost, "/api/scans", `{"target":"e"}`, "", "k7")},
		{Row: wirefixture.BatchRow, Request: request(http.MethodPost, "/api/batches", `{"target":"f","items":2}`, "", "k6")},
	}
	httpwiretest.Contract(t, blocked.api, cases)
}

func TestJobsListLiveView(t *testing.T) {
	r := newRig(t, memrecords.New())
	running := r.start(t, `{"target":"a","mode":"progress"}`, "k1")
	eventually(t, "the first scan reports", func() bool { return r.ex.Live()[scheduler.ID(running.ID)].Total == 10 })
	second := r.start(t, `{"target":"b","mode":"block"}`, "k2")
	third := r.start(t, `{"target":"c","mode":"block"}`, "k3")
	if second.Position == nil || *second.Position != 0 || third.Position == nil || *third.Position != 1 {
		t.Errorf("queued starts answered positions %v and %v, want 0 and 1", second.Position, third.Position)
	}

	list := decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs", "", "", ""))
	byID := map[string]jobhttp.Job{}
	for _, j := range list.Jobs {
		byID[j.ID] = j
	}
	if len(byID) != 3 {
		t.Fatalf("jobs.list answered %d jobs, want 3: %+v", len(byID), list.Jobs)
	}
	run := byID[running.ID]
	if run.State != scheduler.StateRunning || run.Position != nil || run.Done == nil || *run.Done != 3 || run.Total == nil || *run.Total != 10 {
		t.Errorf("the running job = %+v, want running with done 3 of 10 and no position", run)
	}
	q := byID[third.ID]
	if q.State != scheduler.StateQueued || q.Position == nil || *q.Position != r.ex.Live()[scheduler.ID(third.ID)].Position || q.Done != nil || q.Total != nil {
		t.Errorf("the queued job = %+v, want queued at its live position with no counts", q)
	}
	if run.Lines != nil {
		t.Errorf("the running scan carries line counts %+v, which only a batch has", run.Lines)
	}
	batch := r.startBatch(t, `{"target":"d","mode":"block","items":2}`, "k5")
	if batch.Lines == nil || *batch.Lines != (jobhttp.LineCounts{Queued: 2}) {
		t.Errorf("the started batch's line counts = %+v, want 2 queued", batch.Lines)
	}
	r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/cancel", "", "", "")
	lines := r.startBatch(t, `{"target":"l","mode":"line","items":2}`, "k6")
	eventually(t, "the batch's first line runs", func() bool {
		for _, j := range decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs", "", "", "")).Jobs {
			if j.ID == lines.ID {
				return j.Lines != nil && *j.Lines == (jobhttp.LineCounts{Queued: 1, Running: 1})
			}
		}
		return false
	})
	if body := r.do(http.MethodGet, "/api/jobs", "", "", "").Body.String(); strings.Contains(body, `"phases"`) || strings.Contains(body, `"facts"`) {
		t.Errorf("jobs.list carries phases or facts: %s", body)
	}

	if scans := decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs?kind=other", "", "", "")); len(scans.Jobs) != 0 {
		t.Errorf("jobs.list?kind=other answered %d jobs, want 0", len(scans.Jobs))
	}
	if rec := r.do(http.MethodGet, "/api/jobs?idempotency_key=k2", "", "", ""); code(t, rec) != "bad_query" {
		t.Errorf("jobs.list?idempotency_key=k2 answered %d %s, want bad_query: a resend with the key is the result lookup", rec.Code, rec.Body)
	}

	r.unblock()
	eventually(t, "every scan ends", func() bool { return r.state(t, third.ID) == scheduler.StateEnded })
	list = decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs", "", "", ""))
	for _, j := range list.Jobs {
		if j.State != scheduler.StateEnded || j.Position != nil || j.Done != nil || j.Total != nil || j.Until != nil || j.EndedAt == nil || j.Result == "" {
			t.Errorf("an ended job in the live view = %+v, want its end and no live counts", j)
		}
	}
	if len(list.Jobs) != 5 {
		t.Errorf("the live view holds %d ended jobs, want the 3 scans and the 2 batches", len(list.Jobs))
	}
}

func TestYieldedJobCarriesUntil(t *testing.T) {
	r := newRig(t, memrecords.New())
	j := r.start(t, `{"target":"y","mode":"yield"}`, "k1")
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(j.ID)].Until.IsZero() })
	got := decode[jobhttp.Detail](t, r.do(http.MethodGet, "/api/jobs/"+j.ID, "", "", ""))
	want := r.ex.Live()[scheduler.ID(j.ID)].Until
	if got.Until == nil || !got.Until.Equal(want) {
		t.Errorf("jobs.get until = %v, want the live part's %v", got.Until, want)
	}
}

func TestJobsGetAndHistory(t *testing.T) {
	r := newRig(t, memrecords.New())
	var ids []string
	for _, target := range []string{"a", "b", "c"} {
		j := r.startBatch(t, `{"target":"`+target+`","mode":"review","items":2}`, "k"+target)
		eventually(t, "the scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
		ids = append(ids, j.ID)
	}

	d := decode[jobhttp.Detail](t, r.do(http.MethodGet, "/api/jobs/"+ids[0], "", "", ""))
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

	page := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/history?limit=2", "", "", ""))
	if len(page.Items) != 2 || page.Items[0].ID != ids[2] || page.Items[1].ID != ids[1] || page.Total != 3 || page.Offset != 0 || page.NextCursor == "" || page.PrevCursor != "" {
		t.Fatalf("history page 1 = %+v, want the two newest of 3 with a next cursor", page)
	}
	if string(page.Items[0].Facts) != `{"seen":2}` || len(page.Items[0].Phases) == 0 || page.Items[0].Lines == nil || *page.Items[0].Lines != (jobhttp.LineCounts{Review: 2}) {
		t.Errorf("a history item = %+v, want its facts, phases and line counts", page.Items[0])
	}
	next := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/history?limit=2&cursor="+page.NextCursor, "", "", ""))
	if len(next.Items) != 1 || next.Items[0].ID != ids[0] || next.Offset != 2 || next.Total != 3 || next.NextCursor != "" || next.PrevCursor == "" {
		t.Fatalf("history page 2 = %+v, want the oldest at offset 2", next)
	}
	back := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/history?limit=2&cursor="+next.PrevCursor, "", "", ""))
	if len(back.Items) != 2 || back.Items[0].ID != ids[2] || back.Offset != 0 {
		t.Errorf("history back = %+v, want page 1 again", back)
	}
	if other := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/history?kind=other", "", "", "")); len(other.Items) != 0 || other.Total != 0 {
		t.Errorf("history?kind=other = %+v, want empty", other)
	}
	if rec := r.do(http.MethodGet, "/api/jobs/history?limit=2&cursor="+page.NextCursor, "", "s:bob", ""); rec.Code != http.StatusBadRequest || code(t, rec) != "cursor_invalid" {
		t.Errorf("another principal's cursor answered %d %s, want cursor_invalid", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodGet, "/api/jobs/history?kind=scan&limit=2&cursor="+page.NextCursor, "", "", ""); rec.Code != http.StatusBadRequest || code(t, rec) != "cursor_invalid" {
		t.Errorf("a cursor sent for another kind answered %d %s, want cursor_invalid", rec.Code, rec.Body)
	}
}

func TestCancelAndDismissRows(t *testing.T) {
	r := newRig(t, memrecords.New())
	running := r.start(t, `{"target":"a","mode":"block"}`, "k1")
	queued := r.start(t, `{"target":"b","mode":"block"}`, "k2")
	eventually(t, "the first scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })

	cancel := func(id string) jobhttp.Stopping {
		t.Helper()
		rec := r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", "", "")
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

	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`, "k3")
	eventually(t, "the batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	dismiss := func(n string) int {
		return r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/"+n+"/dismiss", "", "", "").Code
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
	d := decode[jobhttp.Detail](t, r.do(http.MethodGet, "/api/jobs/"+batch.ID, "", "", ""))
	if d.Lines[1].State != jobhttp.LineSkipped {
		t.Errorf("jobs.get after dismiss shows line 1 %s", d.Lines[1].State)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/-1/dismiss", "", "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("dismiss line -1 = %d, want 404", rec.Code)
	}
}

// TestCancelRepeatAfterEndAnswersNotStopping stays red until scheduler's
// Executor.Cancel answers stopping false for an ended job: jobs.cancel
// passes Cancel's stopping through as given.
func TestCancelRepeatAfterEndAnswersNotStopping(t *testing.T) {
	r := newRig(t, memrecords.New())
	running := r.start(t, `{"target":"a","mode":"block"}`, "k1")
	eventually(t, "the scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	if rec := r.do(http.MethodPost, "/api/jobs/"+running.ID+"/cancel", "", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body)
	}
	eventually(t, "the scan ends", func() bool { return r.state(t, running.ID) == scheduler.StateEnded })
	rec := r.do(http.MethodPost, "/api/jobs/"+running.ID+"/cancel", "", "", "")
	if s := decode[jobhttp.Stopping](t, rec); rec.Code != http.StatusOK || s.Stopping {
		t.Errorf("a repeat cancel after the end = %d stopping %v, want 200 not stopping", rec.Code, s.Stopping)
	}
}

func TestWakeRow(t *testing.T) {
	r := newRig(t, memrecords.New())
	y := r.start(t, `{"target":"y","mode":"yield"}`, "k1")
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	rec := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", "", "w1")
	if rec.Code != http.StatusOK {
		t.Fatalf("wake = %d %s, want 200", rec.Code, rec.Body)
	}
	woken := decode[jobhttp.Job](t, rec)
	if woken.ID != y.ID || woken.Until != nil && woken.Until.After(time.Now()) {
		t.Errorf("wake answered %+v, want the job with its until brought to now", woken)
	}
	eventually(t, "the woken scan ends", func() bool { return r.state(t, y.ID) == scheduler.StateEnded })
	if again := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", "", "w1"); again.Code != http.StatusOK || again.Body.String() != rec.Body.String() {
		t.Errorf("a resend of the wake = %d %s, want the kept answer %s", again.Code, again.Body, rec.Body)
	}

	failing := r.start(t, `{"target":"z","mode":"yield"}`, "k3")
	eventually(t, "the third scan yields", func() bool { return !r.ex.Live()[scheduler.ID(failing.ID)].Until.IsZero() })
	r.store.Fail(memrecords.OpGet, errDisk)
	if rec := r.do(http.MethodPost, "/api/jobs/"+failing.ID+"/wake", "", "", "w5"); rec.Code != http.StatusServiceUnavailable || code(t, rec) != "store_unavailable" {
		t.Errorf("waking over a failing read = %d %s, want 503 store_unavailable", rec.Code, rec.Body)
	}
	r.store.Fail(memrecords.OpGet, nil)
	if !r.ex.Live()[scheduler.ID(failing.ID)].Until.After(time.Now().Add(30 * time.Minute)) {
		t.Error("a wake that answered store_unavailable woke the job")
	}
	running := r.start(t, `{"target":"a","mode":"block"}`, "k2")
	eventually(t, "the second scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	if rec := r.do(http.MethodPost, "/api/jobs/"+running.ID+"/wake", "", "", "w2"); rec.Code != http.StatusConflict || code(t, rec) != "job_not_yielded" {
		t.Errorf("waking a running job = %d %s, want 409 job_not_yielded", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", "", "w3"); rec.Code != http.StatusConflict || code(t, rec) != "job_not_yielded" {
		t.Errorf("waking an ended job = %d %s, want 409 job_not_yielded", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodPost, "/api/jobs/nope/wake", "", "", "w4"); rec.Code != http.StatusNotFound || code(t, rec) != "job_unknown" {
		t.Errorf("waking an unknown job = %d %s, want 404 job_unknown", rec.Code, rec.Body)
	}
}

// TestWakeReplayIsRecheckedForTheCaller checks a jobs.wake resend replays
// its kept answer only to a caller the live wake would still let act on the
// job: once the admin predicate or the read check refuses the caller, the
// resend answers as a live wake would, and the kept answer replays again
// once they allow it.
func TestWakeReplayIsRecheckedForTheCaller(t *testing.T) {
	r := newRig(t, memrecords.New())
	var adminOff, readOff atomic.Bool
	adminNow := func(ctx context.Context) bool { return !adminOff.Load() && isAdmin(ctx) }
	readNow := func(ctx context.Context, kind string) bool { return !readOff.Load() && canRead(ctx, kind) }
	r.api = apiWith(t, r, adminNow, readNow)
	wake := func(id, cred, key string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/wake", "", cred, key)
	}
	yielded := func(id string) func() bool {
		return func() bool { return r.ex.Live()[scheduler.ID(id)].Until.After(time.Now().Add(30 * time.Minute)) }
	}
	envelope := func(rec *httptest.ResponseRecorder) (int, httpwire.Envelope) {
		t.Helper()
		env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if err != nil {
			t.Fatalf("decode envelope from %d %q: %v", rec.Code, rec.Body, err)
		}
		env.RequestID = ""
		return rec.Code, env
	}

	y := r.start(t, `{"target":"y","mode":"yield"}`, "k1")
	eventually(t, "alice's scan yields", yielded(y.ID))
	byAdmin := wake(y.ID, admin, "w1")
	if byAdmin.Code != http.StatusOK {
		t.Fatalf("the admin waking alice's scan = %d %s, want 200", byAdmin.Code, byAdmin.Body)
	}
	adminOff.Store(true)
	if rec := wake(y.ID, admin, "w1"); rec.Code != http.StatusForbidden || code(t, rec) != "job_not_owned" {
		t.Errorf("the admin's resend once the predicate refuses it = %d %s, want 403 job_not_owned as a live wake", rec.Code, rec.Body)
	}
	adminOff.Store(false)
	if rec := wake(y.ID, admin, "w1"); rec.Code != http.StatusOK || rec.Body.String() != byAdmin.Body.String() {
		t.Errorf("the admin's resend once the predicate allows it again = %d %s, want the kept answer %s", rec.Code, rec.Body, byAdmin.Body)
	}

	z := r.start(t, `{"target":"z","mode":"yield"}`, "k2")
	eventually(t, "alice's second scan yields", yielded(z.ID))
	byStarter := wake(z.ID, "", "w2")
	if byStarter.Code != http.StatusOK {
		t.Fatalf("alice waking her scan = %d %s, want 200", byStarter.Code, byStarter.Body)
	}
	readOff.Store(true)
	wantCode, want := envelope(wake("0123456789abcdef0123456789abcdef", "", "w3"))
	if gotCode, got := envelope(wake(z.ID, "", "w2")); wantCode != http.StatusNotFound || gotCode != wantCode || !reflect.DeepEqual(got, want) {
		t.Errorf("alice's resend once the read check refuses the kind = %d %+v, want %d %+v as an unknown id", gotCode, got, wantCode, want)
	}
	readOff.Store(false)
	if rec := wake(z.ID, "", "w2"); rec.Code != http.StatusOK || rec.Body.String() != byStarter.Body.String() {
		t.Errorf("alice's resend once the read check allows it again = %d %s, want the kept answer %s", rec.Code, rec.Body, byStarter.Body)
	}
}

// TestReadOnlyPrincipalCannotWrite serves a principal holding only the read
// access against every write row: each is refused before it acts.
func TestReadOnlyPrincipalCannotWrite(t *testing.T) {
	r := newRig(t, memrecords.New())
	y := r.start(t, `{"target":"y","mode":"yield"}`, "k1")
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`, "k2")
	eventually(t, "the batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	if rec := r.do(http.MethodGet, "/api/jobs/"+y.ID, "", readOnly, ""); rec.Code != http.StatusOK {
		t.Fatalf("jobs.get as the reader = %d %s, want 200", rec.Code, rec.Body)
	}
	for _, w := range []struct{ row, target, key string }{
		{"jobs.cancel", "/api/jobs/" + y.ID + "/cancel", ""},
		{"jobs.wake", "/api/jobs/" + y.ID + "/wake", "w1"},
		{"jobs.dismiss", "/api/jobs/" + batch.ID + "/lines/1/dismiss", ""},
		{wirefixture.StartRow, "/api/scans", "k3"},
	} {
		body := ""
		if w.row == wirefixture.StartRow {
			body = `{"target":"r"}`
		}
		if rec := r.do(http.MethodPost, w.target, body, readOnly, w.key); rec.Code != http.StatusForbidden || code(t, rec) != "auth_forbidden" {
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
	r := newRig(t, memrecords.New())
	j := r.startBatch(t, `{"target":"a","mode":"review","items":1}`, "k1")
	eventually(t, "the scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
	rec := r.record(t, j.ID)
	var raw map[string]any
	if err := json.Unmarshal(r.do(http.MethodGet, "/api/jobs/"+j.ID, "", "", "").Body.Bytes(), &raw); err != nil {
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
	store := memrecords.New()
	recs := &restated{Records: store}
	r := newRigOver(t, store, recs)
	check := func(t *testing.T, id, what string) {
		t.Helper()
		defer recs.set("")
		for _, state := range []string{scheduler.StateEnded, scheduler.StateQueued} {
			recs.set(state)
			get := r.do(http.MethodGet, "/api/jobs/"+id, "", "", "")
			list := r.do(http.MethodGet, "/api/jobs", "", "", "")
			jobs := []jobhttp.JobCore{decode[jobhttp.Detail](t, get).JobCore}
			for _, j := range decode[jobhttp.JobList](t, list).Jobs {
				jobs = append(jobs, j.JobCore)
			}
			for _, j := range jobs {
				if string(j.State) != state || j.Done != nil || j.Total != nil || j.Until != nil || (state == scheduler.StateEnded && j.Position != nil) {
					t.Errorf("%s job read %s = %+v, want %s with no running counts or until, and no position once ended", what, state, j, state)
				}
			}
		}
	}

	prog := r.start(t, `{"target":"p","mode":"progress"}`, "k1")
	eventually(t, "the scan reports", func() bool { return r.ex.Live()[scheduler.ID(prog.ID)].Total == 10 })
	check(t, prog.ID, "a reporting")
	r.unblock()
	eventually(t, "the scan ends", func() bool { return r.state(t, prog.ID) == scheduler.StateEnded })

	y := r.start(t, `{"target":"y","mode":"yield"}`, "k2")
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	check(t, y.ID, "a yielded")
}

func TestJobWritesAreTheOwnersOrAnAdmins(t *testing.T) {
	r := newRig(t, memrecords.New())
	cancel := func(id, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", cred, "")
	}
	wake := func(id, cred, key string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/wake", "", cred, key)
	}
	dismiss := func(id, n, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/lines/"+n+"/dismiss", "", cred, "")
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

	mine := r.start(t, `{"target":"a","mode":"block"}`, "k1")
	eventually(t, "alice's scan runs", func() bool { return r.state(t, mine.ID) == scheduler.StateRunning })
	refused("bob cancelling alice's job", cancel(mine.ID, "s:bob"))
	if got := r.state(t, mine.ID); got != scheduler.StateRunning {
		t.Errorf("alice's job after bob's cancel is %s, want running", got)
	}
	if rec := cancel(mine.ID, ""); rec.Code != http.StatusOK {
		t.Errorf("alice cancelling her own job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's scan ends", func() bool { return r.state(t, mine.ID) == scheduler.StateEnded })

	other := r.start(t, `{"target":"b","mode":"block"}`, "k2")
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

	y := r.start(t, `{"target":"y","mode":"yield"}`, "k3")
	eventually(t, "alice's scan yields", func() bool { return yielded(y.ID) })
	refused("bob waking alice's job", wake(y.ID, "s:bob", "w1"))
	if !yielded(y.ID) {
		t.Error("bob's refused wake woke alice's job")
	}
	if rec := wake(y.ID, admin, "w2"); rec.Code != http.StatusOK {
		t.Errorf("the admin waking alice's job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's woken scan ends", func() bool { return r.state(t, y.ID) == scheduler.StateEnded })

	ty, err := r.ex.Start(t.Context(), scheduler.Job[payload]{Kind: scanKind, Scope: "target:ty", Trigger: scheduler.TriggerSchedule, Payload: payload{Mode: modeYield}})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the timer job yields", func() bool { return yielded(string(ty.Job)) })
	refused("alice waking a timer job", wake(string(ty.Job), "", "w3"))
	if !yielded(string(ty.Job)) {
		t.Error("alice's refused wake woke the timer job")
	}

	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`, "k4")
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

	if _, err := jobhttp.Bindings(r.ex, nil, canRead); err == nil {
		t.Error("Bindings with no admin predicate = nil error, want a refusal")
	}
	if _, err := jobhttp.Bindings(r.ex, isAdmin, nil); err == nil {
		t.Error("Bindings with no read check = nil error, want a refusal")
	}
	for _, k := range []struct {
		what  string
		admin func(context.Context) bool
		read  func(context.Context, string) bool
		other httpwire.IdempotencyStore
	}{{"no admin predicate", nil, canRead, newKeptStore()}, {"no read check", isAdmin, nil, newKeptStore()}, {"no store", isAdmin, canRead, nil}} {
		if _, err := jobhttp.Keys(r.ex, k.admin, k.read, k.other, wirefixture.StartRow); err == nil {
			t.Errorf("Keys with %s = nil error, want a refusal", k.what)
		}
	}
}

// TestAdminIsAskedOnlyOfANonStarter checks the admin predicate runs only for
// a caller who did not start the job, once per write, so an app that records
// a refusal in its predicate records each job_not_owned and no starter's act.
func TestAdminIsAskedOnlyOfANonStarter(t *testing.T) {
	r := newRig(t, memrecords.New())
	var mu sync.Mutex
	var asked []string
	counting := func(ctx context.Context) bool {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, httpwire.CredentialOf(ctx))
		return isAdmin(ctx)
	}
	rows, err := jobhttp.Bindings(r.ex, counting, canRead)
	if err != nil {
		t.Fatal(err)
	}
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(table, append(rows, r.starts(t)...), fixtureOptions(t, fixtureKeys(t, r.ex))...); err != nil {
		t.Fatal(err)
	}
	askedOf := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}

	batch := r.startBatch(t, `{"target":"c","mode":"review","items":2}`, "k1")
	eventually(t, "alice's batch ends", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
	if rec := r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/0/dismiss", "", "", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("alice dismissing her own line = %d %s, want 204", rec.Code, rec.Body)
	}
	y := r.start(t, `{"target":"y","mode":"yield"}`, "k2")
	eventually(t, "alice's scan yields", func() bool {
		return r.ex.Live()[scheduler.ID(y.ID)].Until.After(time.Now().Add(30 * time.Minute))
	})
	if rec := r.do(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", "", "w1"); rec.Code != http.StatusOK {
		t.Fatalf("alice waking her own job = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's woken scan ends", func() bool { return r.state(t, y.ID) == scheduler.StateEnded })
	if got := askedOf(); len(got) != 0 {
		t.Errorf("the starter's dismiss and wake asked the predicate for %q, want never", got)
	}

	if rec := r.do(http.MethodPost, "/api/jobs/"+batch.ID+"/lines/1/dismiss", "", "s:bob", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("bob dismissing alice's line = %d %s, want 403", rec.Code, rec.Body)
	}
	if got := askedOf(); !slices.Equal(got, []string{"s:bob"}) {
		t.Errorf("bob's refused dismiss asked the predicate for %q, want once for s:bob", got)
	}
}

// TestProposingJobIsCancelledByAnAdminOnly checks a proposing kind's job,
// which holds its starter's proposal, is cancelled by an admin only, while
// the starter of any other kind's job still cancels it.
func TestProposingJobIsCancelledByAnAdminOnly(t *testing.T) {
	r := newPlanRig(t, nil)
	cancel := func(id, cred string) *httptest.ResponseRecorder {
		return r.do(http.MethodPost, "/api/jobs/"+id+"/cancel", "", cred, "")
	}
	plan := r.start(t, `{"target":"a","mode":"block"}`, "k1")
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

	batch := r.startBatch(t, `{"target":"b","mode":"line","items":2}`, "k2")
	eventually(t, "alice's batch runs", func() bool { return r.state(t, batch.ID) == scheduler.StateRunning })
	if rec := cancel(batch.ID, ""); rec.Code != http.StatusOK {
		t.Errorf("alice cancelling her own batch = %d %s, want 200", rec.Code, rec.Body)
	}
	eventually(t, "alice's cancel ends her batch", func() bool { return r.state(t, batch.ID) == scheduler.StateEnded })
}

// TestHiddenKindsJobsAreAbsent checks a job of a kind the read check hides
// from the caller is absent from every row: the reads leave it out of their
// items and totals, and jobs.get and the write rows answer it exactly as an
// id no record holds.
func TestHiddenKindsJobsAreAbsent(t *testing.T) {
	r := newRig(t, memrecords.New())
	scan := r.start(t, `{"target":"a"}`, "k1")
	batch := r.startBatch(t, `{"target":"b","mode":"review","items":2}`, "k2")
	eventually(t, "both jobs end", func() bool {
		return r.state(t, scan.ID) == scheduler.StateEnded && r.state(t, batch.ID) == scheduler.StateEnded
	})
	ids := func(jobs []jobhttp.Job) []string {
		var out []string
		for i := range jobs {
			out = append(out, jobs[i].ID)
		}
		return out
	}

	if l := decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs", "", scanReader, "")); !slices.Equal(ids(l.Jobs), []string{scan.ID}) {
		t.Errorf("jobs.list as the scan reader = %v, want only the scan %s", ids(l.Jobs), scan.ID)
	}
	if l := decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs?kind=batch", "", scanReader, "")); len(l.Jobs) != 0 {
		t.Errorf("jobs.list?kind=batch as the scan reader = %v, want none", ids(l.Jobs))
	}
	if l := decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs", "", "", "")); len(l.Jobs) != 2 {
		t.Errorf("jobs.list as alice = %v, want both jobs", ids(l.Jobs))
	}
	for _, q := range []struct {
		query string
		want  []string
	}{{"?kind=batch", nil}, {"?kind=scan", []string{scan.ID}}} {
		page := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/history"+q.query, "", scanReader, ""))
		var got []string
		for i := range page.Items {
			got = append(got, page.Items[i].ID)
		}
		if !slices.Equal(got, q.want) || page.Total != int64(len(q.want)) {
			t.Errorf("jobs.history%s as the scan reader = %v total %d, want %v", q.query, got, page.Total, q.want)
		}
	}

	if rec := r.do(http.MethodGet, "/api/jobs/history", "", scanReader, ""); rec.Code != http.StatusBadRequest || code(t, rec) != "bad_query" || !strings.Contains(rec.Body.String(), `"path":"kind"`) {
		t.Errorf("jobs.history of every kind as the scan reader = %d %s, want 400 bad_query naming kind", rec.Code, rec.Body)
	}
	if page := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/history", "", "", "")); page.Total != 2 {
		t.Errorf("jobs.history of every kind as alice = total %d, want 2", page.Total)
	}

	unknown := func(rec *httptest.ResponseRecorder) (int, httpwire.Envelope) {
		t.Helper()
		env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if err != nil {
			t.Fatalf("decode envelope from %d %q: %v", rec.Code, rec.Body, err)
		}
		env.RequestID = ""
		return rec.Code, env
	}
	for _, w := range []struct{ method, path, unknownKey, hiddenKey string }{
		{http.MethodGet, "/api/jobs/%s", "", ""},
		{http.MethodPost, "/api/jobs/%s/cancel", "", ""},
		{http.MethodPost, "/api/jobs/%s/wake", "w1", "w2"},
		{http.MethodPost, "/api/jobs/%s/lines/0/dismiss", "", ""},
	} {
		wantCode, want := unknown(r.do(w.method, strings.Replace(w.path, "%s", "0123456789abcdef0123456789abcdef", 1), "", scanReader, w.unknownKey))
		gotCode, got := unknown(r.do(w.method, strings.Replace(w.path, "%s", batch.ID, 1), "", scanReader, w.hiddenKey))
		if wantCode != http.StatusNotFound || gotCode != wantCode || !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s of the hidden batch = %d %+v, want %d %+v as an unknown id", w.method, w.path, gotCode, got, wantCode, want)
		}
	}
	if rec := r.record(t, batch.ID); rec.Lines[0].State != scheduler.LineReview {
		t.Errorf("the scan reader's dismiss moved the hidden batch's line 0: %+v", rec.Lines[0])
	}
}

// TestJobsListAsksReadOncePerKind lists a scan and two batch jobs as the
// scan reader: the read check is asked once for each kind, so an app that
// records each refused read records one line for the request.
func TestJobsListAsksReadOncePerKind(t *testing.T) {
	r := newRig(t, memrecords.New())
	var mu sync.Mutex
	asked := map[string]int{}
	r.api = apiWith(t, r, isAdmin, func(ctx context.Context, kind string) bool {
		if httpwire.CredentialOf(ctx) == scanReader {
			mu.Lock()
			asked[kind]++
			mu.Unlock()
		}
		return canRead(ctx, kind)
	})
	scan := r.start(t, `{"target":"a"}`, "k1")
	r.startBatch(t, `{"target":"b","mode":"review","items":2}`, "k2")
	r.startBatch(t, `{"target":"c","mode":"review","items":2}`, "k3")
	if l := decode[jobhttp.JobList](t, r.do(http.MethodGet, "/api/jobs", "", scanReader, "")); len(l.Jobs) != 1 || l.Jobs[0].ID != scan.ID {
		t.Errorf("jobs.list as the scan reader = %+v, want only the scan %s", l.Jobs, scan.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]int{string(scanKind): 1, string(batchKind): 1}; !reflect.DeepEqual(asked, want) {
		t.Errorf("jobs.list asked read %v, want once per kind %v", asked, want)
	}
}
