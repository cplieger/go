package jobhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// maxJoined bounds the joined starts' answers Keys holds in memory.
const maxJoined = 10_000

var errNoStore = errors.New("jobhttp: Keys has no store for a row that is not a start row")

// errJoinedFull refuses a joined start's answer past the memory's bounds,
// which httpwire then keeps in its own memory.
var errJoinedFull = errors.New("jobhttp: Keys holds the most joined starts' answers it keeps")

// Keys answers the API's idempotency store: a start row's key is answered
// from the record that holds it, and every other row goes to others, nil
// for none. starts names the start rows. A start that joined a job already
// queued or running leaves its key on no record, so its answer is held in
// memory until its window ends, at most StartMaxKept per credential.
func Keys(r scheduler.Records, others httpwire.IdempotencyStore, starts ...string) httpwire.IdempotencyStore {
	return &keys{r: r, others: others, starts: slices.Clone(starts), joined: map[httpwire.IdempotencyKey]httpwire.KeptAnswer{}}
}

type keys struct {
	r      scheduler.Records
	others httpwire.IdempotencyStore
	joined map[httpwire.IdempotencyKey]httpwire.KeptAnswer
	starts []string
	mu     sync.Mutex
}

func (k *keys) Load(ctx context.Context, key httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	if !slices.Contains(k.starts, key.Row) {
		if k.others == nil {
			return httpwire.KeptAnswer{}, false, nil
		}
		return k.others.Load(ctx, key)
	}
	rec, ok, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key)
	switch {
	case err != nil:
		return httpwire.KeptAnswer{}, false, err
	case !ok:
		k.mu.Lock()
		defer k.mu.Unlock()
		a, ok := k.joined[key]
		return a, ok, nil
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
	if !slices.Contains(k.starts, key.Row) {
		if k.others == nil {
			return errNoStore
		}
		return k.others.Save(ctx, key, a)
	}
	if _, held, err := k.r.ByKey(ctx, key.Credential, key.Row, key.Key); err != nil || held {
		return err
	}
	return k.hold(key, &a, time.Now())
}

// hold keeps a joined start's answer, dropping every expired one first.
func (k *keys) hold(key httpwire.IdempotencyKey, a *httpwire.KeptAnswer, now time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	mine := 0
	for have, kept := range k.joined {
		switch {
		case !now.Before(kept.Expires):
			delete(k.joined, have)
		case have.Credential == key.Credential:
			mine++
		}
	}
	if !now.Before(a.Expires) {
		return nil
	}
	if len(k.joined) >= maxJoined || mine >= StartMaxKept {
		return errJoinedFull
	}
	k.joined[key] = *a
	return nil
}
