package jobhttp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

// Markers a caller or a store can put in an error's text; none may reach
// the log or the answer.
const (
	markBody   = "bodymarker"
	markCred   = "s:credmarker"
	markKey    = "keymarker"
	markCursor = "cursormarker"
	markKind   = "kindmarker"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// leakRig builds the fixture API over r with keys as its idempotency store,
// scan as the scan start row's StartFunc and its log written to the
// answered buffer.
func leakRig(t *testing.T, r *rig, keys httpwire.IdempotencyStore, scan jobhttp.StartFunc[payload, wirefixture.ScanBody]) *lockedBuffer {
	t.Helper()
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	s, err := jobhttp.BindStart(r.ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, scan)
	if err != nil {
		t.Fatal(err)
	}
	b, err := jobhttp.BindStart(r.ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	opts := append(fixtureOptions(t, keys), httpwire.WithLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	api, err := httpwire.New(table, append(jobhttp.Bindings(r.ex), s, b), opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.api = api
	return log
}

type failingOthers struct{ err error }

func (f failingOthers) Load(context.Context, httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, f.err
}

func (f failingOthers) Save(context.Context, httpwire.IdempotencyKey, httpwire.KeptAnswer) error {
	return f.err
}

func TestErrorsCarryNoCallerText(t *testing.T) {
	marked := fmt.Errorf("%s %s %s %s: %w", markBody, markCred, markKey, markCursor, errDisk)
	cancelled := fmt.Errorf("history after %s: %w", markCursor, context.Canceled)
	cases := []struct {
		name   string
		others httpwire.IdempotencyStore
		scan   jobhttp.StartFunc[payload, wirefixture.ScanBody]
		fail   memrecords.Op
		err    error
		method string
		target string
		body   string
		key    string
	}{
		{name: "a ByKey error", fail: memrecords.OpByKey, err: marked, method: http.MethodPost, target: "/api/scans", body: `{"target":"a"}`, key: markKey},
		{name: "an app store error", others: failingOthers{marked}, method: http.MethodPost, target: "/api/jobs/nope/wake", key: markKey},
		{name: "a StartFunc error", scan: func(_ context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
			return scheduler.Job[payload]{}, fmt.Errorf("no scan of %s", b.Target)
		}, method: http.MethodPost, target: "/api/scans", body: `{"target":"` + markBody + `"}`, key: "k1"},
		{name: "a StartFunc *httpwire.Error in the row's union", scan: func(_ context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
			return scheduler.Job[payload]{}, &httpwire.Error{Code: "job_running", Message: "running " + string(b.Target)}
		}, method: http.MethodPost, target: "/api/scans", body: `{"target":"` + markBody + `"}`, key: "k1"},
		{name: "a history error wrapping cancellation", fail: memrecords.OpHistory, err: cancelled, method: http.MethodGet, target: "/api/jobs/history"},
		{name: "a get error wrapping cancellation", fail: memrecords.OpGet, err: cancelled, method: http.MethodGet, target: "/api/jobs/nope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, memrecords.New())
			others := tc.others
			if others == nil {
				others = newKeptStore()
			}
			scan := tc.scan
			if scan == nil {
				scan = startScan
			}
			log := leakRig(t, r, jobhttp.Keys(r.ex, others, wirefixture.StartRow, wirefixture.BatchRow), scan)
			if tc.err != nil {
				r.store.Fail(tc.fail, tc.err)
			}
			rec := r.do(tc.method, tc.target, tc.body, markCred, tc.key)
			for _, m := range []string{markBody, markCred, markKey, markCursor} {
				if strings.Contains(rec.Body.String(), m) {
					t.Errorf("%s %s answered %d %s, which carries %q", tc.method, tc.target, rec.Code, rec.Body, m)
				}
				if strings.Contains(log.String(), m) {
					t.Errorf("%s %s logged %q, which carries %q", tc.method, tc.target, log, m)
				}
			}
		})
	}
}

func TestConfigErrorsCarryNoOperand(t *testing.T) {
	r := &rig{release: make(chan struct{})}
	spec := scanSpec(r)
	spec.Kind, spec.Kept = markKind, 0
	ex := executorOf(t, spec)
	if _, err := jobhttp.BindStart(ex, wirefixture.StartRow, markKind, scheduler.TriggerAPI, startScan); err == nil || strings.Contains(err.Error(), markKind) {
		t.Errorf("BindStart(a kind kept 0) = %v, want a refusal that does not name the kind", err)
	}
	if _, err := jobhttp.BindStart(ex, wirefixture.StartRow, markKind+"x", scheduler.TriggerAPI, startScan); err == nil || strings.Contains(err.Error(), markKind) {
		t.Errorf("BindStart(an unknown kind) = %v, want a refusal that does not name the kind", err)
	}
	_, err := jobhttp.Quiescer(ex).Quiesce(t.Context(), httpwire.Quiet(97))
	if err == nil || strings.Contains(err.Error(), "97") {
		t.Errorf("Quiesce(Quiet 97) = %v, want a refusal that does not name the level", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("Quiesce(Quiet 97) = %v, want no cancellation", err)
	}
}
