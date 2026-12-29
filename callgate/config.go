package callgate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/masked"
)

// Config is one service's gate.
type Config struct {
	// Classify reads every error a call function returns, never nil, but
	// one that holds a refusal of the gate's own, and each attempt's non-2xx
	// status as an *httpclient.StatusError once its headers arrive. Read a
	// status in the function's error with errors.As: a reduced error holds
	// only a copy. Only a Limited answer at headers is acted on, at once. A
	// 429 it answers otherwise holds the attempt's pool for its Retry-After,
	// or with none for the curve's current step; with no pool it holds the
	// whole service. Required.
	Classify func(err error) Answer
	// Disables holds the refused-credential record across restarts.
	// Required. Reconfigure tells it from another store with ==, so it is a
	// pointer; a type == cannot compare panics there.
	Disables DisableStore
	// Budget is the upstream's own figures per pool, read with no gate lock
	// held, only for a deferral's Until and State's pool rows, never for a
	// hold's end. Nil for an upstream that reports none.
	Budget func() []Pool
	// PoolOf names the pool a Wrap attempt draws on, for TimeCap and for
	// refusing an attempt on a held pool; Admit reads Attempt.Pool. Nil is
	// pool "" for every attempt, which any pool's hold refuses.
	PoolOf func(*http.Request) string
	// TimeCap paces Background starts by summed response time. Optional.
	TimeCap *TimeCap
	// WriteCap counts writes in windows. Optional.
	WriteCap *WriteCap
	// WriteOf tells whether an attempt whose method is not safe may change
	// the upstream, known false when it cannot tell; it is never asked about
	// a safe method, which is a read. Inside Act an attempt it does not
	// know, or any such attempt when it is nil, is refused write_unclassified.
	// Inside a call or not, net/http following such an attempt or a write it
	// names with another method is refused write_redirect.
	WriteOf func(*http.Request) (write, known bool)
	// Logger receives the gate's own failures, such as a disable record it
	// could not write, a store's named by its error's class (context
	// canceled, deadline exceeded or store error) and never its text; nil is
	// slog.Default(). An attempt logs on the Logger of the Config its call was
	// admitted under, one outside a call on the gate's at its start.
	Logger *slog.Logger
	// Observer receives one call per call and one per state change.
	Observer Observer
	// Service names the upstream in the code grammar ("sonarr", "github").
	// Required.
	Service string
	// Destinations are where the credential may go, built by
	// ParseDestinations. Wrap refuses an attempt, first send or redirect,
	// inside none, destination_refused, judged by the Config its call was
	// admitted under. The zero value is a gate fed only through Admit, and
	// Wrap over it refuses every attempt.
	Destinations Destinations
	// Spacing is the gap between Background starts; 0 is none.
	Spacing time.Duration
}

// validate refuses a Config New could not build a gate from, naming the
// field.
func (c *Config) validate() error {
	switch {
	case c.Classify == nil:
		return errors.New("callgate: Config.Classify is required")
	case c.Disables == nil:
		return errors.New("callgate: Config.Disables is required")
	case !isCode(c.Service):
		return fmt.Errorf("callgate: Config.Service %q is not one or more lowercase letters, digits and underscores", c.Service)
	}
	if err := c.TimeCap.validate(); err != nil {
		return err
	}
	return c.WriteCap.validate()
}

// owned is c, validated, with its own copies of the caps, so a caller
// editing its Config afterwards changes no live gate.
func (c *Config) owned() Config {
	out := *c
	if c.TimeCap != nil {
		t := *c.TimeCap
		t.PoolCap = maps.Clone(t.PoolCap)
		out.TimeCap = &t
	}
	if c.WriteCap != nil {
		w := *c.WriteCap
		w.Windows = slices.Clone(w.Windows)
		out.WriteCap = &w
	}
	return out
}

// Destinations is the entries ParseDestinations kept. A value is never
// changed once built, so every Config copy shares it.
type Destinations struct {
	list []destination
}

// ParseDestinations keeps, in order, each entry that is an absolute http or
// https URL with a host and no userinfo, query, fragment or dot segment, and
// returns the zero-based ascending positions of the rest, never their text,
// nil when it keeps every entry. A kept entry ending in "/" is a subtree
// ("https://ghe.example/api/v3/" admits /api/v3/repos/x, never /api/v3x), any
// other its exact path, a bare origin "/".
func ParseDestinations(entries []string) (kept Destinations, refused []int) {
	for i, raw := range entries {
		dest, ok := parseDestination(raw)
		if !ok {
			refused = append(refused, i)
			continue
		}
		kept.list = append(kept.list, dest)
	}
	return kept, refused
}

// destination is one Destinations entry: an origin and an escaped path, a
// subtree when the path ends in "/".
type destination struct {
	origin, path string
}

// parseDestination is raw as an entry, ok false unless it is an absolute
// http or https URL with a host and no userinfo, query, fragment or dot
// segment.
func parseDestination(raw string) (d destination, ok bool) {
	u, err := url.Parse(raw)
	switch {
	case err != nil, u.Scheme != "http" && u.Scheme != "https", u.Host == "", u.Opaque != "", u.User != nil,
		u.RawQuery != "", u.ForceQuery, strings.Contains(raw, "#"), dotted(u.Path):
		return destination{}, false
	}
	return destination{origin: origin(u), path: escapedPath(u)}, true
}

// inside reports whether u is in one of dests, with no dot segment.
func inside(dests []destination, u *url.URL) bool {
	if u.Opaque != "" || dotted(u.Path) {
		return false
	}
	o, p := origin(u), escapedPath(u)
	for _, d := range dests {
		if o != d.origin {
			continue
		}
		if p == d.path || strings.HasSuffix(d.path, "/") && (p+"/" == d.path || strings.HasPrefix(p, d.path)) {
			return true
		}
	}
	return false
}

// escapedPath is u's escaped path, "/" when it has none (RFC 9110 section
// 4.2.3).
func escapedPath(u *url.URL) string {
	return cmp.Or(u.EscapedPath(), "/")
}

// dotted reports a "." or ".." segment in a decoded path, which the server
// resolves away (RFC 3986 section 5.2.4), so it could leave the prefix.
func dotted(path string) bool {
	for seg := range strings.SplitSeq(path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// isCode reports whether s is in the code grammar: one or more lowercase
// ASCII letters, digits and underscores.
func isCode(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		switch b := s[i]; {
		case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '_':
		default:
			return false
		}
	}
	return true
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
	// Mutates tells the attempts that count; nil counts Config.WriteOf's
	// answer where it knows, else every method RFC 9110 section 9.2.1 does
	// not define as safe.
	Mutates func(*http.Request) bool
	// Store keeps the counted writes across restarts. Required. Like
	// Config.Disables it is a pointer, compared with == by Reconfigure.
	Store   WriteStore
	Windows []WriteWindow
}

// WriteWindow allows at most Limit writes in any Window.
type WriteWindow struct {
	Limit  int
	Window time.Duration
}

// DisableStore keeps a gate's refused-credential records, one per refused
// credential, under the gate's store name: its Service, or Service "/" key
// for a gate of a Set, so gates of any Service can share one store. Each gate
// calls it one call at a time, never under its state lock; gates sharing a
// store call it at once, so it must be safe for concurrent use. It must not
// call the gate. Each method, its Hasher's included, must return once its ctx
// ends: Gate.Bind's wait is bounded by ctx only through them. It serves one
// process, as bbolt's file lock already enforces.
type DisableStore interface {
	// Disables returns gate's records, none when it has none.
	Disables(ctx context.Context, gate string) ([]Record, error)
	// PutDisable adds r to gate's records.
	PutDisable(ctx context.Context, gate string, r Record) error
	// DeleteDisable deletes gate's records with fingerprint.
	DeleteDisable(ctx context.Context, gate, fingerprint string) error
	Hasher
}

// Hasher fingerprints a credential for its disable record. It is the one
// place the gate's credential becomes text.
type Hasher interface {
	Hash(ctx context.Context, credential masked.Secret) (string, error)
	Verify(ctx context.Context, fingerprint string, credential masked.Secret) (bool, error)
}

// Record is a disabled credential: its fingerprint, never the credential,
// why the gate turned it off, and Status, the HTTP status of the answer that
// did, 0 when that answer had none.
type Record struct {
	At          time.Time
	Fingerprint string
	Reason      DisableReason
	Status      int
}

// DisableReason is why the gate turned a credential off. A DisableStore
// keeps the value, so the set only grows and a value never changes meaning.
type DisableReason int

// The disable reasons.
const (
	DisableRefused  DisableReason = iota + 1 // one refusal the classifier attributed to the credential
	DisableRepeated                          // three refusals in a row the classifier did not attribute
)

// String is r's snake_case name, or DisableReason(n) for a value outside the
// set.
func (r DisableReason) String() string {
	switch r {
	case DisableRefused:
		return "refused"
	case DisableRepeated:
		return "repeated"
	}
	return "DisableReason(" + strconv.Itoa(int(r)) + ")"
}

// WriteStore keeps the write cap's counted writes. Each gate calls it one
// call at a time and never under its state lock; a store shared by several
// gates is called by each of them at once, so it must be safe for concurrent
// use. It must not call the gate. Like DisableStore it serves one process.
type WriteStore interface {
	// CountSince returns the writes at or after since and the oldest of
	// them, zero when n is 0. It compares exact time.Time order, so a write
	// at t is not counted for since t.Add(1).
	CountSince(ctx context.Context, since time.Time) (n int, oldest time.Time, err error)
	AddWrite(ctx context.Context, at time.Time) error
	PruneBefore(ctx context.Context, before time.Time) error
}

// Observer is the app's view of the gate's calls and state; either func may
// be nil. Both run with no gate lock held, and gate is the gate's name: its
// Service, or its key in a Set.
type Observer struct {
	// Call fires once per call with its class, its result (ok, refused,
	// limited, transient, deferred, canceled, error, or the refusal's code)
	// and the time it ran after admission.
	Call func(gate string, c Class, result string, took time.Duration)
	// State fires when the gate's State changes, its Until passing included,
	// so a page hears a hold or a wait end with no call made. The changes
	// arrive one at a time, in order.
	State func(gate string, s State)
}

func (t *TimeCap) validate() error {
	if t == nil {
		return nil
	}
	if t.Window <= 0 || t.Cap < 0 {
		return errors.New("callgate: Config.TimeCap needs a Window above 0 and a Cap of 0 or more")
	}
	for pool, d := range t.PoolCap {
		if d <= 0 {
			return fmt.Errorf("callgate: Config.TimeCap.PoolCap[%q] is not above 0", pool)
		}
	}
	return nil
}

func (w *WriteCap) validate() error {
	switch {
	case w == nil:
		return nil
	case w.Store == nil:
		return errors.New("callgate: Config.WriteCap.Store is required")
	case len(w.Windows) == 0:
		return errors.New("callgate: Config.WriteCap needs a window")
	}
	for i, win := range w.Windows {
		if win.Limit <= 0 || win.Window <= 0 {
			return fmt.Errorf("callgate: Config.WriteCap.Windows[%d] needs a Limit and a Window above 0", i)
		}
	}
	return nil
}
