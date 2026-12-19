package jobhttp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

// TestNoCredentialOwnsNoJob checks a caller whose credential is "", as
// httpwire.PrincipalOf answers on a Public row, may not act on a job with
// no person owner: "" matching "" would hand every such caller the timer
// jobs.
func TestNoCredentialOwnsNoJob(t *testing.T) {
	store := memrecords.New()
	ex, err := scheduler.NewExecutor(scheduler.Config[struct{}]{Records: store, Kinds: []scheduler.KindSpec[struct{}]{{
		Kind: "scan", Slot: "scan", Kept: 24 * time.Hour,
		Run: func(ctx context.Context, _ *scheduler.Run[struct{}]) scheduler.End {
			<-ctx.Done()
			return scheduler.End{Result: scheduler.ResultCancelled}
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// A kept kind's Start waits for Run's read of the last ends.
	runCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = ex.Run(runCtx) }()
	t.Cleanup(func() { stop(); <-done })
	timer, err := ex.Start(ctx, scheduler.Job[struct{}]{Kind: "scan", Scope: "target:t", Trigger: scheduler.TriggerSchedule})
	if err != nil {
		t.Fatal(err)
	}
	member := func(context.Context) bool { return false }
	everyKind := func(context.Context, string) bool { return true }
	_, err = cancel(ctx, ex, &guard{r: store, admin: member, read: everyKind}, timer.Job)
	if he, ok := errors.AsType[*httpwire.Error](err); !ok || he.Code != codeNotOwned {
		t.Errorf("cancelling a timer job with no credential = %v, want job_not_owned", err)
	}
	if rec, ok, err := store.Get(ctx, timer.Job); err != nil || !ok || rec.State == scheduler.StateEnded {
		t.Errorf("the timer job after the refused cancel = %+v, %v, %v, want it live", rec, ok, err)
	}
}

// failingHistory is a Records whose History fails, so a test sees a read.
type failingHistory struct{ *memrecords.Store }

func (failingHistory) History(context.Context, []scheduler.Kind, scheduler.Page) (scheduler.List[scheduler.Record], error) {
	return scheduler.List[scheduler.Record]{}, errors.New("history read")
}

// TestHistoryOfAnExecutorWithNoKinds checks jobs.history with no kind
// named, over an executor serving no kind, answers an empty page with no
// store read, even to a caller who may read every kind: Kinds answers nil
// there, and a nil kind list would read every kind's records.
func TestHistoryOfAnExecutorWithNoKinds(t *testing.T) {
	ex, err := scheduler.NewExecutor(scheduler.Config[struct{}]{Records: failingHistory{memrecords.New()}})
	if err != nil {
		t.Fatal(err)
	}
	everyKind := func(context.Context, string) bool { return true }
	page, err := history(t.Context(), ex, everyKind, &httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]{Limit: 10}, nil, false)
	if err != nil || page.Items == nil || len(page.Items) != 0 || page.Total != 0 {
		t.Errorf("history over no kinds = %+v, %v, want an empty page with no store read", page, err)
	}
}
