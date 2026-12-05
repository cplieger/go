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

var errNoStore = errors.New("jobhttp: Keys has no store for a key no record holds")

// Keys answers the API's idempotency store: a start row's key is answered
// from the record that holds it, and every other key goes to others, the
// app's durable IdempotencyStore. starts names the start rows. A start that
// joined a job already queued or running leaves its key on no record, so
// others keeps its answer too; with others nil such a Save fails, and
// httpwire keeps that answer in its process memory only.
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
		return k.othersLoad(ctx, key)
	}
	rec, ok, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key)
	switch {
	case err != nil:
		return httpwire.KeptAnswer{}, false, err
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

func (k *keys) Save(ctx context.Context, key httpwire.IdempotencyKey, a httpwire.KeptAnswer) error { //nolint:gocritic // hugeParam: the httpwire.IdempotencyStore signature
	if slices.Contains(k.starts, key.Row) {
		if _, held, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key); err != nil || held {
			return err
		}
	}
	if k.others == nil {
		return errNoStore
	}
	return k.others.Save(ctx, key, a)
}

func (k *keys) othersLoad(ctx context.Context, key httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	if k.others == nil {
		return httpwire.KeptAnswer{}, false, nil
	}
	return k.others.Load(ctx, key)
}
