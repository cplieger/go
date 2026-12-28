package toasttest

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
	"github.com/cplieger/go/webpush"
)

// Harness is a Service on a Clock, a FakeSender and a file, with no loop of
// its own. Advance moves the clock and runs every due step synchronously. Two
// Harnesses over the same Clock and file are a process and its restart.
type Harness struct {
	t      *testing.T
	driver testhook.Driver
	svc    *toast.Service
	db     *sqlitestore.DB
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
	bound    int // toasts for one person, 0 for the store's own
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

// NewHarness builds a Service over table, clock and db, which holds
// toast.Part, and runs its start, failing t on a configuration error. Its Config reads the head
// from Harness.SetHead, authorizes every principal, finds every account
// active, mutes nothing, resolves every role to no account and seals with
// testdata.Sealer; WithConfig changes any of it.
func NewHarness(t *testing.T, table *toast.Table, clock *Clock, db *sqlitestore.DB, opts ...HarnessOption) *Harness {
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
	h := &Harness{t: t, db: db, clock: clock}
	newSender := o.sender.newSender(clock.Now, h.subscriptionOf)
	if o.newSender != nil {
		newSender = o.newSender
	}
	addLoops := idleLoops
	if o.addLoops != nil {
		addLoops = o.addLoops
	}
	d, err := testhook.New(h.config(table, &o), testhook.Hooks{Clock: clock.m, NewSender: newSender, AddLoops: addLoops, Bound: o.bound})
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
		Table:     table,
		DB:        h.db,
		Sealer:    testdata.Sealer(),
		Push:      toast.PushConfig{Contact: fixtureContact},
		App:       "Fixture",
		Authorize: testdata.NewRights().Authorize,
		SignedIn:  func(context.Context, *sqlitestore.Tx, toast.Principal) (bool, error) { return true, nil },
		Active:    func(context.Context, *sqlitestore.Tx, string) (bool, error) { return true, nil },
		Members:   func(context.Context, *sqlitestore.Tx, string) ([]string, error) { return nil, nil },
		Head:      func(context.Context, *sqlitestore.Tx) (uint64, error) { return h.head.Load(), nil },
		Loops:     h.loops(),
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

// Advance moves the clock by d and runs every step due by then.
func (h *Harness) Advance(d time.Duration) {
	h.t.Helper()
	h.clock.Advance(d)
	h.step()
}

// Commit runs fn in a save, as the app's own, then runs the steps it wakes.
func (h *Harness) Commit(fn func(ctx context.Context, tx *sqlitestore.Tx) error) {
	h.t.Helper()
	if err := h.db.Save(h.t.Context(), fn); err != nil {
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
	err := h.db.Read(context.Background(), func(ctx context.Context, db *sqlitestore.Tx) error {
		r, ok, err := store.In(ctx, db, h.clock.Now, 0).SubscriptionAt(endpoint)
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

// OpenPage opens one page of account until the end it answers is called.
func (h *Harness) OpenPage(account string) (end func()) { return h.svc.PageOpen(account) }

// Shown says that a page of account has shown each toast.
func (h *Harness) Shown(account string, shown ...toast.Shown) {
	h.t.Helper()
	if err := h.svc.Shown(h.t.Context(), testdata.Session(account), shown); err != nil {
		h.t.Fatalf("Harness: Shown: %v", err)
	}
	h.step()
}
