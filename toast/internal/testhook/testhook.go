// Package testhook lets toasttest build a Service on its own clock and push
// backend, with no goroutines, while toast's exported API carries no hook.
// toast assigns New in its init; only this module can import the package.
package testhook

import (
	"context"

	"github.com/cplieger/go/toast/internal/clock"
	"github.com/cplieger/go/toast/internal/push"
)

// Hooks replace what production reads from the wall clock and webpush.
type Hooks struct {
	Clock   clock.Clock
	Backend push.Backend
}

// Driver runs a Service's work synchronously, in place of Run.
type Driver interface {
	// Service answers the *toast.Service.
	Service() any
	// Start runs what Run does before its loops first wait.
	Start(ctx context.Context) error
	// Step runs every step due at the clock's time.
	Step(ctx context.Context) error
	// Run runs the Service's own goroutines on the hooks' clock and
	// backend, in place of Start and Step.
	Run(ctx context.Context) error
}

// New builds a Driver over cfg, a toast.Config, as toast.New checks it.
var New func(cfg any, h Hooks) (Driver, error)
