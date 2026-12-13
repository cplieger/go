package jobhttp_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
)

// Markers a caller or a store can put in an error's text; none may reach
// the log or the answer.
const (
	markBody   = "bodymarker"
	markCred   = "s:credmarker"
	markCursor = "cursormarker"
	markKind   = "kindmarker"
	markNote   = "notemarker"
	markKey    = "keymarker"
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

// leakRig builds the fixture API over r with scan as the scan start row's
// StartFunc and its log written to the answered buffer.
func leakRig(t *testing.T, r *rig, scan jobhttp.StartFunc[payload, wirefixture.ScanBody]) *lockedBuffer {
	t.Helper()
	s, err := jobhttp.BindStart(r.ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, scan)
	if err != nil {
		t.Fatal(err)
	}
	b, err := jobhttp.BindStart(r.ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	opts := append(fixtureOptions(t), httpwire.WithLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	api, err := httpwire.New(fixtureTable(t, r.ex), []httpwire.Binding{s, b}, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.api = api
	return log
}

func TestErrorsCarryNoCallerText(t *testing.T) {
	marked := fmt.Errorf("%s %s %s: %w", markBody, markCred, markCursor, errDisk)
	cancelled := fmt.Errorf("history after %s: %w", markCursor, context.Canceled)
	cases := []struct {
		name   string
		scan   jobhttp.StartFunc[payload, wirefixture.ScanBody]
		fail   op
		err    error
		method string
		target string
		body   string
	}{
		{name: "an Insert error", fail: opInsert, err: marked, method: http.MethodPost, target: "/api/scans", body: `{"target":"a"}`},
		{name: "a Get error", fail: opGet, err: marked, method: http.MethodPost, target: "/api/jobs/nope/wake"},
		{name: "a StartFunc error", scan: func(_ context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
			return scheduler.Job[payload]{}, fmt.Errorf("no scan of %s", b.Target)
		}, method: http.MethodPost, target: "/api/scans", body: `{"target":"` + markBody + `"}`},
		{name: "a StartFunc *httpwire.Error in the row's union", scan: func(_ context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
			return scheduler.Job[payload]{}, &httpwire.Error{Code: "job_running", Message: "running " + string(b.Target)}
		}, method: http.MethodPost, target: "/api/scans", body: `{"target":"` + markBody + `"}`},
		{name: "a history error wrapping cancellation", fail: opHistory, err: cancelled, method: http.MethodGet, target: "/api/jobs/ended/history"},
		{name: "a kind set's History error", fail: opHistory, err: marked, method: http.MethodGet, target: "/api/jobs/ended/history?kind=scan&kind=batch"},
		{name: "a get error wrapping cancellation", fail: opGet, err: cancelled, method: http.MethodGet, target: "/api/jobs/nope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, newFaultStore())
			scan := tc.scan
			if scan == nil {
				scan = startScan
			}
			log := leakRig(t, r, scan)
			if tc.err != nil {
				r.store.Fail(tc.fail, tc.err)
			}
			rec := r.do(tc.method, tc.target, tc.body, markCred)
			for _, m := range []string{markBody, markCred, markCursor} {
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
	spec.Kind = markKind
	ex := executorOf(t, spec)
	if _, err := jobhttp.BindStart(ex, wirefixture.StartRow, markKind+"x", scheduler.TriggerAPI, startScan); err == nil || strings.Contains(err.Error(), markKind) {
		t.Errorf("BindStart(an unknown kind) = %v, want a refusal that does not name the kind", err)
	}
}

// TestJobAnswersCarryNoPayloadOrKey checks that jobs.list and
// jobs.history, each with no kind and with a kind set, jobs.get, a start,
// its resend and jobs.wake answer none of a record's payload, owner
// credential or idempotency key. One record is written to the store with a
// key, as a keyed start leaves it, so the answers are read from a record
// holding every one of them.
func TestJobAnswersCarryNoPayloadOrKey(t *testing.T) {
	r := newRig(t, newFaultStore())
	key := scheduler.Key{Credential: markCred, Row: wirefixture.StartRow, Key: markKey, Window: time.Hour}
	noted := func(ctx context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
		j, err := startScan(ctx, b)
		j.Payload.Note, j.Key = markNote, &key
		return j, err
	}
	leakRig(t, r, noted)
	keyed, _, err := r.store.Insert(t.Context(), scheduler.Record{
		ID: "0123456789abcdef0123456789abcdef", Kind: scanKind, Scope: "target:k", Trigger: scheduler.TriggerAPI,
		Owner: markCred, State: scheduler.StateQueued, Payload: []byte(`{"note":"` + markNote + `"}`),
	}, &key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.End(t.Context(), keyed.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatal(err)
	}

	var answers []string
	send := func(method, target, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := r.do(method, target, body, markCred)
		if rec.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, target, rec.Code, rec.Body, want)
		}
		answers = append(answers, method+" "+target+" answered "+rec.Body.String())
		return rec
	}
	// The yielding scan goes first: the blocking one would hold the scan
	// slot it needs to run.
	y := decode[jobhttp.Job](t, send(http.MethodPost, "/api/scans", `{"target":"y","mode":"yield"}`, http.StatusAccepted))
	eventually(t, "the scan yields", func() bool { return !r.ex.Live()[scheduler.ID(y.ID)].Until.IsZero() })
	running := decode[jobhttp.Job](t, send(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, http.StatusAccepted))
	send(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, http.StatusConflict)
	send(http.MethodPost, "/api/jobs/"+y.ID+"/wake", "", http.StatusOK)
	send(http.MethodGet, "/api/jobs", "", http.StatusOK)
	send(http.MethodGet, "/api/jobs/ended/history", "", http.StatusOK)
	send(http.MethodGet, "/api/jobs?kind=scan&kind=batch", "", http.StatusOK)
	send(http.MethodGet, "/api/jobs/ended/history?kind=scan&kind=batch", "", http.StatusOK)
	ids := []string{running.ID, y.ID, string(keyed.ID)}
	for _, id := range ids {
		send(http.MethodGet, "/api/jobs/"+id, "", http.StatusOK)
	}

	// The records hold what the answers must not, so no answer passes for
	// lack of anything to carry.
	for _, id := range ids {
		if rec := r.record(t, id); !strings.Contains(string(rec.Payload), markNote) || rec.Owner != markCred {
			t.Fatalf("record %s holds payload %s and owner %q, want the note and %q", id, rec.Payload, rec.Owner, markCred)
		}
	}
	if k := r.record(t, string(keyed.ID)).Key; k == nil || k.Key != markKey {
		t.Fatalf("the keyed record holds key %+v, want %q", k, markKey)
	}
	for _, a := range answers {
		for _, m := range []string{markNote, markKey, markCred} {
			if strings.Contains(a, m) {
				t.Errorf("%s, which carries %q", a, m)
			}
		}
	}
}
