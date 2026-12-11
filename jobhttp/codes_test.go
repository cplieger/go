package jobhttp_test

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3/httpservertest"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/scheduler/v3"
)

func TestCodeSpecs(t *testing.T) {
	// retry is the catalog's fixed delay: job_recent and job_committing
	// carry theirs on each answer instead.
	want := map[errcode.Code]struct {
		status   int
		noEffect bool
		retry    time.Duration
	}{
		"queue_full":          {http.StatusServiceUnavailable, true, 5 * time.Second},
		"job_capacity":        {http.StatusServiceUnavailable, true, time.Minute},
		"job_recent":          {http.StatusTooManyRequests, true, 0},
		"job_running":         {http.StatusConflict, true, 0},
		"job_unknown":         {http.StatusNotFound, true, 0},
		"job_not_cancellable": {http.StatusConflict, true, 0},
		"job_not_owned":       {http.StatusForbidden, true, 0},
		"job_committing":      {http.StatusConflict, true, 0},
		"line_unknown":        {http.StatusNotFound, true, 0},
		"proposal_unknown":    {http.StatusNotFound, true, 0},
		"job_not_yielded":     {http.StatusConflict, true, 0},
		"job_invalid":         {http.StatusBadRequest, true, 0},
		"job_cursor_stale":    {http.StatusBadRequest, true, 0},
	}
	specs := jobhttp.CodeSpecs()
	if len(specs) != len(want) {
		t.Errorf("CodeSpecs holds %d codes, want %d", len(specs), len(want))
	}
	for c, w := range want {
		s, ok := specs[c]
		if !ok || s.Status != w.status || s.NoEffect != w.noEffect || s.RetryAfter != w.retry || s.Remediation == "" || s.PreLookup || s.Detail != nil {
			t.Errorf("CodeSpecs()[%s] = %+v, %v, want status %d, NoEffect %v, RetryAfter %v, a remediation and no PreLookup or Detail", c, s, ok, w.status, w.noEffect, w.retry)
		}
	}
	if _, ok := specs["store_unavailable"]; ok {
		t.Error("CodeSpecs declares store_unavailable, httpwire's")
	}
	// auth_forbidden, for a named kind the caller may not read, is the
	// app's guard's code, so the app's catalog holds it.
	guard := map[errcode.Code]httpwire.Spec{"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Ask for a role that may read this.", NoEffect: true, PreLookup: true}}
	catalog, err := httpwire.NewCatalog(specs, guard)
	if err != nil {
		t.Fatalf("NewCatalog(CodeSpecs(), guard) = %v", err)
	}

	// The package also writes codes httpwire's catalog and the guard declare.
	written := map[errcode.Code]errcode.Spec{}
	for c := range specs {
		written[c], _ = catalog.Lookup(c)
	}
	for _, c := range []errcode.Code{"store_unavailable", "bad_query", "auth_forbidden"} {
		s, ok := catalog.Lookup(c)
		if !ok {
			t.Fatalf("httpwire's catalog has no %s", c)
		}
		written[c] = s
	}
	httpservertest.CheckCodeSpecs(t, ".", written)
}

func TestCodesMapErrors(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("wrapped once: %w", err) }
	cases := []struct {
		name   string
		setup  func(t *testing.T, r *rig) (method, target, body string)
		code   string
		status int
		retry  time.Duration // 0 is none; -1 is about an hour
	}{
		{"queue_full", func(t *testing.T, r *rig) (string, string, string) {
			resume, err := r.ex.Hold(t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(resume)
			return http.MethodPost, "/api/scans", `{"target":"q"}`
		}, "queue_full", 503, 5 * time.Second},
		{"job_capacity", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opInsert, wrap(scheduler.ErrCapacity))
			return http.MethodPost, "/api/scans", `{"target":"c"}`
		}, "job_capacity", 503, 60 * time.Second},
		{"job_recent", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"fresh"}`)
			eventually(t, "the fresh scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
			return http.MethodPost, "/api/scans", `{"target":"fresh"}`
		}, "job_recent", 429, -1},
		{"store_unavailable on start", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opInsert, errDisk)
			return http.MethodPost, "/api/scans", `{"target":"s"}`
		}, "store_unavailable", 503, 5 * time.Second},
		{"job_unknown on get", func(*testing.T, *rig) (string, string, string) {
			return http.MethodGet, "/api/jobs/nope", ""
		}, "job_unknown", 404, 0},
		{"job_unknown wrapped by the store", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opGet, wrap(scheduler.ErrUnknownJob))
			return http.MethodGet, "/api/jobs/nope", ""
		}, "job_unknown", 404, 0},
		{"store_unavailable on get", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opGet, errDisk)
			return http.MethodGet, "/api/jobs/nope", ""
		}, "store_unavailable", 503, 5 * time.Second},
		{"store_unavailable on get with a non-comparable error", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opGet, sliceError{"disk", "on fire"})
			return http.MethodGet, "/api/jobs/nope", ""
		}, "store_unavailable", 503, 5 * time.Second},
		{"store_unavailable on list", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opLive, errDisk)
			return http.MethodGet, "/api/jobs", ""
		}, "store_unavailable", 503, 5 * time.Second},
		{"job_cursor_stale", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opHistory, wrap(scheduler.ErrCursorInvalid))
			return http.MethodGet, "/api/jobs/ended/history", ""
		}, "job_cursor_stale", 400, 0},
		{"store_unavailable on history", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opHistory, errDisk)
			return http.MethodGet, "/api/jobs/ended/history", ""
		}, "store_unavailable", 503, 5 * time.Second},
		{"job_unknown on cancel", func(*testing.T, *rig) (string, string, string) {
			return http.MethodPost, "/api/jobs/nope/cancel", ""
		}, "job_unknown", 404, 0},
		{"job_not_cancellable", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"done"}`)
			eventually(t, "the scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
			return http.MethodPost, "/api/jobs/" + j.ID + "/cancel", ""
		}, "job_not_cancellable", 409, 0},
		{"job_not_owned", func(t *testing.T, r *rig) (string, string, string) {
			rec := r.do(http.MethodPost, "/api/scans", `{"target":"o","mode":"block"}`, "s:bob")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("bob's start = %d %s, want 202", rec.Code, rec.Body)
			}
			j := decode[jobhttp.Job](t, rec)
			return http.MethodPost, "/api/jobs/" + j.ID + "/cancel", ""
		}, "job_not_owned", 403, 0},
		{"job_committing", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"commit","mode":"commit"}`)
			eventually(t, "the scan commits", func() bool { return r.record(t, j.ID).Phase == "committing" })
			return http.MethodPost, "/api/jobs/" + j.ID + "/cancel", ""
		}, "job_committing", 409, 5 * time.Second},
		{"job_not_yielded", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"w","mode":"block"}`)
			return http.MethodPost, "/api/jobs/" + j.ID + "/wake", ""
		}, "job_not_yielded", 409, 0},
		{"job_unknown on wake", func(*testing.T, *rig) (string, string, string) {
			return http.MethodPost, "/api/jobs/nope/wake", ""
		}, "job_unknown", 404, 0},
		{"store_unavailable on wake", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(opGet, errDisk)
			return http.MethodPost, "/api/jobs/nope/wake", ""
		}, "store_unavailable", 503, 5 * time.Second},
		{"line_unknown", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`)
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/9/dismiss", ""
		}, "line_unknown", 404, 0},
		{"line_unknown wrapped by the store", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`)
			r.store.Fail(opDismiss, wrap(scheduler.ErrUnknownLine))
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/0/dismiss", ""
		}, "line_unknown", 404, 0},
		{"job_unknown on dismiss", func(*testing.T, *rig) (string, string, string) {
			return http.MethodPost, "/api/jobs/nope/lines/0/dismiss", ""
		}, "job_unknown", 404, 0},
		{"store_unavailable on dismiss", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`)
			r.store.Fail(opDismiss, errDisk)
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/0/dismiss", ""
		}, "store_unavailable", 503, 5 * time.Second},
		{"store_unavailable on the dismiss's ownership read", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`)
			r.store.Fail(opGet, errDisk)
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/0/dismiss", ""
		}, "store_unavailable", 503, 5 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, newFaultStore())
			method, target, body := tc.setup(t, r)
			rec := r.do(method, target, body, "")
			if rec.Code != tc.status || code(t, rec) != tc.code {
				t.Fatalf("%s %s = %d %s, want %d %s", method, target, rec.Code, rec.Body, tc.status, tc.code)
			}
			got := rec.Header().Get("Retry-After")
			switch {
			case tc.retry == 0 && got != "":
				t.Errorf("Retry-After %q, want none", got)
			case tc.retry > 0 && got != strconv.Itoa(int(tc.retry/time.Second)):
				t.Errorf("Retry-After %q, want %d", got, int(tc.retry/time.Second))
			case tc.retry < 0:
				if s, err := strconv.Atoi(got); err != nil || s < 3590 || s > 3600 {
					t.Errorf("Retry-After %q, want the window's end about an hour ahead", got)
				}
			}
		})
	}
}

// TestStartBeforeTheLastEndsRead checks a start of a kind with records,
// while the executor's restart read of the last ends fails, answers
// store_unavailable at once and writes no job, as a failed record write
// does.
func TestStartBeforeTheLastEndsRead(t *testing.T) {
	store := newFaultStore()
	store.Fail(opLastEnds, errDisk)
	r := newRig(t, store)
	rec := r.do(http.MethodPost, "/api/scans", `{"target":"restart"}`, "")
	if rec.Code != http.StatusServiceUnavailable || code(t, rec) != "store_unavailable" || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("a start while the last ends read fails = %d %s Retry-After %q, want 503 store_unavailable, 5", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
	if got := store.All(); len(got) != 0 {
		t.Errorf("the refused start wrote %d records, want none", len(got))
	}
}
