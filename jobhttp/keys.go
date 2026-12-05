package jobhttp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Keys answers the API's idempotency store: a start row's key is answered
// from the record that holds it, and every other key goes to others, the
// app's durable IdempotencyStore, which must not be nil. starts names the
// start rows. A start that joined a job already queued or running leaves
// its key on no record, so others keeps its answer too.
func Keys(r scheduler.Records, others httpwire.IdempotencyStore, starts ...string) httpwire.IdempotencyStore {
	return &keys{r: r, others: others, starts: slices.Clone(starts)}
}

type keys struct {
	r      scheduler.Records
	others httpwire.IdempotencyStore
	starts []string
}

func (k *keys) Load(ctx context.Context, key httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	if !slices.Contains(k.starts, key.Row) {
		return k.others.Load(ctx, key)
	}
	rec, ok, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key)
	switch {
	case err != nil:
		return httpwire.KeptAnswer{}, false, err
	case !ok:
		return k.others.Load(ctx, key)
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
	if slices.Contains(k.starts, key.Row) {
		if _, held, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key); err != nil || held {
			return err
		}
	}
	return k.others.Save(ctx, key, a)
}
