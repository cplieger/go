package toast

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/toast/internal/clock"
	"github.com/cplieger/go/toast/internal/push"
	"github.com/cplieger/go/toast/internal/testhook"
)

// Principal is who a read, a write or a send runs as, in toast's own terms.
// toasthttp builds it from httpwire's principal through its config; the
// sender builds it from the receiver's account.
type Principal struct {
	Ref     any    // the app's own principal, passed back to Authorize untouched
	Account string // the decimal form of access.User.ID
	Session string // the access session id, "" for a key or the sender
	Device  string // access.AgentLabel's words for the session's user agent, such as "Firefox on Linux"
	Key     bool   // an API key: its scopes are the app's to judge in Authorize
}

// Beat is one goroutine's freshness lease; *health.Loop satisfies it. The
// delivery loop and the senders select on C() in every wait and beat after
// each pass; the calendar loop beats at the end of each pass and never
// reads C().
type Beat interface {
	C() <-chan time.Time
	Beat()
}

// Lease is one of toast's loops' freshness lease, with the figures toast
// fills in; the app copies the four fields into health.Lease for
// (*health.Loops).Add.
type Lease struct {
	Interval time.Duration
	Timeout  time.Duration
	Cycles   int
	Attempts int
}

// PushConfig is what toast passes to webpush.
type PushConfig struct {
	// Proxy picks the outbound proxy per request: the function
	// envx.Proxy(httpclient.ProxyFunc) returns from the app's validated
	// HTTP_PROXY, HTTPS_PROXY and NO_PROXY. nil dials direct.
	Proxy   func(*http.Request) (*url.URL, error)
	Contact string // the VAPID sub: one https: or mailto: URL per app, such as the repository's page
}

// Config wires a Service. Every function field is called on toast's own
// goroutines and must not block on the network.
type Config struct {
	Store Store
	// Authorize is the app's one read check: the kind's Read permission
	// through the app's gate, then its object check for the subject, for
	// p's current rights.
	Authorize func(ctx context.Context, p Principal, kind, subject string) bool
	// Active reports whether an account exists and is enabled now. It is
	// asked at each send attempt; an error holds that attempt, which retries
	// within its budget, and nothing is sent on an unread answer.
	Active func(ctx context.Context, account string) (bool, error)
	// Members resolves a role to account ids, for a To of Role.
	Members func(ctx context.Context, role string) ([]string, error)
	// Muted reports whether the person muted the item behind a subject,
	// asked again at each send attempt; an error holds that attempt as for
	// Active. It is never asked for a LockedBoth kind. nil is never muted.
	Muted func(ctx context.Context, account, kind, subject string) (bool, error)
	// FilterValues answers one filter's current values that p may read, in
	// the order Settings shows them, for Kinds, Preferences and
	// SavePreferences. Required when Table.Filters is not empty.
	FilterValues func(ctx context.Context, p Principal, filter string) ([]FilterValue, error)
	// Head reads the security log's head Seq. An error counts as behind.
	Head func(ctx context.Context) (uint64, error)
	// AddLoop registers one of toast's loops with the app's health owner,
	// as a closure over (*health.Loops).Add. New calls it once per loop,
	// with ids toast_delivery, toast_sender_1 to toast_sender_4 and
	// toast_calendar, so the app builds the Service before its Loops.Run.
	AddLoop func(id string, l Lease) (Beat, error)
	// Zone answers the app's zone, for a person with no tz. The calendar
	// loop calls it at each pass; nil, or a nil answer, is UTC.
	Zone  func() *time.Location
	Table *Table
	// Sealer is the key file's own sealer, never a Derived one: SealAtRest
	// under "toast/server-key", MAC under "toast/topic".
	Sealer *sealed.Sealer
	Logger *slog.Logger // nil is slog.Default() at each line
	Push   PushConfig
	App    string // the app's name, for the words' {app} slot and the log events
}

// FilterValue is one value of a filter. ID is what a kind's filter fact
// carries, 1 to 64 bytes of [A-Za-z0-9_.:-]; Label is the app's own text
// for it, sanitized and capped at 64 runes like a fact.
type FilterValue struct{ ID, Label string }

// The loops' ids and leases. A loop reads stale after 2 × Interval + Timeout.
const (
	loopDelivery = "toast_delivery"
	loopCalendar = "toast_calendar"
	senders      = 4
)

var (
	deliveryLease = Lease{Interval: 5 * time.Second, Timeout: 30 * time.Second, Cycles: 2, Attempts: 1}
	// senderLease's Timeout is the 10 s send bound plus margin.
	senderLease   = Lease{Interval: 5 * time.Second, Timeout: 15 * time.Second, Cycles: 2, Attempts: 1}
	calendarLease = Lease{Interval: time.Minute, Timeout: 30 * time.Second, Cycles: 2, Attempts: 1}
)

// Service is one app's toast domain. Its methods are safe for concurrent use.
type Service struct {
	clock    clock.Clock
	backend  push.Backend
	metrics  *metrics
	kinds    *kindIndex
	key      atomic.Pointer[keyState]
	once     sync.Map // the log lines toast writes once per process, by their key
	presence presence
	// subscribes is the subscribe rate and the conflict log's rate.
	subscribes subscribeLimits
	onChange   func(receiver string)
	beats      loopBeats
	cfg        Config
	keyRetry   keyRetry   // owned by the goroutine that opens the key
	mu         sync.Mutex // guards onChange and running
	running    bool
	ready      atomic.Bool
}

// loopBeats are the leases AddLoop answered, one per loop.
type loopBeats struct {
	delivery Beat
	calendar Beat
	senders  [senders]Beat
}

// New checks cfg, CheckTable included, registers toast's six loops through
// cfg.AddLoop, and returns a Service that has not started. It answers every
// configuration error at once, joined and wrapping ErrConfig, an AddLoop
// error among them; it reads nothing from the store, so it never fails for
// a store, key or network reason.
func New(cfg Config) (*Service, error) { //nolint:gocritic // hugeParam: TL 1.4.2's signature takes Config by value
	return newService(&cfg, clock.Wall, push.Unwired)
}

func newService(cfg *Config, clk clock.Clock, backend push.Backend) (*Service, error) {
	errs := checkConfig(cfg)
	s := &Service{cfg: *cfg, clock: clk, backend: backend}
	if cfg.AddLoop != nil {
		errs = append(errs, s.addLoops()...)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrConfig, errors.Join(errs...))
	}
	s.metrics = newMetrics(s.cfg.Store)
	s.kinds = newKindIndex(s.cfg.Table)
	return s, nil
}

func checkConfig(cfg *Config) []error {
	var errs []error
	for _, f := range []struct {
		name string
		nil  bool
	}{
		{"Table", cfg.Table == nil},
		{"Store", cfg.Store == nil},
		{"Sealer", cfg.Sealer == nil},
		{"Authorize", cfg.Authorize == nil},
		{"Active", cfg.Active == nil},
		{"Head", cfg.Head == nil},
		{"AddLoop", cfg.AddLoop == nil},
	} {
		if f.nil {
			errs = append(errs, fmt.Errorf("toast: Config.%s is nil", f.name))
		}
	}
	if cfg.Table != nil {
		if err := CheckTable(cfg.Table); err != nil {
			errs = append(errs, err)
		}
		if len(cfg.Table.Filters) > 0 && cfg.FilterValues == nil {
			errs = append(errs, errors.New("toast: Config.FilterValues is nil while the table declares filters"))
		}
	}
	if !validContact(cfg.Push.Contact) {
		errs = append(errs, errors.New("toast: Config.Push.Contact is not an absolute https: or mailto: URL"))
	}
	return errs
}

func validContact(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != "" && u.Opaque == ""
	case "mailto":
		return u.Opaque != ""
	default:
		return false
	}
}

func (s *Service) addLoops() []error {
	var errs []error
	add := func(id string, l Lease) Beat {
		b, err := s.cfg.AddLoop(id, l)
		if err != nil {
			errs = append(errs, fmt.Errorf("toast: AddLoop(%s): %w", id, err))
		}
		return b
	}
	s.beats.delivery = add(loopDelivery, deliveryLease)
	for i := range s.beats.senders {
		s.beats.senders[i] = add(fmt.Sprintf("toast_sender_%d", i+1), senderLease)
	}
	s.beats.calendar = add(loopCalendar, calendarLease)
	return errs
}

// OnChange registers the one function the delivery loop calls, once per
// receiver and pass, after commits that wrote that receiver's toast rows
// (Store.Changed). A second call, or a call after Run, answers ErrConfig.
func (s *Service) OnChange(fn func(receiver string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case fn == nil:
		return fmt.Errorf("%w: OnChange with a nil function", ErrConfig)
	case s.onChange != nil:
		return fmt.Errorf("%w: OnChange called twice", ErrConfig)
	case s.running:
		return fmt.Errorf("%w: OnChange after Run", ErrConfig)
	}
	s.onChange = fn
	return nil
}

// start marks the Service running; a second Run answers ErrConfig.
func (s *Service) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return fmt.Errorf("%w: Run called twice", ErrConfig)
	}
	s.running = true
	return nil
}

// Run owns toast's goroutines: the delivery loop, the senders and the
// calendar loop. It opens or makes the VAPID key pair first, retrying a
// store error with backoff to 30 s while browser delivery stays off and
// in-app toasts still list. It returns when ctx ends, after its goroutines
// return.
func (s *Service) Run(ctx context.Context) error {
	if err := s.start(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Go(func() { s.keyLoop(ctx) })
	for _, b := range s.beats.all() {
		wg.Go(func() { idle(ctx, b) })
	}
	wg.Wait()
	return nil
}

func (b *loopBeats) all() []Beat {
	return append([]Beat{b.delivery, b.calendar}, b.senders[:]...)
}

// idle keeps a loop's lease fresh while it has no work of its own.
func idle(ctx context.Context, b Beat) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.C():
			b.Beat()
		}
	}
}

// Ready reports whether the first accounts-epoch comparison has committed
// (MarkReady). Until then the reads, subscribes and rebinds answer
// ErrStarting and the senders do not start.
func (s *Service) Ready() bool { return s.ready.Load() }

// MarkReady records that the first epoch comparison committed. An app with
// no account events calls it once at start.
func (s *Service) MarkReady() { s.ready.Store(true) }

func (s *Service) log() *slog.Logger {
	if s.cfg.Logger != nil {
		return s.cfg.Logger
	}
	return slog.Default()
}

// driver runs a Service synchronously for toasttest.
type driver struct{ s *Service }

func init() {
	testhook.New = func(cfg any, h testhook.Hooks) (testhook.Driver, error) {
		c, ok := cfg.(Config)
		if !ok {
			return nil, fmt.Errorf("%w: testhook.New takes a toast.Config, got %T", ErrConfig, cfg)
		}
		s, err := newService(&c, h.Clock, h.Backend)
		if err != nil {
			return nil, err
		}
		return &driver{s: s}, nil
	}
}

func (d *driver) Service() any { return d.s }

func (d *driver) Start(ctx context.Context) error {
	if err := d.s.start(); err != nil {
		return err
	}
	d.s.keyStep(ctx)
	return nil
}

func (d *driver) Step(ctx context.Context) error {
	if d.s.keyDue() {
		d.s.keyStep(ctx)
	}
	if _, err := d.s.syncKey(ctx); err != nil {
		return err
	}
	return d.s.forgetPass(ctx)
}
