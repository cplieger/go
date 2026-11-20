package callgate

import (
	"context"
	"errors"
	"time"

	"github.com/cplieger/go/masked"
)

// Gate is one service's admission and learning; an app keeps one per service
// for the process.
type Gate struct {
	cfg Config
}

// Binding is one credential bound to a gate.
type Binding struct {
	g *Gate
}

// Health is a service's health on its row.
type Health string

// The healths.
const (
	HealthOK       Health = "ok"
	HealthDegraded Health = "degraded"
	HealthDisabled Health = "disabled"
)

// StateCode names why a service is not ok; the app uses it as its
// condition code.
type StateCode string

// The state codes.
const (
	StateHeld               StateCode = "held"        // a pool held
	StateSlowed             StateCode = "slowed"      // the whole service held
	StateUnreachable        StateCode = "unreachable" // cooling after transient failures
	StateCredentialWait     StateCode = "credential_wait"
	StateCredentialDisabled StateCode = "credential_disabled"
	StatePaced              StateCode = "paced" // Background at the time cap
)

// State is what the service's row shows.
type State struct {
	Until  time.Time
	Health Health
	Code   StateCode
	Reason string
}

var errNotBuilt = errors.New("callgate: not built")

// New builds a gate.
func New(cfg Config) (*Gate, error) {
	return &Gate{cfg: cfg}, nil
}

// Reconfigure replaces the gate's Config, validated as New validates it, or
// refuses it and keeps the old one.
func (g *Gate) Reconfigure(cfg Config) error {
	return errNotBuilt
}

// Bind binds credential, the zero Secret for a service with none, and makes
// it the newest binding.
func (g *Gate) Bind(credential masked.Secret) *Binding {
	return &Binding{g: g}
}

// Call admits a call of class c, runs fn and learns from its error.
func (b *Binding) Call(ctx context.Context, c Class, fn func(context.Context) error) error {
	return errNotBuilt
}

// Release answers every later call ErrReleased.
func (b *Binding) Release() {}

// Probe runs fn as the connection test of credential.
func (g *Gate) Probe(ctx context.Context, credential masked.Secret, fn func(context.Context) error) (cleared bool, err error) {
	return false, errNotBuilt
}

// State returns the service's state now.
func (g *Gate) State() State {
	return State{}
}
