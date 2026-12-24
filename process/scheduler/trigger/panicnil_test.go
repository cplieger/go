//go:debug panicnil=1

package trigger

import (
	"context"
	"testing"
	"time"
)

// TestExecute_NilPanicStillFinishesPanicked pins what chooses the panic path:
// a callback that panics with nil, which recover answers as nil under
// panicnil=1, still finishes its job with PanickedReason and still re-panics
// with a *PanicError rather than delivering the callback's zero Result.
func TestExecute_NilPanicStillFinishesPanicked(t *testing.T) {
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
			panic(nil)
		})
	}()

	select {
	case got := <-j.Result():
		want := Result{OK: false, Reason: PanickedReason}
		if got != want {
			t.Errorf("Result() = %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no result delivered for the nil-panicking job; the waiter would be stranded")
	}

	select {
	case v := <-propagated:
		pe, ok := v.(*PanicError)
		if !ok {
			t.Fatalf("propagated panic = %v (%T), want a *PanicError", v, v)
		}
		if pe.Value() != nil {
			t.Errorf("PanicError.Value() = %v, want the callback's own nil value", pe.Value())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Execute swallowed the callback's nil panic; it must fail fast after delivering the result")
	}
}
