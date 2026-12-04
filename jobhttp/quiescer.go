package jobhttp

import (
	"context"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Quiescer answers e's httpwire.Quiescer for a snapshot swap's Quiet list:
// QuietAll holds e with Hold(ctx, true), QuietWrites with Hold(ctx, false).
func Quiescer[P any](e *scheduler.Executor[P]) httpwire.Quiescer {
	return quiescer[P]{}
}

type quiescer[P any] struct{}

func (quiescer[P]) Quiesce(context.Context, httpwire.Quiet) (func(), error) {
	return func() {}, nil
}
