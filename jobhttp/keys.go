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

// Keys answers the API's idempotency store: a start row's key from the
// record that holds it in e's Records, and every other key, a start's kept
// refusal and its oversize answer from others, the app's durable store, read
// first. starts names the start rows. A kept jobs.wake answer replays only to
// a caller that admin and read, Bindings' two, let act on its job now, else
// the row runs as a live call. A failed store call answers a fixed error or
// its context sentinel, and Save gives its store calls 30 seconds.
// It refuses a nil e, admin, read or others.
func Keys[P any](e *scheduler.Executor[P], admin func(ctx context.Context) bool, read func(ctx context.Context, kind string) bool, others httpwire.IdempotencyStore, starts ...string) (httpwire.IdempotencyStore, error) {
	if e == nil || admin == nil || read == nil || others == nil {
		return nil, errors.New("jobhttp: Keys needs an executor, an admin predicate, a read check and a store")
	}
	r := e.Records()
	return &keys{r: r, g: &guard{r: r, admin: admin, read: read}, others: others, starts: slices.Clone(starts)}, nil
}

type keys struct {
	r      scheduler.Records
	g      *guard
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
	switch {
	case err != nil:
		return httpwire.KeptAnswer{}, false, storeErr(err)
	case ok && key.Row == RowWake:
		mine := k.mayReplay(ctx, &a)
		return a, mine, nil
	case ok || !slices.Contains(k.starts, key.Row):
		return a, ok, nil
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

// mayReplay reports whether a kept jobs.wake answer is the caller's to
// replay: one naming a job owned lets the caller act on now. Its false
// leaves the slot to the row, which runs as a fresh request, so a key
// reused on another request then runs rather than answering
// idempotency_key_reused: httpwire compares fingerprints only on a replay.
func (k *keys) mayReplay(ctx context.Context, a *httpwire.KeptAnswer) bool {
	var j Job
	if json.Unmarshal(a.Body, &j) != nil || j.ID == "" {
		return false
	}
	_, err := k.g.owned(ctx, scheduler.ID(j.ID), nil)
	return err == nil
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
