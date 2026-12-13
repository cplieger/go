package scheduler_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

func runOK(context.Context, *scheduler.Run[payload]) scheduler.End {
	return scheduler.End{Result: scheduler.ResultOK}
}

func TestKindAnswersACopyOfTheRegisteredSpec(t *testing.T) {
	t.Parallel()
	s := spec("scan", "a")
	s.Run = runOK
	s.Phases = []scheduler.Phase{"fetch", "write"}
	store := memrecords.New()
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Records: store, Kinds: []scheduler.KindSpec[payload]{s}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ex.Kind("scan")
	if !ok || got.Kind != "scan" || got.Slot != "a" || got.Kept != time.Hour || !slices.Equal(got.Phases, []scheduler.Phase{"fetch", "write"}) {
		t.Fatalf("Kind(scan) = %+v, %v, want the registered spec", got, ok)
	}
	got.Phases[0], got.Kept = "changed", 0
	if again, _ := ex.Kind("scan"); again.Phases[0] != "fetch" || again.Kept != time.Hour {
		t.Errorf("Kind(scan) after editing its answer = %+v, want the registered spec unchanged", again)
	}
	if _, ok := ex.Kind("other"); ok {
		t.Error("Kind(an unregistered kind) answered true")
	}
	if ex.Records() != store {
		t.Error("Records() did not answer the configured store")
	}
}

func TestKindsListsTheConfiguredKindsSorted(t *testing.T) {
	t.Parallel()
	var specs []scheduler.KindSpec[payload]
	want := []scheduler.Kind{"backup", "export", "fetch", "index", "prune", "scan", "sync", "vacuum"}
	for _, k := range slices.Backward(want) {
		s := spec(k, "a")
		s.Run = runOK
		specs = append(specs, s)
	}
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Records: memrecords.New(), Kinds: specs})
	if err != nil {
		t.Fatal(err)
	}
	got := ex.Kinds()
	if !slices.Equal(got, want) {
		t.Fatalf("Kinds() = %q, want %q", got, want)
	}
	got[0] = "changed"
	if again := ex.Kinds(); !slices.Equal(again, want) {
		t.Errorf("Kinds() after editing its answer = %q, want %q", again, want)
	}
}

func TestRecordsIsNilWithoutAStore(t *testing.T) {
	t.Parallel()
	s := spec("scan", "a")
	s.Run, s.Kept = runOK, 0
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{s}})
	if err != nil {
		t.Fatal(err)
	}
	if ex.Records() != nil {
		t.Errorf("Records() = %v, want nil for an executor configured without one", ex.Records())
	}
}
