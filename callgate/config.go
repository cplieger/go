package callgate

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/cplieger/go/masked"
)

// Config is one service's gate.
type Config struct {
	// Classify reads every error a call function returns; a nil error is
	// never passed. Required.
	Classify func(err error) Answer
	// Disables holds the refused-credential record across restarts.
	// Required.
	Disables DisableStore
	// Budget is the upstream's own figures per pool, read only for a
	// deferral's Until and the page's figures, never for a hold's end. Nil
	// for an upstream that reports none.
	Budget func() []Pool
	// PoolOf names the pool an attempt draws on, for TimeCap and for
	// refusing an attempt on a held pool. Nil is one pool.
	PoolOf func(*http.Request) string
	// TimeCap paces Background starts by summed response time. Optional.
	TimeCap *TimeCap
	// WriteCap counts writes in windows. Optional.
	WriteCap *WriteCap
	// Logger receives the gate's own failures, such as a disable record it
	// could not write; nil is slog.Default().
	Logger *slog.Logger
	// Observer receives one call per call and one per state change.
	Observer Observer
	// Service names the upstream in the code grammar ("sonarr", "github").
	// Required.
	Service string
	// Spacing is the gap between Background starts; 0 is none.
	Spacing time.Duration
}

// Pool is one of the upstream's budget pools as it reports them.
type Pool struct {
	Reset     time.Time
	Name      string
	Remaining int
	Limit     int
}

// TimeCap caps the response time attempts sum inside a rolling window, per
// pool where PoolCap names one, else across the service.
type TimeCap struct {
	PoolCap map[string]time.Duration
	Window  time.Duration
	Cap     time.Duration
}

// WriteCap is the write cap: every window is checked together.
type WriteCap struct {
	// Mutates marks the attempts that count; nil counts every request whose
	// method is not GET or HEAD.
	Mutates func(*http.Request) bool
	// Store keeps the counted writes across restarts. Required.
	Store   WriteStore
	Windows []WriteWindow
}

// WriteWindow allows at most Limit writes in any Window.
type WriteWindow struct {
	Limit  int
	Window time.Duration
}

// DisableStore keeps one refused-credential record per service.
type DisableStore interface {
	Disable(ctx context.Context, service string) (Record, bool, error)
	PutDisable(ctx context.Context, r Record) error
	DeleteDisable(ctx context.Context, service string) error
	Hasher
}

// Hasher fingerprints a credential for its disable record. It is the one
// place the gate's credential becomes text.
type Hasher interface {
	Hash(ctx context.Context, credential masked.Secret) (string, error)
	Verify(ctx context.Context, fingerprint string, credential masked.Secret) (bool, error)
}

// Record is a disabled credential: its fingerprint, never the credential.
type Record struct {
	At          time.Time
	Service     string
	Fingerprint string
	Reason      string
}

// WriteStore keeps the write cap's counted writes.
type WriteStore interface {
	// CountSince returns the writes at or after since and the oldest of
	// them, zero when n is 0.
	CountSince(ctx context.Context, since time.Time) (n int, oldest time.Time, err error)
	AddWrite(ctx context.Context, at time.Time) error
	PruneBefore(ctx context.Context, before time.Time) error
}

// Observer is the app's view of the gate's calls and state; either func may
// be nil. Both run with no gate lock held.
type Observer struct {
	// Call fires once per call with its class, its result (ok, refused,
	// limited, transient, deferred, released, canceled, error, or the
	// refusal's code) and the time it ran after admission.
	Call func(service string, c Class, result string, took time.Duration)
	// State fires when the gate's State changes.
	State func(service string, s State)
}
