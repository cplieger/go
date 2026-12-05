package jobhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Keys answers the API's idempotency store: a start row's key is answered
// from the record that holds it, and every other key goes to others, the
// app's durable IdempotencyStore, which must not be nil. starts names the
// start rows. A start key no record holds, a kept refusal's, goes to others
// too. A failed store call answers a fixed error, or its context sentinel:
// httpwire logs it, and a store's text can hold the key or the credential.
func Keys(r scheduler.Records, others httpwire.IdempotencyStore, starts ...string) httpwire.IdempotencyStore {
	return &keys{r: r, others: others, starts: slices.Clone(starts)}
}

type keys struct {
	r      scheduler.Records
	others httpwire.IdempotencyStore
	starts []string
}

var errKeys = errors.New("jobhttp: the idempotency store failed")

func storeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	return errKeys
}

func (k *keys) Load(ctx context.Context, key httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	if !slices.Contains(k.starts, key.Row) {
		return k.othersLoad(ctx, key)
	}
	rec, ok, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key)
	switch {
	case err != nil:
		return httpwire.KeptAnswer{}, false, storeErr(err)
	case !ok:
		return k.othersLoad(ctx, key)
	}
	body, err := json.Marshal(jobOf(&rec, nil))
	if err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
	return httpwire.KeptAnswer{
		Status: http.StatusAccepted, ContentType: "application/json", Body: body,
		Fingerprint: rec.Key.Fingerprint, Expires: rec.Key.Until,
	}, true, nil
}

func (k *keys) othersLoad(ctx context.Context, key httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	a, ok, err := k.others.Load(ctx, key)
	return a, ok, storeErr(err)
}

func (k *keys) Save(ctx context.Context, key httpwire.IdempotencyKey, a httpwire.KeptAnswer) error { //nolint:gocritic // hugeParam: the httpwire.IdempotencyStore signature
	if slices.Contains(k.starts, key.Row) {
		if _, held, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key); err != nil || held {
			return storeErr(err)
		}
	}
	return storeErr(k.others.Save(ctx, key, a))
}
