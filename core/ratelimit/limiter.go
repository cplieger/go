package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"
)

// Rate is a limit of Limit entries per sliding Window.
type Rate struct {
	Limit  int
	Window time.Duration
}

// Config configures a Limiter. Start from DefaultConfig.
type Config struct {
	// Evicted receives the Evictions on the prune goroutine, one per
	// dimension with keys to report, after each Prune and once more when the
	// goroutine stops (Shutdown, or the end of New's ctx). It runs after the
	// Limiter's locks are released, so a slow Evicted never stalls admission,
	// but Shutdown waits for it, so it must return promptly and never call
	// that Limiter's Shutdown. nil drops the reports. The Limiter logs
	// nothing itself.
	Evicted func(Eviction)
	// IP bounds failed attempts per IP key.
	IP Rate
	// Account bounds failures from new browsers per account.
	Account Rate
	// Known bounds the sign-ins from each known browser, successes included ([Limiter.Known]).
	Known Rate
	// Request bounds the requests on anonymous routes per IP key.
	Request Rate
	// Lookup bounds the calls [Limiter.Lookup] counts per account, such as those to a service
	// that knows stolen passwords. Each one counts, and none is given back.
	Lookup Rate
	// IPv6Prefix is the IPv6 prefix length one IP key covers, 48 to 128.
	IPv6Prefix int
	// MaxEntries bounds the keys each dimension tracks, and so its memory.
	// A key's limit is exact while it is among its dimension's MaxEntries
	// most recently used keys. A new key past that is never refused for
	// capacity: it evicts the least recently used key whatever its count,
	// and that key starts over, which Evicted reports. This limiter bounds
	// no spray across more keys: the caller bounds that on each route.
	MaxEntries int
	// Prune is how often windows whose failures have all expired are
	// dropped, and how often each dimension that evicted keys at their
	// limit reports one Eviction with their count.
	Prune time.Duration
}

// DefaultConfig returns the default rates and bounds: 10 per 15m per IP,
// 100 per hour per account, 10 sign-ins per minute per known browser, 60
// requests per minute per IP, 20 lookups per hour per account, an IPv6 /64
// (RFC 6177), 10000 keys per dimension and a 5m prune.
func DefaultConfig() Config {
	return Config{
		IP:         Rate{Limit: 10, Window: 15 * time.Minute},
		Account:    Rate{Limit: 100, Window: time.Hour},
		Known:      Rate{Limit: 10, Window: time.Minute},
		Request:    Rate{Limit: 60, Window: time.Minute},
		Lookup:     Rate{Limit: 20, Window: time.Hour},
		IPv6Prefix: 64,
		MaxEntries: 10000,
		Prune:      5 * time.Minute,
	}
}

var (
	// ErrRefused is matched by every *RefusedError.
	ErrRefused = errors.New("ratelimit: too many attempts")
	// ErrConfigInvalid is matched by every *ConfigError.
	ErrConfigInvalid = errors.New("ratelimit: invalid config")
)

// RefusedError is a refused Attempt, CheckIP, Request or Lookup. Dimension is
// "ip", "account", "request" or "lookup", whichever waits longest, and
// RetryAfter is exactly how long until that key's oldest live entry ages out. A caller
// may refuse with a dimension of its own and the same RetryAfter rule, such
// as a full table of its own in-flight attempts.
type RefusedError struct {
	Dimension  string
	RetryAfter time.Duration
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("ratelimit: too many attempts (%s), retry after %s", e.Dimension, e.RetryAfter)
}

// Is reports whether target is ErrRefused.
func (*RefusedError) Is(target error) bool { return target == ErrRefused }

// Eviction reports that a dimension evicted Keys keys still at their limit
// since its last report: past Config.MaxEntries keys it forgot those keys'
// counts, which start over. Dimension is "ip", "account", "known",
// "request" or "lookup".
type Eviction struct {
	Dimension string
	Keys      int
}

// ConfigError names the Config field New refused, such as "IP.Limit".
type ConfigError struct{ Field string }

func (e *ConfigError) Error() string { return "ratelimit: invalid config: " + e.Field }

// Is reports whether target is ErrConfigInvalid.
func (*ConfigError) Is(target error) bool { return target == ErrConfigInvalid }

func (c *Config) validate() error {
	rates := []struct {
		name string
		rate Rate
	}{{"IP", c.IP}, {"Account", c.Account}, {"Known", c.Known}, {"Request", c.Request}, {"Lookup", c.Lookup}}
	for _, r := range rates {
		if r.rate.Limit <= 0 {
			return &ConfigError{Field: r.name + ".Limit"}
		}
		if r.rate.Window <= 0 {
			return &ConfigError{Field: r.name + ".Window"}
		}
	}
	switch {
	case c.IPv6Prefix < 48 || c.IPv6Prefix > 128:
		return &ConfigError{Field: "IPv6Prefix"}
	case c.MaxEntries <= 0:
		return &ConfigError{Field: "MaxEntries"}
	case c.Prune <= 0:
		return &ConfigError{Field: "Prune"}
	}
	return nil
}

// Limiter admits attempts and requests. Build one with New; it is safe for
// concurrent use.
type Limiter struct {
	evicted    func(Eviction)
	now        func() time.Time
	cancel     context.CancelFunc
	done       chan struct{}
	ip         *dimension[netip.Addr]
	account    *dimension[Account]
	known      *dimension[string]
	request    *dimension[netip.Addr]
	lookup     *dimension[Account]
	prune      time.Duration
	ipv6Prefix int
	lastID     uint64
	mu         sync.Mutex // guards ip, account, known, lookup, lastID and each Reservation's settled
	// requestMu guards request alone, so a flood of Request calls
	// never queues sign-in admission behind its evictions.
	requestMu sync.Mutex
}

// New returns a Limiter whose prune goroutine runs until ctx ends or
// Shutdown. It refuses non-positive limits and windows, an IPv6Prefix
// outside 48 to 128, and a non-positive MaxEntries or Prune, each with
// *ConfigError naming the field.
func New(ctx context.Context, cfg Config) (*Limiter, error) {
	return newLimiter(ctx, &cfg, time.Now)
}

func newLimiter(ctx context.Context, cfg *Config, now func() time.Time) (*Limiter, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	l := &Limiter{
		evicted:    cfg.Evicted,
		now:        now,
		cancel:     cancel,
		done:       make(chan struct{}),
		prune:      cfg.Prune,
		ipv6Prefix: cfg.IPv6Prefix,
	}
	l.ip = newDimension[netip.Addr]("ip", cfg.IP, cfg.MaxEntries)
	l.account = newDimension[Account]("account", cfg.Account, cfg.MaxEntries)
	l.known = newDimension[string]("known", cfg.Known, cfg.MaxEntries)
	l.request = newDimension[netip.Addr]("request", cfg.Request, cfg.MaxEntries)
	l.lookup = newDimension[Account]("lookup", cfg.Lookup, cfg.MaxEntries)
	go l.pruneLoop(ctx)
	return l, nil
}

// Attempt is one authentication attempt to admit.
type Attempt struct {
	IP IP
	// Browser is the ID of the browser the caller knows as one of Account's
	// user, "" for a new one. The ID is the caller's own, never what a request
	// says of itself, and no two browsers of any two users share one. It counts
	// only when Account is a UserKey, and then the attempt is outside of the
	// account's window: the caller counts failures on that browser itself.
	Browser string
	// Account is zero for an IP-only attempt, one that names no account.
	Account Account
	// OmitIP leaves the IP dimension out: IP is neither checked nor charged.
	// It is for a caller already holding a full session for Account (a
	// step-up, a current-password check), and needs an Account. A zero IP
	// without OmitIP is still the shared "unknown" key. With a known Browser no
	// dimension is left, so nothing here bounds the attempt: ask [Limiter.Known]
	// first, and count its failures on the browser.
	OmitIP bool
	// MaskAccountLimit admits an attempt whose account's window is full as a
	// masked Reservation, which counts on the IP alone. Never sign in on a masked
	// one, also with the right password: answer as for a wrong one and call Fail,
	// and the answer does not tell that others failed on the account. It needs an
	// Account and the IP.
	MaskAccountLimit bool
	// Binding is the first step's Reservation.Binding, for a later step of the
	// same sign-in. The step then counts as a known browser's only when the
	// first one did, on the same browser and user, and only when the caller finds
	// that browser again and passes it as Browser too. A later step without a
	// Binding counts as a first one.
	Binding Binding
}

var (
	errNoDimension    = errors.New("ratelimit: an Attempt with OmitIP needs an Account")
	errMaskDimensions = errors.New("ratelimit: an Attempt with MaskAccountLimit needs an Account and the IP")
	errNoAccount      = errors.New("ratelimit: a Lookup needs an Account")
)

// Attempt reserves one failure slot in every applicable dimension under the
// lock and refuses with *RefusedError when any is full: the IP dimension
// unless OmitIP, and the account's, except for an attempt from a known Browser
// that its Binding admits. A full account's window admits a MaskAccountLimit
// attempt masked. An Attempt that lacks what its flags need fails with an error
// that is no *RefusedError. A reservation is a recorded failure until Succeed or
// Cancel, so an abandoned one never leaks a free attempt.
func (l *Limiter) Attempt(a Attempt) (*Reservation, error) {
	switch {
	case a.OmitIP && a.Account.isZero():
		return nil, errNoDimension
	case a.MaskAccountLimit && (a.OmitIP || a.Account.isZero()):
		return nil, errMaskDimensions
	}
	r := &Reservation{l: l, ip: a.IP.bucket(l.ipv6Prefix), account: a.Account, ipOmitted: a.OmitIP, binding: Binding{state: boundNew}}
	if a.Browser != "" && a.Account.user && a.Binding.admits(a.Account, a.Browser) {
		r.binding = Binding{state: boundKnown, userID: a.Account.id, browser: a.Browser}
	}
	if err := l.reserve(r, a.MaskAccountLimit); err != nil {
		return nil, err
	}
	return r, nil
}

// reserve checks every dimension that applies to r under l.mu and, when
// none refuses, adds r's entry to each. With mask a full account's window
// refuses nothing: r becomes masked and keeps no account, so it counts on the
// IP alone, and no refusal carries the account's wait.
func (l *Limiter) reserve(r *Reservation, mask bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	ref := RefusedError{}
	refuse := func(dim string, wait time.Duration) {
		if wait > ref.RetryAfter {
			ref = RefusedError{Dimension: dim, RetryAfter: wait}
		}
	}
	if !r.ipOmitted {
		refuse(l.ip.name, l.ip.check(r.ip, now))
	}
	if r.inAccount() {
		if wait := l.account.check(r.account, now); wait > 0 && mask {
			r.masked, r.account = true, Account{}
		} else {
			refuse(l.account.name, wait)
		}
	}
	if ref.RetryAfter > 0 {
		return &ref
	}
	l.lastID++
	r.id = l.lastID
	e := entry{at: now, id: r.id, pending: true}
	if !r.ipOmitted {
		l.ip.add(r.ip, e)
	}
	if r.inAccount() {
		l.account.add(r.account, e)
	}
	return nil
}

// Known counts one sign-in from the known browser with this ID, and reports
// whether its window had room. With none the caller takes the request for a new
// browser's. Ask it at every step of a sign-in. Each ID has a window of its own,
// so a stolen cookie fills nobody else's.
func (l *Limiter) Known(browser string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now() // read under the lock, as reserve does, so a window's entries stay in time order
	if l.known.check(browser, now) > 0 {
		return false
	}
	l.known.add(browser, entry{at: now})
	return true
}

// CheckIP refuses with *RefusedError when ip's failure window is full, and
// reserves nothing: a sign-in calls it before it looks up the typed name's
// user, so a client the IP dimension refuses costs no lookup. The Attempt
// that follows checks the window again.
func (l *Limiter) CheckIP(ip IP) error {
	key := ip.bucket(l.ipv6Prefix)
	l.mu.Lock()
	defer l.mu.Unlock()
	if wait := l.ip.check(key, l.now()); wait > 0 {
		return &RefusedError{Dimension: l.ip.name, RetryAfter: wait}
	}
	return nil
}

// Request counts one call on an anonymous route, refusing with
// *RefusedError when ip's request window is full. A refused call is not
// counted.
func (l *Limiter) Request(ip IP) error {
	key := ip.bucket(l.ipv6Prefix)
	l.requestMu.Lock()
	defer l.requestMu.Unlock()
	now := l.now()
	if wait := l.request.check(key, now); wait > 0 {
		return &RefusedError{Dimension: l.request.name, RetryAfter: wait}
	}
	l.request.add(key, entry{at: now})
	return nil
}

// Lookup counts one call for acct, such as one to a service that knows stolen
// passwords, refusing with *RefusedError when acct's lookup window is full. A
// refused call is not counted, and a counted one is never given back. The zero
// Account is an error that is no *RefusedError.
func (l *Limiter) Lookup(acct Account) error {
	if acct.isZero() {
		return errNoAccount
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if wait := l.lookup.check(acct, now); wait > 0 {
		return &RefusedError{Dimension: l.lookup.name, RetryAfter: wait}
	}
	l.lookup.add(acct, entry{at: now})
	return nil
}

// Shutdown stops the prune goroutine and blocks until it has exited or ctx
// ends, returning nil in the first case and ctx.Err() in the second. Exit
// is checked before ctx, so once the goroutine is gone Shutdown returns nil
// even for an expired ctx. It is safe to call more than once.
func (l *Limiter) Shutdown(ctx context.Context) error {
	l.cancel()
	select {
	case <-l.done:
		return nil
	default:
	}
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Limiter) pruneLoop(ctx context.Context) {
	defer close(l.done)
	ticker := time.NewTicker(l.prune)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.reportEvictions()
			return
		case <-ticker.C:
			l.tick()
		}
	}
}

func (l *Limiter) tick() {
	l.pruneAll()
	l.reportEvictions()
}

func (l *Limiter) pruneAll() {
	l.mu.Lock()
	now := l.now()
	l.ip.prune(now)
	l.account.prune(now)
	l.known.prune(now)
	l.lookup.prune(now)
	l.mu.Unlock()
	l.requestMu.Lock()
	defer l.requestMu.Unlock()
	l.request.prune(l.now())
}

// reportEvictions hands Evicted one Eviction per dimension that evicted
// keys at their limit since the last report. It calls Evicted after
// releasing both locks, so a slow Evicted never stalls admission.
func (l *Limiter) reportEvictions() {
	if l.evicted == nil {
		return
	}
	counts := make([]Eviction, 0, 5)
	l.mu.Lock()
	counts = append(counts, Eviction{l.ip.name, l.ip.drain()}, Eviction{l.account.name, l.account.drain()}, Eviction{l.known.name, l.known.drain()}, Eviction{l.lookup.name, l.lookup.drain()})
	l.mu.Unlock()
	l.requestMu.Lock()
	counts = append(counts, Eviction{l.request.name, l.request.drain()})
	l.requestMu.Unlock()
	for _, c := range counts {
		if c.Keys > 0 {
			l.evicted(c)
		}
	}
}
