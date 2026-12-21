package coalesce

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// TestDo_anEndedCallerStartsNoRun: a caller whose context has ended gets its
// error and starts no run.
func TestDo_anEndedCallerStartsNoRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		var runs atomic.Int32
		_, err := g.Do(ended, "k", func(context.Context) (int, error) { runs.Add(1); return 1, nil })
		synctest.Wait()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Do on an ended context = %v, want context.Canceled", err)
		}
		if n := runs.Load(); n != 0 {
			t.Errorf("fn ran %d times for an ended caller, want 0", n)
		}
	})
}
