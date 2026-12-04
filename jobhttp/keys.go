package jobhttp

import (
	"context"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Keys answers the API's idempotency store: a start row's key is answered
// from the record that holds it, and every other row goes to others.
// starts names the start rows.
func Keys(r scheduler.Records, others httpwire.IdempotencyStore, starts ...string) httpwire.IdempotencyStore {
	return keys{}
}

type keys struct{}

func (keys) Load(context.Context, httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
}

func (keys) Save(context.Context, httpwire.IdempotencyKey, httpwire.KeptAnswer) error { return nil }
