package jobhttp_test

import (
	"context"
	"testing"

	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

// TestAdapterNeedsARecordStore checks Adapter refuses an executor with no
// record store, which every job row reads, rather than serve rows that
// would dereference it.
func TestAdapterNeedsARecordStore(t *testing.T) {
	noop := scheduler.KindSpec[payload]{Kind: "noop", Slot: "noop", Run: func(context.Context, *scheduler.Run[payload]) scheduler.End { return scheduler.End{} }}
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{noop}})
	if err != nil {
		t.Fatalf("an executor with no record store and no kept kind: %v", err)
	}
	if _, err := jobhttp.Adapter(ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, canRead); err == nil {
		t.Error("Adapter took an executor with no record store")
	}
	ex, err = scheduler.NewExecutor(scheduler.Config[payload]{Records: (*memrecords.Store)(nil), Kinds: []scheduler.KindSpec[payload]{noop}})
	if err != nil {
		t.Fatalf("an executor with a nil pointer as its store and no kept kind: %v", err)
	}
	if _, err := jobhttp.Adapter(ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, isAdmin, canRead); err == nil {
		t.Error("Adapter took an executor whose record store is a nil pointer")
	}
}
