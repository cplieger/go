package toasttest

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
	"github.com/cplieger/go/webpush"
)

// Harness is a Service on a Clock, a FakeSender and a store, with no
// goroutines. Advance moves the clock and runs every due step
// synchronously, then the store's expire step. Two Harnesses over the same
// Clock and store are a process and its restart.
type Harness struct {
	t      *testing.T
	driver testhook.Driver
	svc    *toast.Service
	store  toast.Store
	expire func(ctx context.Context) error
	clock  *Clock
	head   atomic.Uint64
}

// HarnessOption sets one part of a Harness.
type HarnessOption func(*harnessOptions)

type harnessOptions struct {
	sender   *FakeSender
	onChange func(receiver string)
	// newSender, when set, builds the senders in place of the FakeSender's,
	// for toasttest's own end-to-end cases against pushtest.
	newSender func(webpush.Config) (testhook.Sender, error)
	// addLoops, when set, registers the loops in place of idleLoops, for
	// toasttest's own cases that count beats.
	addLoops func([]health.LoopSpec) ([]testhook.Beat, error)
	config   []func(*toast.Config)
}

// WithSender makes the Harness send through f, so a test scripts its
// answers and reads what it sent. Without it the Harness uses a zero
// FakeSender of its own.
func WithSender(f *FakeSender) HarnessOption {
	return func(o *harnessOptions) { o.sender = f }
}

// WithConfig lets fn change the Harness's toast.Config before New checks
// it, such as an app callback a case scripts. Each one runs in order.
func WithConfig(fn func(*toast.Config)) HarnessOption {
	return func(o *harnessOptions) { o.config = append(o.config, fn) }
}

// WithOnChange registers fn through Service.OnChange before the Harness
// starts the Service, since OnChange after the start answers ErrConfig.
func WithOnChange(fn func(receiver string)) HarnessOption {
	return func(o *harnessOptions) { o.onChange = fn }
}

// NewHarness builds a Service over table, clock and store and runs its
// start, failing t on a configuration error. Its Config reads the head
// from Harness.SetHead, authorizes every principal, finds every account
// active, mutes nothing, resolves every role to no account, answers
// testdata's owner values and seals with
// testdata.Sealer; WithConfig changes any of it.
func NewHarness(t *testing.T, table *toast.Table, clock *Clock, store toast.Store, expire func(ctx context.Context) error, opts ...HarnessOption) *Harness {
	t.Helper()
	var o harnessOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.sender == nil {
		o.sender = &FakeSender{}
	}
	h := &Harness{t: t, store: store, expire: expire, clock: clock}
	newSender := o.sender.newSender(clock.Now, h.subscriptionOf)
	if o.newSender != nil {
		newSender = o.newSender
	}
	addLoops := idleLoops
	if o.addLoops != nil {
		addLoops = o.addLoops
	}
	d, err := testhook.New(h.config(table, &o), testhook.Hooks{Clock: clock.m, NewSender: newSender, AddLoops: addLoops})
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	h.driver = d
	svc, ok := d.Service().(*toast.Service)
	if !ok {
		t.Fatalf("NewHarness: the driver serves a %T", d.Service())
	}
	h.svc = svc
	if o.onChange != nil {
		if err := svc.OnChange(o.onChange); err != nil {
			t.Fatalf("NewHarness: %v", err)
		}
	}
	if err := d.Start(t.Context()); err != nil {
		t.Fatalf("NewHarness: start: %v", err)
	}
	return h
}

// fixtureContact is the Harness's Config.Push.Contact.
const fixtureContact = "https://example.com/fixture"

// config is the Harness's toast.Config over table, with o's changes.
func (h *Harness) config(table *toast.Table, o *harnessOptions) toast.Config {
	cfg := toast.Config{
		Table:        table,
		Store:        h.store,
		Sealer:       testdata.Sealer(),
		Push:         toast.PushConfig{Contact: fixtureContact},
		App:          "Fixture",
		Authorize:    testdata.NewRights().Authorize,
		Active:       func(context.Context, string) (bool, error) { return true, nil },
		Members:      func(context.Context, string) ([]string, error) { return nil, nil },
		FilterValues: testdata.NewOwners().FilterValues,
		Head:         func(context.Context) (uint64, error) { return h.head.Load(), nil },
		Loops:        h.loops(),
	}
	for _, fn := range o.config {
		fn(&cfg)
	}
	return cfg
}

// Service answers the Harness's Service.
func (h *Harness) Service() *toast.Service { return h.svc }

// SetHead sets the security log's head Seq Config.Head answers.
func (h *Harness) SetHead(seq uint64) { h.head.Store(seq) }

// Advance moves the clock by d and runs every step due by then, then the
// store's expire step.
func (h *Harness) Advance(d time.Duration) {
	h.t.Helper()
	h.clock.Advance(d)
	h.step()
	if h.expire != nil {
		if err := h.expire(h.t.Context()); err != nil {
			h.t.Fatalf("Harness.Advance: expire: %v", err)
		}
	}
}

// Commit runs fn in a write transaction on the store, as the app's own
// transaction, then runs the steps its wake causes.
func (h *Harness) Commit(fn func(txn toast.Txn) error) {
	h.t.Helper()
	err := h.store.Update(h.t.Context(), func(tx toast.Tx) error { return fn(toast.WrapTxn(tx)) })
	if err != nil {
		h.t.Fatalf("Harness.Commit: %v", err)
	}
	h.step()
}

func (h *Harness) step() {
	h.t.Helper()
	if err := h.driver.Step(h.t.Context()); err != nil {
		h.t.Fatalf("Harness: step: %v", err)
	}
}

// subscriptionOf answers the id of the stored subscription at endpoint,
// failing t when the store cannot be read.
func (h *Harness) subscriptionOf(endpoint string) string {
	var id string
	err := h.store.View(context.Background(), func(tx toast.Tx) error {
		r, ok, err := tx.SubscriptionByEndpoint(endpoint)
		if ok {
			id = r.ID
		}
		return err
	})
	if err != nil {
		h.t.Errorf("Harness: read the subscription of a push: %v", err)
	}
	return id
}

// loops answers a Loops that never runs, for Config.Loops: the Harness
// registers the loops through idleLoops instead.
func (h *Harness) loops() *health.Loops {
	h.t.Helper()
	l, err := health.NewLoops(health.NewStatus(health.WithLogger(slog.New(slog.DiscardHandler))), health.LoopsOptions{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		h.t.Fatalf("NewHarness: %v", err)
	}
	return l
}

// idleLoops answers one Beat per spec, whose C never fires, since the
// Harness runs no goroutine.
func idleLoops(specs []health.LoopSpec) ([]testhook.Beat, error) {
	beats := make([]testhook.Beat, len(specs))
	for i := range specs {
		beats[i] = &fakeBeat{c: make(chan time.Time)}
	}
	return beats, nil
}

type fakeBeat struct {
	c     chan time.Time
	beats atomic.Int64
	reads atomic.Int64 // calls to C
}

func (b *fakeBeat) C() <-chan time.Time { b.reads.Add(1); return b.c }
func (b *fakeBeat) Beat()               { b.beats.Add(1) }

// Look reports client of account visible and focused now.
func (h *Harness) Look(account, client string) { h.report(account, client, true) }

// Away reports client of account hidden now.
func (h *Harness) Away(account, client string) { h.report(account, client, false) }

func (h *Harness) report(account, client string, looking bool) {
	h.t.Helper()
	if err := h.svc.Report(h.t.Context(), testdata.Session(account), client, looking, looking); err != nil {
		h.t.Fatalf("Harness: Report: %v", err)
	}
	h.step()
}
