package jobhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// TestStoreRefusalCarriesNoStoreText checks that storeRefusal's answer
// keeps the classes a row's codes are matched by and none of the store's
// own text, whatever later renders it.
func TestStoreRefusalCarriesNoStoreText(t *testing.T) {
	const mark = "/srv/storemarker/jobs.db"
	errDisk := errors.New("disk on fire")
	cases := []struct {
		name  string
		err   error
		class error
		also  error
	}{
		{"a store fault", fmt.Errorf("open %s: %w", mark, errDisk), scheduler.ErrStoreUnavailable, errDisk},
		{"a store path error", fmt.Errorf("get: %w", &fs.PathError{Op: "open", Path: mark, Err: fs.ErrPermission}), scheduler.ErrStoreUnavailable, fs.ErrPermission},
		{"a sentinel the store wraps", fmt.Errorf("get %s: %w", mark, scheduler.ErrUnknownJob), scheduler.ErrStoreUnavailable, scheduler.ErrUnknownJob},
		{"a decorated cancellation", fmt.Errorf("history at %s: %w", mark, context.Canceled), context.Canceled, nil},
		{"a decorated deadline", fmt.Errorf("history at %s: %w", mark, context.DeadlineExceeded), context.DeadlineExceeded, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := storeRefusal(tc.err)
			if got.Error() != tc.class.Error() {
				t.Errorf("storeRefusal(%q) renders %q, want only its class %q", tc.err, got, tc.class)
			}
			if _, ok := errors.AsType[*fs.PathError](got); ok {
				t.Errorf("storeRefusal(%q) hands back the store's *fs.PathError", tc.err)
			}
			if !errors.Is(got, tc.class) {
				t.Errorf("storeRefusal(%q) = %v, want errors.Is %v", tc.err, got, tc.class)
			}
			if tc.also != nil && !errors.Is(got, tc.also) {
				t.Errorf("storeRefusal(%q) = %v, want errors.Is %v", tc.err, got, tc.also)
			}
			if _, ok := errors.AsType[*httpwire.Error](got); ok {
				t.Errorf("storeRefusal(%q) reaches an *httpwire.Error", tc.err)
			}
		})
	}
	// An exact context error is the request's own ending and stays as it is.
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		if got := storeRefusal(err); got != err {
			t.Errorf("storeRefusal(%v) = %v, want it unchanged", err, got)
		}
	}
}

// TestStoreRefusalHidesAWrappedAnswer checks that a store error wrapping
// an *httpwire.Error never becomes the row's answer.
func TestStoreRefusalHidesAWrappedAnswer(t *testing.T) {
	err := fmt.Errorf("store: %w", &httpwire.Error{Code: "job_running", Message: "storemarker"})
	if _, ok := errors.AsType[*httpwire.Error](storeRefusal(err)); ok {
		t.Error("storeRefusal let a wrapped *httpwire.Error through")
	}
}

// TestStartFuncErrorHandsBackOnlyRecentError checks that errors.As finds
// through a StartFunc's error only the *scheduler.RecentError a start row
// answers, never another error whose text can carry the caller's operands.
func TestStartFuncErrorHandsBackOnlyRecentError(t *testing.T) {
	recent := &scheduler.RecentError{}
	err := startFuncError{fmt.Errorf("scan: %w", errors.Join(recent, &fs.PathError{Op: "open", Path: "/srv/storemarker", Err: fs.ErrNotExist}))}
	if got, ok := errors.AsType[*scheduler.RecentError](err); !ok || got != recent {
		t.Errorf("errors.As found %v, %v, want the StartFunc's RecentError", got, ok)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Error("errors.As hands back the StartFunc's *fs.PathError")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Error("errors.Is lost a sentinel the StartFunc's error carries")
	}
	if _, ok := errors.AsType[*scheduler.RecentError](startFuncError{errors.New("no scan")}); ok {
		t.Error("errors.As found a RecentError the StartFunc's error does not carry")
	}
}

// TestRecentAnswerKeepsTheWindowsEnd checks job_recent's answer through the
// catalog: 250 ms left in the window is retry_after_ms 250 and a Retry-After
// of 1, its whole-second ceiling; a window that has passed answers the
// code's default wait, a second.
func TestRecentAnswerKeepsTheWindowsEnd(t *testing.T) {
	cat, err := httpwire.NewCatalog(CodeSpecs())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, tc := range []struct {
		name   string
		until  time.Time
		wantMS int64
	}{
		{"250 ms left", now.Add(250 * time.Millisecond), 250},
		{"the window has passed", now.Add(-time.Second), 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			cat.WriteError(rec, httptest.NewRequest(http.MethodPost, "/api/scans", nil), recentAnswer(&scheduler.RecentError{Until: tc.until}, now))
			var env httpwire.Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("the answer %d %s does not decode: %v", rec.Code, rec.Body, err)
			}
			if rec.Code != http.StatusTooManyRequests || env.Code != codeRecent || env.RetryAfterMS != tc.wantMS || rec.Header().Get("Retry-After") != "1" {
				t.Errorf("job_recent answer = %d, code %q, retry_after_ms %d, Retry-After %q; want 429 job_recent, %d, 1", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"), tc.wantMS)
			}
		})
	}
}

// TestJoinRefusalReadsJoinUntil checks a join is job_recent only with the
// scheduler's JoinUntil: a live job that ended before its record was read
// carries none and answers job_running, never a job_recent with no window.
func TestJoinRefusalReadsJoinUntil(t *testing.T) {
	until := time.Now().Add(time.Minute)
	ended := scheduler.Record{State: scheduler.StateEnded}
	if err := joinRefusal(&scheduler.Started{Joined: true, Record: ended}); !answersCode(err, codeRunning) {
		t.Errorf("a join of a job that ended since, with no JoinUntil = %v, want job_running", err)
	}
	recent, ok := errors.AsType[*scheduler.RecentError](joinRefusal(&scheduler.Started{Joined: true, Record: ended, JoinUntil: until}))
	if !ok || !recent.Until.Equal(until) {
		t.Errorf("a join with JoinUntil = %v, want a RecentError until %v", recent, until)
	}
}

func answersCode(err error, code errcode.Code) bool {
	e, ok := errors.AsType[*httpwire.Error](err)
	return ok && e.Code == code
}

// TestSchedulerRefusalHidesAWrappedAnswer checks a store fault an Executor
// call hands back with an *httpwire.Error in its chain answers as the store
// fault, never as that error.
func TestSchedulerRefusalHidesAWrappedAnswer(t *testing.T) {
	err := fmt.Errorf("insert record: %w", &httpwire.Error{Code: codeRunning, Message: "storemarker"})
	got := schedulerRefusal(err)
	if _, ok := errors.AsType[*httpwire.Error](got); ok || !errors.Is(got, scheduler.ErrStoreUnavailable) {
		t.Errorf("schedulerRefusal(%v) = %v, want the store fault with no *httpwire.Error", err, got)
	}
	if plain := fmt.Errorf("start: %w", scheduler.ErrQueueFull); schedulerRefusal(plain) != plain {
		t.Error("schedulerRefusal changed an error with no *httpwire.Error in it")
	}
}

// TestCoveringJobNeedsEveryKind checks a covered end answers the covering
// job's id, in covered_by and the reason's subject, only to a caller who may
// read every kind, and asks the check only for such an end.
func TestCoveringJobNeedsEveryKind(t *testing.T) {
	rec := scheduler.Record{ID: "j1", State: scheduler.StateEnded, End: &scheduler.End{Reasons: []scheduler.Reason{{Code: scheduler.ReasonCovered, Subject: "j9"}}}}
	asked := 0
	for _, tc := range []struct {
		name  string
		cover func() bool
		want  string
	}{
		{"a reader of every kind", func() bool { asked++; return true }, "j9"},
		{"a reader of some kinds", func() bool { asked++; return false }, ""},
		{"no check", nil, ""},
	} {
		c := coreOf(&rec, nil, tc.cover)
		if c.CoveredBy != tc.want || len(c.Reasons) != 1 || c.Reasons[0].Code != scheduler.ReasonCovered || c.Reasons[0].Subject != tc.want {
			t.Errorf("%s: covered_by %q, reasons %+v; want %q in both", tc.name, c.CoveredBy, c.Reasons, tc.want)
		}
	}
	if asked != 2 {
		t.Errorf("the cover check was asked %d times, want once per covered end", asked)
	}
	plain := scheduler.Record{ID: "j2", State: scheduler.StateEnded, End: &scheduler.End{Reasons: []scheduler.Reason{{Code: "failed", Subject: "x"}}}}
	if c := coreOf(&plain, nil, func() bool { t.Error("the cover check was asked for an end with no covered reason"); return false }); c.Reasons[0].Subject != "x" {
		t.Errorf("an end with no covered reason lost its subject: %+v", c.Reasons)
	}
}
