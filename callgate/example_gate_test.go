package callgate_test

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/masked"
)

// memStore keeps disable records in memory; an app keeps them in its own
// store, so a refused credential stays refused across a restart.
type memStore struct {
	recs map[string]callgate.Record
	mu   sync.Mutex
}

func (s *memStore) Disable(_ context.Context, gate string) (callgate.Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[gate]
	return r, ok, nil
}

func (s *memStore) PutDisable(_ context.Context, r callgate.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs[r.Gate] = r
	return nil
}

func (s *memStore) DeleteDisable(_ context.Context, gate string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.recs, gate)
	return nil
}

func (s *memStore) Hash(_ context.Context, c masked.Secret) (string, error) {
	sum := sha256.Sum256([]byte(c.Reveal()))
	return hex.EncodeToString(sum[:]), nil
}

func (s *memStore) Verify(ctx context.Context, fingerprint string, c masked.Secret) (bool, error) {
	fp, err := s.Hash(ctx, c)
	return subtle.ConstantTimeCompare([]byte(fp), []byte(fingerprint)) == 1, err
}

// statusError is the app's client's error for an answer it did not accept.
type statusError struct {
	status     int
	retryAfter time.Duration
}

func (e *statusError) Error() string { return http.StatusText(e.status) }

// classifyStatus is the app's table for its upstream: which answer means
// which Kind.
func classifyStatus(err error) callgate.Answer {
	var se *statusError
	if !errors.As(err, &se) {
		return callgate.Answer{Kind: callgate.OK}
	}
	switch se.status {
	case http.StatusTooManyRequests:
		return callgate.Answer{Kind: callgate.Limited, Status: se.status, RetryAfter: se.retryAfter}
	case http.StatusUnauthorized:
		return callgate.Answer{Kind: callgate.Refused, Attributed: true, Status: se.status}
	}
	return callgate.Answer{Kind: callgate.OK, Status: se.status}
}

// A rate-limit answer holds the whole service until its Retry-After passes,
// so the next call is refused before anything is sent.
func ExampleBinding_Call() {
	gate, err := callgate.New(callgate.Config{
		Service:  "indexer",
		Classify: classifyStatus,
		Disables: &memStore{recs: map[string]callgate.Record{}},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	b := gate.Bind(masked.NewSecret("api-key"))
	ctx := context.Background()

	err = b.Call(ctx, callgate.Background, func(context.Context) error {
		return &statusError{status: http.StatusTooManyRequests, retryAfter: 2 * time.Minute}
	})
	fmt.Println("first call:", err)
	fmt.Println("state:", gate.State().Code)

	err = b.Call(ctx, callgate.Person, func(context.Context) error { return nil })
	if re, ok := errors.AsType[*callgate.RefusedError](err); ok {
		fmt.Println("second call refused:", re.Code)
	}
	// Output:
	// first call: Too Many Requests
	// state: slowed
	// second call refused: upstream_held
}
