package httpwire

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/cplieger/go/sealed"
)

// Option configures New. When an option is given twice, the last one wins.
type Option func(*options)

type options struct {
	guard        Guard
	feed         feedPosition
	keyRate      KeyLimiter
	cursorOwner  func(Principal) string
	hold         func(*http.Request) (release func(), refusal *Error)
	origins      func() []string
	floor        *ClientFloor
	sealer       *sealed.Sealer
	logger       *slog.Logger
	schema       []byte
	reference    []byte
	idem         IdempotencyOptions
	keyRateSet   bool
	schemaSet    bool
	referenceSet bool
	sealerSet    bool
	keyed        bool // the test hook letting New serve Keyed rows
}

type feedPosition interface {
	Position(r *http.Request, kinds []string) string
}

// keyedServed is whether New serves Keyed rows by default: false, since
// this dev tag ships none; only the package's tests set it.
var keyedServed bool

// withKeyed lets New serve Keyed rows; httpwiretest's tests reach it
// through wirelink.
func withKeyed() Option {
	return func(o *options) { o.keyed = true }
}

// WithSchema hands New the table's committed OpenAPI document, which the
// API serves and hashes into its wire version and never reads. New
// requires it.
func WithSchema(doc []byte) Option {
	return func(o *options) { o.schema, o.schemaSet = doc, true }
}

// WithOrigins names the origins, each scheme://host[:port], that a write
// carrying a table cookie scheme's cookie may name in Origin when it has no
// Sec-Fetch-Site. httpserver.CrossOrigin calls fn from concurrent requests,
// so a changed answer applies to the next request. Without it, only
// Sec-Fetch-Site: same-origin admits such a write.
func WithOrigins(fn func() []string) Option {
	return func(o *options) { o.origins = fn }
}

// WithGuard sets the guard that admits each row's principal; nil is none,
// and New then refuses every row whose class is not Public.
func WithGuard(g Guard) Option {
	return func(o *options) { o.guard = g }
}

// WithCursorOwner names the owner a list cursor is bound to from the
// admitted principal: one answer for every session of one person. New
// requires it when a row's class is not Public; "" answers
// internal_not_run.
func WithCursorOwner(fn func(Principal) string) Option {
	return func(o *options) { o.cursorOwner = fn }
}

// KeyLimiter spends one token of a key's bucket, or answers how long until
// one is back. httpserver's KeyedRateLimiter is one.
type KeyLimiter interface {
	Take(key string) (wait time.Duration, ok bool)
}

// WithKeyRate takes one token from l per admitted key principal, under its
// credential. New requires it when a row's class admits a key, and refuses
// a nil l.
func WithKeyRate(l KeyLimiter) Option {
	return func(o *options) { o.keyRate, o.keyRateSet = l, true }
}

// WithHold sets the hold a Held row runs under, called once per request
// after admission, Account-Expect and the key rate, with a bodiless copy
// of it. A refusal is written as returned when the row's union holds its
// code, the catalog flags it PreLookup and it is held_limit or not one of
// httpwire's own codes, else as internal_not_run, logged. Otherwise the
// binder calls a non-nil release once, when it finishes the request.
// httpwire counts no held requests. New requires it for a Held or Keyed row.
func WithHold(fn func(r *http.Request) (release func(), refusal *Error)) Option {
	return func(o *options) { o.hold = fn }
}

// ClientFloor refuses an installed client below this server's floor, read
// from the table's ClientHeader.
type ClientFloor struct {
	// Below reports whether a client version is under the floor.
	Below func(version string) bool
	// Message is the one line naming this server's version and the client
	// release to install.
	Message func(version string) string
	// Required reports whether r must carry the client header; a request
	// it answers true for without one is refused with Message(""). Nil
	// requires it on no request. A present header is always checked.
	Required func(r *http.Request) bool
}

// WithClientFloor turns on the client version floor, which ServeHTTP
// checks on every request before routing. New requires it exactly when
// the table names a ClientHeader, with Below and Message set.
func WithClientFloor(f ClientFloor) Option {
	return func(o *options) { o.floor = &f }
}

// WithFeed sets the change feed whose position seeds Feed-Position on every
// 2xx of a row with Changes. New requires it for such a row.
func WithFeed(f interface {
	Position(r *http.Request, kinds []string) string
},
) Option {
	return func(o *options) { o.feed = f }
}

// WithLogger names where the binder's lines go, Catalog.WriteError's for a
// request this API serves included. Without it, each line goes to
// slog.Default() as it is when the line is written.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}
