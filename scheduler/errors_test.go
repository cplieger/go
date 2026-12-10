package scheduler_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/textproto"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/internal/memstore"
)

func TestErrorsMatch(t *testing.T) {
	t.Parallel()
	t.Run("recent", func(t *testing.T) {
		t.Parallel()
		until := time.Date(2026, 11, 18, 3, 0, 0, 0, time.UTC)
		err := fmt.Errorf("start: %w", &scheduler.RecentError{Until: until})
		if !errors.Is(err, scheduler.ErrRecent) {
			t.Errorf("errors.Is(%v, ErrRecent) = false, want true", err)
		}
		re, ok := errors.AsType[*scheduler.RecentError](err)
		if !ok || !re.Until.Equal(until) {
			t.Errorf("errors.AsType[*RecentError](%v) = %v, want Until %v", err, re, until)
		}
		if errors.Is(err, scheduler.ErrCovered) {
			t.Errorf("errors.Is(%v, ErrCovered) = true, want false", err)
		}
	})
	t.Run("covered", func(t *testing.T) {
		t.Parallel()
		err := fmt.Errorf("yield: %w", &scheduler.CoveredError{By: "abc"})
		if !errors.Is(err, scheduler.ErrCovered) {
			t.Errorf("errors.Is(%v, ErrCovered) = false, want true", err)
		}
		ce, ok := errors.AsType[*scheduler.CoveredError](err)
		if !ok || ce.By != "abc" {
			t.Errorf("errors.AsType[*CoveredError](%v) = %v, want By abc", err, ce)
		}
		if errors.Is(err, scheduler.ErrRecent) {
			t.Errorf("errors.Is(%v, ErrRecent) = true, want false", err)
		}
	})
	t.Run("distinct", func(t *testing.T) {
		t.Parallel()
		all := []error{
			scheduler.ErrUnknownKind, scheduler.ErrScope, scheduler.ErrTooManyScopes, scheduler.ErrLease,
			scheduler.ErrCovered, scheduler.ErrYieldTooLong, scheduler.ErrBatchSize, scheduler.ErrProposed,
			scheduler.ErrQueueFull, scheduler.ErrCapacity, scheduler.ErrRecent, scheduler.ErrUnknownJob,
			scheduler.ErrNotCancellable, scheduler.ErrCommitting, scheduler.ErrUnknownLine, scheduler.ErrStoreUnavailable,
			scheduler.ErrKeyMismatch,
		}
		for i, a := range all {
			for j, b := range all {
				if i != j && errors.Is(a, b) {
					t.Errorf("errors.Is(%v, %v) = true, want distinct sentinels", a, b)
				}
			}
		}
	})
}

// storeDB is the path a store fault's cause names, and the marker inside it
// is what no message may render.
const (
	storeDB     = "/run/secrets/tok3n-abc123/db"
	storeMarker = "tok3n-abc123"
)

// insertFails is a store whose Insert fails with err.
type insertFails struct {
	*memstore.Store
	err error
}

func (s *insertFails) Insert(context.Context, scheduler.Record, *scheduler.Key) (scheduler.Record, bool, error) {
	return scheduler.Record{}, false, s.err
}

func TestStoreFaultOmitsForeignText(t *testing.T) {
	t.Run("a pointer valued cause", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cause := &fs.PathError{Op: "open", Path: storeDB, Err: syscall.ENOENT}
			inner := memstore.New()
			r := (&rig{store: inner, log: &runLog{}}).open(t, scheduler.Config[payload]{
				Kinds:   []scheduler.KindSpec[payload]{spec("scan", "")},
				Records: &insertFails{Store: inner, err: cause},
			})
			_, err := r.ex.Start(t.Context(), api("scan", "", "alice", payload{}))
			if err == nil {
				t.Fatal("Start = nil, want the store fault")
			}
			const want = "scheduler: record store unavailable: insert record: no such file or directory"
			if got := err.Error(); got != want {
				t.Errorf("Start = %q, want %q", got, want)
			}
			for _, leak := range []string{storeDB, storeMarker, cause.Error()} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("Start = %q, must not render %q", err, leak)
				}
			}
			if !errors.Is(err, scheduler.ErrStoreUnavailable) {
				t.Errorf("errors.Is(%v, ErrStoreUnavailable) = false, want true", err)
			}
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("errors.Is(%v, fs.ErrNotExist) = false, want true", err)
			}
			if se, ok := errors.AsType[*scheduler.Error](err); !ok || se.Op != "insert record" {
				t.Errorf("errors.AsType[*scheduler.Error](%v) = (%v, %t), want the insert record operation", err, se, ok)
			}
		})
	})

	t.Run("a value typed cause", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cause := textproto.ProtocolError(storeMarker)
			inner := memstore.New()
			r := (&rig{store: inner, log: &runLog{}}).open(t, scheduler.Config[payload]{
				Kinds:   []scheduler.KindSpec[payload]{spec("scan", "")},
				Records: &insertFails{Store: inner, err: cause},
			})
			_, err := r.ex.Start(t.Context(), api("scan", "", "alice", payload{}))
			se, ok := errors.AsType[*scheduler.Error](err)
			if !ok {
				t.Fatalf("Start = %v, want a *scheduler.Error", err)
			}
			var line bytes.Buffer
			slog.New(slog.NewTextHandler(&line, nil)).Error("store fault", "err", *se)
			renders := []struct {
				how, got string
			}{
				{"%#v on the error", fmt.Sprintf("%#v", err)},
				{"%+v on the dereferenced value", fmt.Sprintf("%+v", *se)},
				{"a slog text handler's line", line.String()},
			}
			for _, render := range renders {
				if strings.Contains(render.got, storeMarker) {
					t.Errorf("%s = %q, must not render %q", render.how, render.got, storeMarker)
				}
			}
			if !errors.Is(err, scheduler.ErrStoreUnavailable) {
				t.Errorf("errors.Is(%v, ErrStoreUnavailable) = false, want true", err)
			}
			if !errors.Is(err, cause) {
				t.Errorf("errors.Is(%v, the store's cause) = false, want the cause still reachable", err)
			}
		})
	})
}

// getFails is a store whose Get fails with err.
type getFails struct {
	*memstore.Store
	err error
}

func (s *getFails) Get(context.Context, scheduler.ID) (scheduler.Record, bool, error) {
	return scheduler.Record{}, false, s.err
}

func TestWrappedCancellationIsClassified(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := memstore.New()
		r := (&rig{store: inner, log: &runLog{}}).open(t, scheduler.Config[payload]{
			Kinds:   []scheduler.KindSpec[payload]{spec("scan", "")},
			Records: &getFails{Store: inner, err: fmt.Errorf("%s: %w", storeMarker, context.Canceled)},
		})
		_, err := r.ex.Cancel(t.Context(), "ffffffffffffffffffffffffffffffff")
		if err == nil {
			t.Fatal("Cancel = nil, want the store's decorated cancellation")
		}
		const want = "context canceled: read record: canceled"
		if got := err.Error(); got != want {
			t.Errorf("Cancel = %q, want %q", got, want)
		}
		if strings.Contains(err.Error(), storeMarker) {
			t.Errorf("Cancel = %q, must not render %q", err, storeMarker)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(%v, context.Canceled) = false, want true", err)
		}
		if errors.Is(err, scheduler.ErrStoreUnavailable) {
			t.Errorf("errors.Is(%v, ErrStoreUnavailable) = true, want false: a cancellation is not a store fault", err)
		}
	})
}

func TestWrappedCapacityIsClassified(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := memstore.New()
		r := (&rig{store: inner, log: &runLog{}}).open(t, scheduler.Config[payload]{
			Kinds:   []scheduler.KindSpec[payload]{spec("scan", "")},
			Records: &insertFails{Store: inner, err: fmt.Errorf("%s: %w", storeMarker, scheduler.ErrCapacity)},
		})
		_, err := r.ex.Start(t.Context(), api("scan", "", "alice", payload{}))
		if err == nil {
			t.Fatal("Start = nil, want the store's decorated capacity refusal")
		}
		const want = "scheduler: no room for a record: insert record"
		if got := err.Error(); got != want {
			t.Errorf("Start = %q, want %q", got, want)
		}
		if strings.Contains(err.Error(), storeMarker) {
			t.Errorf("Start = %q, must not render %q", err, storeMarker)
		}
		if !errors.Is(err, scheduler.ErrCapacity) {
			t.Errorf("errors.Is(%v, ErrCapacity) = false, want true", err)
		}
		if errors.Is(err, scheduler.ErrStoreUnavailable) {
			t.Errorf("errors.Is(%v, ErrStoreUnavailable) = true, want false: a full store is not a fault", err)
		}
	})
}

// putFails is a store whose Put fails with err.
type putFails struct {
	*memstore.Store
	err error
}

func (s *putFails) Put(context.Context, scheduler.Record) error { return s.err }

func TestUnknownErrnoOmitsItsNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lines := &logLines{}
		inner := memstore.New()
		r := (&rig{store: inner, log: &runLog{}}).open(t, scheduler.Config[payload]{
			Kinds:   []scheduler.KindSpec[payload]{spec("scan", "")},
			Records: &putFails{Store: inner, err: syscall.Errno(7654321)},
			Logger:  slog.New(lines),
		})
		r.start(t, api("scan", "", "alice", payload{}))
		synctest.Wait()
		var wrote []string
		for _, l := range lines.text(slog.LevelError) {
			if strings.Contains(l, "job record not written") {
				wrote = append(wrote, l)
			}
		}
		if len(wrote) == 0 {
			t.Fatalf("ERROR lines = %q, want one reporting the record the store refused", lines.text(slog.LevelError))
		}
		for _, l := range wrote {
			if !strings.Contains(l, "reason=operating system error") {
				t.Errorf("ERROR line %q, want reason=%q for an errno this package does not name", l, "operating system error")
			}
			if strings.Contains(l, "7654321") {
				t.Errorf("ERROR line %q, must not render the store's errno number", l)
			}
		}
	})
}

// errMarshalPayload is the text a payload's own MarshalJSON failure holds,
// which no message may render.
var errMarshalPayload = errors.New(storeMarker)

// marshalFails is a payload that cannot be marshalled.
type marshalFails struct{}

func (marshalFails) MarshalJSON() ([]byte, error) { return nil, errMarshalPayload }

func TestPayloadMarshalErrorOmitsItsText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ex, err := scheduler.NewExecutor(scheduler.Config[marshalFails]{
			Kinds: []scheduler.KindSpec[marshalFails]{{
				Kind: "scan", Kept: time.Hour,
				Run: func(context.Context, *scheduler.Run[marshalFails]) scheduler.End {
					return scheduler.End{Result: scheduler.ResultOK}
				},
			}},
			Records: memstore.New(),
			Logger:  slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatalf("NewExecutor = %v, want an executor", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			_ = ex.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-ran
		})
		_, err = ex.Start(ctx, scheduler.Job[marshalFails]{Kind: "scan", Trigger: scheduler.TriggerAPI, Owner: "alice"})
		if err == nil {
			t.Fatal("Start = nil, want the payload's marshal failure")
		}
		const want = "scheduler: marshal payload"
		if got := err.Error(); got != want {
			t.Errorf("Start = %q, want %q", got, want)
		}
		for _, leak := range []string{storeMarker, "scan"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("Start = %q, must not render %q", err, leak)
			}
		}
		if !errors.Is(err, errMarshalPayload) {
			t.Errorf("errors.Is(%v, the payload's error) = false, want the cause reachable", err)
		}
	})
}
