package httpwire

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/cplieger/go/core/sealed"
)

// Option configures New. When an option is given twice, the last one wins.
type Option func(*options)

type options struct {
	guard        Guard
	feed         feedPosition
	keyRate      KeyLimiter
	cursorOwner  func(Principal) string
	hold         func(*http.Request) (release func(), refusal *Error)
	floor        *ClientFloor
	sealer       *sealed.Sealer
	logger       *slog.Logger
	idem         IdempotencyOptions
	appVersion   string
	schema       []byte
	reference    []byte
	keyRateSet   bool
	schemaSet    bool
	referenceSet bool
	sealerSet    bool
}

type feedPosition interface {
	Position(r *http.Request, kinds []string) string
}

// WithSchema hands New the table's committed OpenAPI document, which the
// API serves and never reads. New requires it.
func WithSchema(doc []byte) Option {
	return func(o *options) { o.schema, o.schemaSet = doc, true }
}

const maxAppVersion = 128

// WithAppVersion gives out the app's own version, such as "v1.2.0", in
// VersionRow's answer. Without it the answer names the API's version alone,
// since an app's version tells a stranger which of its holes are open.
func WithAppVersion(v string) Option {
	return func(o *options) { o.appVersion = v }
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

// WithHold sets the hold a row that is held runs under (Held, a Stream, a Socket
// and its check), called once for each request
// that reaches it, after admission, Account-Expect and the key rate and
// before the wire version check, with a bodiless copy of the request. Its
// refusal must leave the app's state and the caller's retry eligibility
// unchanged. docs/binder.md "The order on every row" step 5 says which
// codes it may use and when a non-nil release runs. New requires it for a
// Held, Stream or Socket row unless the guard counts (HoldGuard), which it
// cannot for a Public one.
func WithHold(fn func(r *http.Request) (release func(), refusal *Error)) Option {
	return func(o *options) { o.hold = fn }
}

// ClientFloor compares the version an installed client sends in
// Client-Version (HeaderClientVersion) with this server's floor, and
// refuses one below it.
type ClientFloor struct {
	// Below reports whether a client version is under the floor.
	Below func(version string) bool
	// Required reports whether r must carry Client-Version; a request
	// it answers true for without one is refused. Nil requires it on no
	// request. A present header is always checked, but on VersionRow, which no
	// floor refuses. A Redirect row and one under /.well-known/ is never
	// asked it, since a browser calls them by itself and sends no header of a
	// page.
	Required func(r *http.Request) bool
	// Message is the one line naming this server's version and the client
	// release to install, the message of every floor refusal.
	Message string
}

// WithClientFloor turns on the client version floor, which ServeHTTP
// checks on every request before routing. New requires it exactly when
// the table's ClientVersion is set, with Below set and Message one line of
// valid UTF-8, at most 4096 bytes.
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
// request this API serves, or a ListenerResponder refusal of a path it
// claims, included. Without it, each line goes to slog.Default() as it is
// when the line is written.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}
