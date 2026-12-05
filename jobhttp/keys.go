package jobhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Keys answers the API's idempotency store: a start row's key is answered
// from the record that holds it in e's Records, which e must be configured
// with, and every other key goes to others, the app's durable
// IdempotencyStore, which must not be nil. starts names the start rows. A
// start's kept refusal and its Oversize answer go to others too, which is
// read first, so a resend of an oversize start answers
// idempotency_answer_too_large. A failed store call answers a fixed error
// or its context sentinel, and Save gives its store calls 30 seconds.
func Keys[P any](e *scheduler.Executor[P], others httpwire.IdempotencyStore, starts ...string) httpwire.IdempotencyStore {
	return &keys{r: e.Records(), others: others, starts: slices.Clone(starts)}
}

type keys struct {
	r      scheduler.Records
	others httpwire.IdempotencyStore
	starts []string
}

// saveWait bounds a Keys Save, its record read included: httpwire saves
// under a context that never ends and holds the key's slot until Save
// returns.
const saveWait = 30 * time.Second

// errKeys has fixed text: httpwire logs a store error, and its text can hold
// the key or the credential.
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
	a, ok, err := k.others.Load(ctx, key)
	if err != nil || ok || !slices.Contains(k.starts, key.Row) {
		return a, ok, storeErr(err)
	}
	rec, ok, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key)
	if err != nil || !ok {
		return httpwire.KeptAnswer{}, false, storeErr(err)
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

func (k *keys) Save(ctx context.Context, key httpwire.IdempotencyKey, a httpwire.KeptAnswer) error { //nolint:gocritic // hugeParam: the httpwire.IdempotencyStore signature
	ctx, cancel := context.WithTimeout(ctx, saveWait)
	defer cancel()
	if !a.Oversize && slices.Contains(k.starts, key.Row) {
		if _, held, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key); err != nil || held {
			return storeErr(err)
		}
	}
	return storeErr(k.others.Save(ctx, key, a))
}
