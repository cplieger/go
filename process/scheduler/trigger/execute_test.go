package trigger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestExecute_RunsJobsInOrderWithOwnResults pins the helper's core contract:
// each accepted job is started, run through the callback with its own trigger
// label and payload, and finished with exactly the outcome the callback
// returned, in submission order.
func TestExecute_RunsJobsInOrderWithOwnResults(t *testing.T) {
	t.Parallel()
	q := NewQueue[testPayload](4)
	a := NewJob(External, testPayload{Repos: []string{"a/a"}})
	b := NewJob("interval", testPayload{})
	for _, j := range []*Job[testPayload]{a, b} {
		if err := q.Submit(j); err != nil {
			t.Fatalf("Submit() = %v, want nil", err)
		}
	}
	q.Close()

	var seen []string
	Execute(t.Context(), q, func(_ context.Context, trigger string, p testPayload) Result {
		seen = append(seen, trigger)
		return Result{OK: true, Reason: trigger, Duration: time.Duration(len(p.Repos))}
	})

	if len(seen) != 2 || seen[0] != External || seen[1] != "interval" {
		t.Fatalf("callback saw triggers %v, want [external interval] in order", seen)
	}
	for _, tc := range []struct {
		job  *Job[testPayload]
		want Result
	}{
		{a, Result{OK: true, Reason: External, Duration: 1}},
		{b, Result{OK: true, Reason: "interval", Duration: 0}},
	} {
		select {
		case <-tc.job.Started():
		default:
			t.Error("job was run but Started() is not closed")
		}
		if got := <-tc.job.Result(); got != tc.want {
			t.Errorf("Result() = %+v, want %+v", got, tc.want)
		}
		select {
		case extra := <-tc.job.Result():
			t.Errorf("second result %+v delivered, want exactly one", extra)
		default:
		}
	}
}

// TestExecute_CancelledContextFinishesWithoutStarting pins the shutdown
// drain: a job received after the context is done is finished with
// CancelledReason without ever starting, and the callback never runs.
func TestExecute_CancelledContextFinishesWithoutStarting(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	q := NewQueue[struct{}](1)
	j := NewJob(External, struct{}{})
	if err := q.Submit(j); err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}
	q.Close()

	Execute(ctx, q, func(context.Context, string, struct{}) Result {
		t.Error("callback ran for a job cancelled before start")
		return Result{}
	})

	select {
	case <-j.Started():
		t.Error("Started() closed for a cancelled job; it must never start")
	default:
	}
	got := <-j.Result()
	want := Result{OK: false, Reason: CancelledReason}
	if got != want {
		t.Errorf("Result() = %+v, want %+v", got, want)
	}
}

// panicSecret stands in for a payload-derived value a panicking callback can
// carry into the recovered value; the Reason travels the wire to the waiting
// client, so no part of it may appear there.
const panicSecret = "api-key-s3cr3t" // gitleaks:allow

// TestExecute_PanickingCallbackStillDeliversResult pins the stranded-waiter
// guard: a panicking callback still yields the job's exactly-one result (OK
// false, PanickedReason) before the executor panics with a *PanicError whose
// fixed text omits the original value and whose Value holds it.
func TestExecute_PanickingCallbackStillDeliversResult(t *testing.T) {
	t.Parallel()
	q := NewQueue[struct{}](1)
	j := NewJob(External, struct{}{})
	if err := q.Submit(j); err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}
	q.Close()

	propagated := make(chan any, 1)
	go func() {
		defer func() { propagated <- recover() }()
		Execute(t.Context(), q, func(context.Context, string, struct{}) Result {
			panic(panicSecret)
		})
	}()

	select {
	case v := <-propagated:
		pe, ok := v.(*PanicError)
		if !ok {
			t.Fatalf("propagated panic = %v (%T), want a *PanicError", v, v)
		}
		if strings.Contains(pe.Error(), panicSecret) {
			t.Errorf("PanicError.Error() = %q, must not render the recovered value", pe.Error())
		}
		if pe.Value() != panicSecret {
			t.Errorf("PanicError.Value() = %v, want the original value %q", pe.Value(), panicSecret)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Execute swallowed the callback panic; it must fail fast after delivering the result")
	}

	select {
	case got := <-j.Result():
		if got.OK || got.Reason != PanickedReason {
			t.Errorf("Result() = %+v, want OK=false with Reason %q", got, PanickedReason)
		}
		if strings.Contains(got.Reason, panicSecret) {
			t.Errorf("Result().Reason = %q, must not render the recovered value: it travels the wire to the client", got.Reason)
		}
	default:
		t.Fatal("no result delivered for the panicked job; the waiter would be stranded")
	}
	select {
	case extra := <-j.Result():
		t.Errorf("second result %+v delivered, want exactly one", extra)
	default:
	}
}

// TestPanicErrorValueUnderTheDefaultSetting pins Value's doc for the other
// panicnil setting: recover answers a *runtime.PanicNilError for a callback's
// panic(nil), and Value hands back exactly that. This package's panicnil_test.go
// makes panicnil=1 the test binary's default, so the default setting is put
// back for this one case; not parallel, since that writes the environment.
func TestPanicErrorValueUnderTheDefaultSetting(t *testing.T) {
	t.Setenv("GODEBUG", "panicnil=0")
	q := NewQueue[struct{}](1)
	j := NewJob(External, struct{}{})
	if err := q.Submit(j); err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}
	q.Close()

	propagated := make(chan any, 1)
	go func() {
		defer func() { propagated <- recover() }()
		Execute(t.Context(), q, func(context.Context, string, struct{}) Result {
			panic(nil)
		})
	}()

	select {
	case v := <-propagated:
		pe, ok := v.(*PanicError)
		if !ok {
			t.Fatalf("propagated panic = %v (%T), want a *PanicError", v, v)
		}
		err, ok := pe.Value().(error)
		if !ok {
			t.Fatalf("PanicError.Value() = %#v, want the error recover observed", pe.Value())
		}
		if _, ok := errors.AsType[*runtime.PanicNilError](err); !ok {
			t.Errorf("PanicError.Value() = %#v, want a *runtime.PanicNilError", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Execute swallowed the callback's nil panic; it must fail fast after delivering the result")
	}

	select {
	case got := <-j.Result():
		want := Result{OK: false, Reason: PanickedReason}
		if got != want {
			t.Errorf("Result() = %+v, want %+v", got, want)
		}
	default:
		t.Fatal("no result delivered for the nil-panicking job; the waiter would be stranded")
	}
}

// TestPanicErrorRendersNoValue pins where the recovered value sits, not only
// what the message says: behind Value(), so neither %#v nor a JSON handler
// attribute holding the struct renders it. An exported field renders itself in
// both.
func TestPanicErrorRendersNoValue(t *testing.T) {
	t.Parallel()
	pe := panicError(panicSecret)

	if got := fmt.Sprintf("%#v", pe); strings.Contains(got, panicSecret) {
		t.Errorf("%%#v of the error = %s, must not render the recovered value", got)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Error("job panicked", "panic", *pe)
	if strings.Contains(buf.String(), panicSecret) {
		t.Errorf("log record %s, must not render the recovered value", buf.String())
	}
	if pe.Value() != panicSecret {
		t.Errorf("PanicError.Value() = %v, want the original value %q", pe.Value(), panicSecret)
	}
}
