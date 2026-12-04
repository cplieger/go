package jobhttp

import (
	"context"
	"fmt"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Quiescer answers e's httpwire.Quiescer for a snapshot swap's Quiet list:
// QuietAll holds e with Hold(ctx, true), which ends every queued, running and
// yielded job interrupted, and QuietWrites with Hold(ctx, false), which
// changes nothing.
func Quiescer[P any](e *scheduler.Executor[P]) httpwire.Quiescer {
	return quiescer[P]{e: e}
}

type quiescer[P any] struct{ e *scheduler.Executor[P] }

func (q quiescer[P]) Quiesce(ctx context.Context, quiet httpwire.Quiet) (func(), error) {
	switch quiet {
	case httpwire.QuietAll:
		return q.e.Hold(ctx, true)
	case httpwire.QuietWrites:
		return q.e.Hold(ctx, false)
	}
	return nil, fmt.Errorf("jobhttp: Quiesce of Quiet %d, not QuietWrites or QuietAll", quiet)
}
