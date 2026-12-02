package callwire_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/masked"
)

const service = "opensubtitles"

// store is an in-memory DisableStore whose hasher fingerprints a credential
// as its text.
type store struct {
	recs map[string][]callgate.Record
	mu   sync.Mutex
}

var _ callgate.DisableStore = (*store)(nil)

func (s *store) Disables(_ context.Context, gate string) ([]callgate.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.recs[gate]), nil
}

func (s *store) PutDisable(_ context.Context, gate string, r callgate.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs[gate] = append(s.recs[gate], r)
	return nil
}

func (s *store) DeleteDisable(_ context.Context, gate, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs[gate] = slices.DeleteFunc(s.recs[gate], func(r callgate.Record) bool { return r.Fingerprint == fingerprint })
	return nil
}

func (*store) Hash(_ context.Context, c masked.Secret) (string, error) { return c.Reveal(), nil }

func (*store) Verify(_ context.Context, fp string, c masked.Secret) (bool, error) {
	return fp == c.Reveal(), nil
}

// upErr is an upstream's error that the test classifier reads as its Answer.
type upErr struct{ a callgate.Answer }

func (*upErr) Error() string { return "upstream answered" }

func classify(err error) callgate.Answer {
	if e, ok := errors.AsType[*upErr](err); ok {
		return e.a
	}
	return callgate.Answer{Kind: callgate.OK}
}

func returns(err error) func(context.Context) error {
	return func(context.Context) error { return err }
}

// bind is a binding on a new gate for service.
func bind(t *testing.T) *callgate.Binding {
	t.Helper()
	g, err := callgate.New(callgate.Config{Service: service, Classify: classify, Disables: &store{recs: map[string][]callgate.Record{}}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g.Bind(masked.NewSecret("key-a"))
}

// refusal fails t unless err is the gate's refusal with code, and returns it.
func refusal(t *testing.T, err error, code errcode.Code) *callgate.RefusedError {
	t.Helper()
	re, ok := errors.AsType[*callgate.RefusedError](err)
	if !ok {
		t.Fatalf("err = %v, want a *callgate.RefusedError %s", err, code)
	}
	if re.Code != code {
		t.Errorf("refusal code = %q, want %q", re.Code, code)
	}
	return re
}
