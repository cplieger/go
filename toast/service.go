package toast

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/toast/internal/clock"
	"github.com/cplieger/go/toast/internal/policy"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/webpush"
)

// Principal is who a read, a write or a send runs as, in toast's own terms.
// The app's HTTP layer builds it from its own principal; the sender builds
// it from the receiver's account.
type Principal struct {
	Ref     any    // the app's own principal, passed back to Authorize untouched
	Account string // the decimal form of access.User.ID
	Session string // the access session id, "" for a key or the sender
	Device  string // the app's words for the session's user agent, such as "Firefox on Linux"
	Key     bool   // an API key: its scopes are the app's to judge in Authorize
}

// PushConfig is what toast passes to webpush.
type PushConfig struct {
	// Proxy picks the outbound proxy per request: the function
	// envx.Proxy(httpclient.ProxyFunc) returns from the app's validated
	// HTTP_PROXY, HTTPS_PROXY and NO_PROXY. nil dials direct.
	Proxy   func(*http.Request) (*url.URL, error)
	Contact string // the VAPID sub: one https: or mailto: URL per app, such as the repository's page
}

// Config wires a Service. A function field may run on toast's goroutines or
// on the caller's, Members inside the caller's transaction; none may block
// on the network or open a write transaction on the app's store.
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
	// Members resolves a role to account ids, for a To of Role. Required
	// when the table declares a Role kind.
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
	// Loops is the app's health owner. New adds toast's loops to it in one
	// AddAll, ids toast_delivery, toast_sender_1 to toast_sender_4 and
	// toast_calendar, each with its own lease, so the app calls New before
	// Loops.Run, which refuses a later AddAll.
	Loops *health.Loops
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
	deliveryLease = health.Lease{Interval: 5 * time.Second, Timeout: 30 * time.Second, Cycles: 2, Attempts: 1}
	// senderLease's Timeout is the 10 s send bound plus margin.
	senderLease   = health.Lease{Interval: 5 * time.Second, Timeout: 15 * time.Second, Cycles: 2, Attempts: 1}
	calendarLease = health.Lease{Interval: time.Minute, Timeout: 30 * time.Second, Cycles: 2, Attempts: 1}
)

// beat is one loop's lease: a *health.Loop, or testhook's stand-in.
type beat = testhook.Beat

// Service is one app's toast domain. Its methods are safe for concurrent use.
type Service struct {
	started time.Time // the process start, which the away hold also counts from
	clock   clock.Clock
	// newSender builds the push sender over one key pair: webpush.New in
	// production, toasttest's sender under testhook.
	newSender func(webpush.Config) (pushSender, error)
	metrics   *metrics
	kinds     *kindIndex
	queue     *sendQueue
	wake      chan struct{} // one slot: a presence change, MarkReady, a key opened or a send recorded
	key       atomic.Pointer[keyState]
	once      sync.Map // the log lines toast writes once per process, by their key
	presence  presence
	gates     gates
	// subscribes is the subscribe rate and the conflict log's rate.
	subscribes subscribeLimits
	onChange   func(receiver string)
	beats      loopBeats
	cfg        Config
	capped     policy.Cap // owned by the delivery loop
	loop       loopState  // owned by the delivery loop
	calendarAt time.Time  // when the calendar pass started failing; owned by the calendar loop
	keyRetry   keyRetry   // owned by the goroutine that opens the key
	sendWords  sendWords
	sendHold   sendBackoff
	mu         sync.Mutex // guards onChange and running
	running    bool
	ready      atomic.Bool
}

// loopBeats are the leases Config.Loops answered, one per loop.
type loopBeats struct {
	delivery beat
	calendar beat
	senders  [senders]beat
}

// New checks cfg, CheckTable included, adds toast's six loops to
// cfg.Loops, and returns a Service that has not started. It answers every
// configuration error at once, joined and wrapping ErrConfig, a Push that
// webpush.New refuses among them, as in every process under
// GODEBUG=fips140=only. Once the rest of cfg passes, a refused
// Loops.AddAll (an id already taken, as by a second New on one Loops, or New
// after Loops.Run) is its error. A New that fails, for any reason, leaves
// cfg.Loops untouched. It reads nothing from the store, so it never fails
// for a store, key or network reason.
func New(cfg Config) (*Service, error) { //nolint:gocritic // hugeParam: an app passes Config as a literal, once
	return newService(&cfg, testhook.Hooks{Clock: clock.Wall, NewSender: newWebpush})
}

// newWebpush is the production sender: webpush.New, with no typed nil in
// the interface on an error.
func newWebpush(cfg webpush.Config) (pushSender, error) {
	s, err := webpush.New(cfg)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func newService(cfg *Config, h testhook.Hooks) (*Service, error) {
	errs := checkConfig(cfg)
	s := &Service{cfg: *cfg, clock: h.Clock, newSender: h.NewSender}
	// Loops has no Remove, so New adds no loop until the rest of cfg passes.
	if len(errs) == 0 {
		add := h.AddLoops
		if add == nil {
			add = func(specs []health.LoopSpec) ([]beat, error) {
				loops, err := cfg.Loops.AddAll(specs...)
				beats := make([]beat, len(loops))
				for i, l := range loops {
					beats[i] = l
				}
				return beats, err
			}
		}
		if err := s.addLoops(add); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrConfig, errors.Join(errs...))
	}
	s.metrics = newMetrics(s.cfg.Store)
	s.kinds = newKindIndex(s.cfg.Table)
	s.queue, s.wake = newSendQueue(), make(chan struct{}, 1)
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
		{"Loops", cfg.Loops == nil},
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
		if cfg.Members == nil && slices.ContainsFunc(cfg.Table.Kinds, func(k Kind) bool { return k.Receivers == RuleRole }) {
			errs = append(errs, errors.New("toast: Config.Members is nil while the table declares a Role kind"))
		}
	}
	if err := checkPushConfig(cfg.Push); err != nil {
		errs = append(errs, err)
	}
	return errs
}

// checkPushConfig runs webpush.New on p with a throwaway key, so a Contact
// webpush refuses, or a process where webpush cannot send at all (under
// GODEBUG fips140=only), fails New instead of every later key open.
func checkPushConfig(p PushConfig) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("toast: Config.Push: %w", err)
	}
	if _, err := webpush.New(webpush.Config{Key: key, Contact: p.Contact, Proxy: p.Proxy}); err != nil {
		return fmt.Errorf("toast: Config.Push: %w", err)
	}
	return nil
}

func (s *Service) addLoops(addAll func([]health.LoopSpec) ([]beat, error)) error {
	specs := make([]health.LoopSpec, 0, senders+2)
	specs = append(specs, health.LoopSpec{ID: loopDelivery, Lease: deliveryLease})
	for i := range senders {
		specs = append(specs, health.LoopSpec{ID: fmt.Sprintf("toast_sender_%d", i+1), Lease: senderLease})
	}
	specs = append(specs, health.LoopSpec{ID: loopCalendar, Lease: calendarLease})
	beats, err := addAll(specs)
	if err != nil {
		return fmt.Errorf("toast: Config.Loops: %w", err)
	}
	s.beats.delivery = beats[0]
	copy(s.beats.senders[:], beats[1:1+senders])
	s.beats.calendar = beats[1+senders]
	return nil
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

// start marks the Service running from now; a second Run answers
// ErrConfig.
func (s *Service) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return fmt.Errorf("%w: Run called twice", ErrConfig)
	}
	s.running, s.started = true, s.clock.Now()
	return nil
}

// Ready reports whether the first accounts-epoch comparison has committed
// (MarkReady). Until then the reads, subscribes and rebinds answer
// ErrStarting and the senders do not start.
func (s *Service) Ready() bool { return s.ready.Load() }

// MarkReady records that the first epoch comparison committed, and wakes
// the delivery loop for the deliveries that waited on it. An app with no
// account events calls it once at start.
func (s *Service) MarkReady() {
	s.ready.Store(true)
	s.signal()
}

func (s *Service) log() *slog.Logger {
	if s.cfg.Logger != nil {
		return s.cfg.Logger
	}
	return slog.Default()
}
