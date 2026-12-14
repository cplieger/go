// Package testhook lets toasttest build a Service on its own clock and push
// sender, with no goroutines, while toast's exported API carries no hook.
// toast assigns New in its init; only this module can import the package.
package testhook

import (
	"context"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/toast/internal/clock"
	"github.com/cplieger/go/webpush"
)

// Hooks replace what production reads from the wall clock, webpush and
// Config.Loops.
type Hooks struct {
	Clock clock.Clock
	// NewSender builds the sender over one key pair in place of webpush.New.
	NewSender func(webpush.Config) (Sender, error)
	// AddLoop registers one loop in place of Config.Loops.Add, so a test
	// drives or counts its beats. nil calls Config.Loops.Add.
	AddLoop func(id string, l health.Lease) (Beat, error)
}

// Beat is the part of *health.Loop toast's loops call.
type Beat interface {
	C() <-chan time.Time
	Beat()
}

// Sender is the part of *webpush.Sender toast calls.
type Sender interface {
	Send(ctx context.Context, sub webpush.Subscription, m webpush.Message) (webpush.Result, error)
	PublicKey() string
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
	// sender, in place of Start and Step.
	//
	//deadset:ignore DS1102 -- A test-only hook: toasttest's tests run the real loops through it on a manual clock.
	Run(ctx context.Context) error
}

// New builds a Driver over cfg, a toast.Config, as toast.New checks it.
var New func(cfg any, h Hooks) (Driver, error)
