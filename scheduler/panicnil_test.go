//go:debug panicnil=1

package scheduler_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/scheduler/v3"
)

// TestNilPanicEndsFailed pins what chooses the executor's panic path: under
// panicnil=1 recover answers nil for a kind's panic(nil), so only whether Run
// returned can end the job failed instead of letting a zero End through.
func TestNilPanicEndsFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		full := spec("full", "passes")
		full.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
			panic(nil)
		}
		r, lines, seen := panicRig(t, full)
		s := r.start(t, timer("full", scopeMarker, payload{}))
		synctest.Wait()

		r.wantEnd(t, s.Job, scheduler.ResultFailed, panicked)
		if got := lines.text(slog.LevelError); len(got) != 1 || !strings.Contains(got[0], "job panicked") {
			t.Errorf("ERROR lines %q, want exactly one job panicked line", got)
		}
		wantLastResult(t, seen, s.Job, scheduler.ResultFailed)
		r.wantSlotFreed(t)
	})
}
