package jobhttp_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpserver/v2/httpservertest"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

func TestCodeSpecs(t *testing.T) {
	want := map[httpserver.ErrorCode]struct {
		status   int
		noEffect bool
	}{
		"queue_full":          {http.StatusServiceUnavailable, true},
		"job_capacity":        {http.StatusServiceUnavailable, true},
		"job_recent":          {http.StatusTooManyRequests, true},
		"job_running":         {http.StatusConflict, true},
		"job_unknown":         {http.StatusNotFound, true},
		"job_not_cancellable": {http.StatusConflict, true},
		"job_not_owned":       {http.StatusForbidden, true},
		"job_committing":      {http.StatusConflict, true},
		"line_unknown":        {http.StatusNotFound, true},
		"proposal_unknown":    {http.StatusNotFound, true},
		"job_not_yielded":     {http.StatusConflict, true},
	}
	specs := jobhttp.CodeSpecs()
	if len(specs) != len(want) {
		t.Errorf("CodeSpecs holds %d codes, want %d", len(specs), len(want))
	}
	for c, w := range want {
		s, ok := specs[c]
		if !ok || s.Status != w.status || s.NoEffect != w.noEffect || s.Remediation == "" {
			t.Errorf("CodeSpecs()[%s] = %+v, %v, want status %d, NoEffect %v and a remediation", c, s, ok, w.status, w.noEffect)
		}
	}
	if _, ok := specs["store_unavailable"]; ok {
		t.Error("CodeSpecs declares store_unavailable, the recovery gate's")
	}
	if err := httpwire.NewCatalog().AddOwned(specs); err != nil {
		t.Errorf("AddOwned(CodeSpecs()) = %v", err)
	}

	// The package also writes codes httpwire's catalog declares.
	written := maps.Clone(specs)
	catalog := httpwire.NewCatalog()
	for _, c := range []httpserver.ErrorCode{"store_unavailable", "cursor_invalid", "bad_body"} {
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
			resume, err := r.ex.Hold(context.Background(), true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(resume)
			return http.MethodPost, "/api/scans", `{"target":"q"}`
		}, "queue_full", 503, 5 * time.Second},
		{"job_capacity", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpInsert, wrap(scheduler.ErrCapacity))
			return http.MethodPost, "/api/scans", `{"target":"c"}`
		}, "job_capacity", 503, 60 * time.Second},
		{"store_unavailable on insert", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpInsert, errDisk)
			return http.MethodPost, "/api/scans", `{"target":"s"}`
		}, "store_unavailable", 503, 0},
		{"job_recent", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"fresh"}`, "f1")
			eventually(t, "the fresh scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
			return http.MethodPost, "/api/scans", `{"target":"fresh"}`
		}, "job_recent", 429, -1},
		{"job_unknown on get", func(*testing.T, *rig) (string, string, string) {
			return http.MethodGet, "/api/jobs/nope", ""
		}, "job_unknown", 404, 0},
		{"job_unknown wrapped by the store", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpGet, wrap(scheduler.ErrUnknownJob))
			return http.MethodGet, "/api/jobs/nope", ""
		}, "job_unknown", 404, 0},
		{"store_unavailable on get", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpGet, errDisk)
			return http.MethodGet, "/api/jobs/nope", ""
		}, "store_unavailable", 503, 0},
		{"store_unavailable on get with a non-comparable error", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpGet, sliceError{"disk", "on fire"})
			return http.MethodGet, "/api/jobs/nope", ""
		}, "store_unavailable", 503, 0},
		{"store_unavailable on list", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpLive, errDisk)
			return http.MethodGet, "/api/jobs", ""
		}, "store_unavailable", 503, 0},
		{"cursor_invalid", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpHistory, wrap(scheduler.ErrCursorInvalid))
			return http.MethodGet, "/api/jobs/history", ""
		}, "cursor_invalid", 400, 0},
		{"store_unavailable on history", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpHistory, errDisk)
			return http.MethodGet, "/api/jobs/history", ""
		}, "store_unavailable", 503, 0},
		{"job_unknown on cancel", func(*testing.T, *rig) (string, string, string) {
			return http.MethodPost, "/api/jobs/nope/cancel", ""
		}, "job_unknown", 404, 0},
		{"job_not_cancellable", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"done"}`, "d1")
			eventually(t, "the scan ends", func() bool { return r.state(t, j.ID) == scheduler.StateEnded })
			return http.MethodPost, "/api/jobs/" + j.ID + "/cancel", ""
		}, "job_not_cancellable", 409, 0},
		{"job_not_owned", func(t *testing.T, r *rig) (string, string, string) {
			rec := r.do(http.MethodPost, "/api/scans", `{"target":"o","mode":"block"}`, "s:bob", "o1")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("bob's start = %d %s, want 202", rec.Code, rec.Body)
			}
			j := decode[jobhttp.Job](t, rec)
			return http.MethodPost, "/api/jobs/" + j.ID + "/cancel", ""
		}, "job_not_owned", 403, 0},
		{"job_committing", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"commit","mode":"commit"}`, "c1")
			eventually(t, "the scan commits", func() bool { return r.record(t, j.ID).Phase == "committing" })
			return http.MethodPost, "/api/jobs/" + j.ID + "/cancel", ""
		}, "job_committing", 409, 5 * time.Second},
		{"job_not_yielded", func(t *testing.T, r *rig) (string, string, string) {
			j := r.start(t, `{"target":"w","mode":"block"}`, "n1")
			return http.MethodPost, "/api/jobs/" + j.ID + "/wake", ""
		}, "job_not_yielded", 409, 0},
		{"job_unknown on wake", func(*testing.T, *rig) (string, string, string) {
			return http.MethodPost, "/api/jobs/nope/wake", ""
		}, "job_unknown", 404, 0},
		{"store_unavailable on wake", func(_ *testing.T, r *rig) (string, string, string) {
			r.store.Fail(memrecords.OpGet, errDisk)
			return http.MethodPost, "/api/jobs/nope/wake", ""
		}, "store_unavailable", 503, 0},
		{"line_unknown", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`, "l1")
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/9/dismiss", ""
		}, "line_unknown", 404, 0},
		{"line_unknown wrapped by the store", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`, "l1")
			r.store.Fail(memrecords.OpDismiss, wrap(scheduler.ErrUnknownLine))
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/0/dismiss", ""
		}, "line_unknown", 404, 0},
		{"job_unknown on dismiss", func(*testing.T, *rig) (string, string, string) {
			return http.MethodPost, "/api/jobs/nope/lines/0/dismiss", ""
		}, "job_unknown", 404, 0},
		{"store_unavailable on dismiss", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`, "l1")
			r.store.Fail(memrecords.OpDismiss, errDisk)
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/0/dismiss", ""
		}, "store_unavailable", 503, 0},
		{"store_unavailable on the dismiss's ownership read", func(t *testing.T, r *rig) (string, string, string) {
			j := r.startBatch(t, `{"target":"lines","items":2}`, "l1")
			r.store.Fail(memrecords.OpGet, errDisk)
			return http.MethodPost, "/api/jobs/" + j.ID + "/lines/0/dismiss", ""
		}, "store_unavailable", 503, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, memrecords.New())
			method, target, body := tc.setup(t, r)
			key := ""
			if target == "/api/scans" || strings.HasSuffix(target, "/wake") {
				key = "probe"
			}
			rec := r.do(method, target, body, "", key)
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
