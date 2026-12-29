package callwire_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
)

const service = "opensubtitles"

// unusedStore is the DisableStore of a gate whose one binding has the zero
// credential, which the gate never records: each use fails t.
type unusedStore struct{ t *testing.T }

var (
	_          callgate.DisableStore = (*unusedStore)(nil)
	errNoStore                       = errors.New("unusedStore: unexpected use")
)

func (s *unusedStore) Disables(context.Context, string) ([]callgate.Record, error) {
	s.t.Error("DisableStore.Disables called")
	return nil, errNoStore
}

func (s *unusedStore) PutDisable(context.Context, string, callgate.Record) error {
	s.t.Error("DisableStore.PutDisable called")
	return errNoStore
}

func (s *unusedStore) DeleteDisable(context.Context, string, string) error {
	s.t.Error("DisableStore.DeleteDisable called")
	return errNoStore
}

func (s *unusedStore) Hash(context.Context, masked.Secret) (string, error) {
	s.t.Error("DisableStore.Hash called")
	return "", errNoStore
}

func (s *unusedStore) Verify(context.Context, string, masked.Secret) (bool, error) {
	s.t.Error("DisableStore.Verify called")
	return false, errNoStore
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

// bind is the zero credential's binding on a new gate for service.
func bind(t *testing.T) *callgate.Binding {
	t.Helper()
	return gate(t, &callgate.Config{}).Bind(t.Context(), masked.Secret{})
}

// gate is a new gate configured as cfg, which it completes with service, its
// destination, classify and an unusedStore.
func gate(t *testing.T, cfg *callgate.Config) *callgate.Gate {
	t.Helper()
	cfg.Service, cfg.Destinations, cfg.Classify, cfg.Disables = service, upstream(t), classify, &unusedStore{t}
	g, err := callgate.New(*cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}

// upstream is the one destination every test gate calls.
func upstream(t *testing.T) callgate.Destinations {
	t.Helper()
	d, refused := callgate.ParseDestinations([]string{"http://upstream.test/"})
	if refused != nil {
		t.Fatalf("ParseDestinations refused %v", refused)
	}
	return d
}

// refusal fails t unless err is the gate's refusal with code.
func refusal(t *testing.T, err error, code errcode.Code) {
	t.Helper()
	re, ok := errors.AsType[*callgate.RefusedError](err)
	if !ok {
		t.Fatalf("err = %v, want a *callgate.RefusedError %s", err, code)
	}
	if re.Code != code {
		t.Errorf("refusal code = %q, want %q", re.Code, code)
	}
}
