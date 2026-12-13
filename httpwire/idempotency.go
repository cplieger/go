package httpwire

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
)

// IdempotencyKey is the (row, key) a kept answer is held under, and the
// credential that sent it. Credential is the admitted principal's, as the
// guard gave it: a non-secret id namespaced by its kind (session:, key:).
// A store keys a record by Sum and keeps none of these strings.
type IdempotencyKey struct {
	Credential string
	Row        string
	Key        string
}

// replayRevision leads every replay hash, so records of another revision
// are never found. Each hash takes a distinct count of parts, which
// lengthPrefixed keeps apart.
const replayRevision = "httpwire-replay-2"

// Sum is the (row, key) digest a store keys the record by.
func (k IdempotencyKey) Sum() [32]byte {
	return replayHash(k.Row, k.Key)
}

// credentialSum is the digest a record and the binder's count carry for
// cred.
func credentialSum(cred string) [32]byte {
	return replayHash(cred)
}

func replayHash(parts ...string) [32]byte {
	return sha256.Sum256([]byte(lengthPrefixed(append([]string{replayRevision}, parts...)...)))
}

// KeptAnswer is a Keyed row's settled answer, frozen once, which a resend
// with the same key, credential and fingerprint is answered with until
// Expires. Every value a store answers is owned by the caller.
type KeptAnswer struct {
	// Expires ends the record: after it the key runs as new.
	Expires     time.Time
	ContentType string
	ETag        string
	Location    string
	// Code is a refusal's envelope code; empty on a success.
	Code errcode.Code
	// Scope names what the answer discloses, for a row's ReplayCheck.
	Scope string
	// RunID is the request id of the run that produced the answer.
	RunID string
	Body  []byte
	// RetryAfter is a kept refusal's; zero on a success.
	RetryAfter time.Duration
	// Status is the status the first run answered, a declared success or
	// a refusal.
	Status      int
	Fingerprint [32]byte
	// Credential is the digest of the credential the first run was
	// admitted under; an arrival under another answers
	// idempotency_credential_changed.
	Credential [32]byte
	// Unconfirmed marks a record the store holds but will not replay, since
	// its own state no longer stands behind it: it answers
	// idempotency_record_stale.
	Unconfirmed bool
}

// IdempotencyStore keeps settled answers for one serving process, which
// holds its exclusive lock from before New returns. It keeps one record
// per IdempotencyKey.Sum and judges each record's Expires by its own wall
// clock, expiring records itself. Every Expires the binder hands a store
// is a whole millisecond, and the store answers it unchanged. Every call
// honours its context's deadline.
type IdempotencyStore interface {
	// Load answers k's record before its Expires.
	Load(ctx context.Context, k IdempotencyKey) (KeptAnswer, bool, error)
	// Confirm reads k's record in one write transaction: a record before
	// its Expires is answered as committed; with none and insert set, it
	// writes a and answers it; else it answers not found.
	Confirm(ctx context.Context, k IdempotencyKey, a KeptAnswer, insert bool) (KeptAnswer, bool, error)
}

// IdempotencyOutcome is what a keyed request met instead of a first run.
type IdempotencyOutcome string

// The outcomes an Observer is told of.
const (
	OutcomeReplayed IdempotencyOutcome = "replayed" // a kept answer was written again
	OutcomeJoined   IdempotencyOutcome = "joined"   // the request waited for the run in flight and wrote its answer
	OutcomeReused   IdempotencyOutcome = "reused"   // the key was held for another request
)

// IdempotencyEvent is one outcome on one row, for the app's counters.
type IdempotencyEvent struct {
	Row     string
	Outcome IdempotencyOutcome
}

// IdempotencyOptions configures every Keyed row. Each zero value is its
// default; New refuses a value outside its bound.
type IdempotencyOptions struct {
	// Store keeps settled answers; a table with a Keyed row needs one, a
	// pointer no other New was given.
	Store IdempotencyStore
	// Observer is told of each outcome other than a first run.
	Observer func(IdempotencyEvent)
	// MaxAnswer is the largest body kept: 64 KiB when zero, else 1 KiB to
	// 1 MiB. KeepAnswer refuses a larger one with ErrAnswerTooLarge.
	MaxAnswer int
	// MaxPerCredential bounds one credential's runs in flight: 1,000 when
	// zero, else 1 to 10,000.
	MaxPerCredential int
}

// WithIdempotency configures the Keyed rows; without it each default holds.
func WithIdempotency(o IdempotencyOptions) Option {
	return func(opts *options) { opts.idem = o }
}

// IdempotencyCall is what a Keyed row's handler needs to commit its record
// in its effect's transaction.
type IdempotencyCall struct {
	// Expires is the record's: Now plus the run's budget plus the row's
	// Window.
	Expires time.Time
	// Now is the wall time at admission, a whole millisecond.
	Now         time.Time
	Key         IdempotencyKey
	Fingerprint [32]byte
}

// Idempotency answers, inside a Keyed row's handler, its key, fingerprint,
// Expires and admission time; ok is false anywhere else.
func Idempotency(ctx context.Context) (c IdempotencyCall, ok bool) {
	kr, ok := runOf(ctx)
	if !ok {
		return IdempotencyCall{}, false
	}
	return kr.call, true
}

// IdempotencyPolicy is a Keyed row's published policy, its OpenAPI
// operation's x-idempotency member.
type IdempotencyPolicy struct {
	Scope      string `json:"scope"`
	Concurrent string `json:"concurrent"`
	Kept       string `json:"kept"`
	Result     string `json:"result,omitempty"`
	// WindowS is the row's Window in whole seconds, rounded down.
	WindowS int64 `json:"window_s"`
}

// PolicyOf answers a Keyed row's published policy, read from the row as
// Derive leaves it (its Window set); ok is false for a row that is not
// Keyed.
func PolicyOf(ep *Endpoint) (p IdempotencyPolicy, ok bool) {
	if !ep.Keyed {
		return IdempotencyPolicy{}, false
	}
	return IdempotencyPolicy{
		WindowS:    int64(ep.Window / time.Second),
		Scope:      "credential,operation",
		Concurrent: "join",
		Kept:       "success_and_refusals",
		Result:     ep.Result,
	}, true
}

type idemCallKey struct{}

// The length bounds of an Idempotency-Key, in base64url characters inside its
// RFC 9651 String, the quotes not counted. A UUID is 36 such characters.
const (
	IdempotencyKeyMin = 22
	IdempotencyKeyMax = 255
)

const (
	headerIdempotencyKey = "Idempotency-Key"
	// maxEntries bounds the runs in flight across credentials.
	maxEntries = 10_000
)

// idemLimits are IdempotencyOptions with each default filled in.
type idemLimits struct {
	maxAnswer int
	perCred   int
}

// limits checks o against each bound, answering every refusal.
func (o IdempotencyOptions) limits() (l idemLimits, problems []string) {
	l = idemLimits{
		maxAnswer: cmp.Or(o.MaxAnswer, 64<<10),
		perCred:   cmp.Or(o.MaxPerCredential, 1000),
	}
	bound := func(name string, set bool, v, lo, hi int64, unit string) {
		if set && (v < lo || v > hi) {
			problems = append(problems, fmt.Sprintf("%s %d is outside %d to %d%s", name, v, lo, hi, unit))
		}
	}
	bound("MaxAnswer", o.MaxAnswer != 0, int64(o.MaxAnswer), 1<<10, 1<<20, " bytes")
	bound("MaxPerCredential", o.MaxPerCredential != 0, int64(o.MaxPerCredential), 1, maxEntries, "")
	return l, problems
}

// idempotencyKeyOf reads r's Idempotency-Key: required on a Keyed row, as
// one RFC 9651 sf-string (draft-ietf-httpapi-idempotency-key-header-09
// section 2.1) of 22 to 255 base64url characters (section 5, so a key is
// long enough to be unique), and refused on every other row.
func idempotencyKeyOf(r *http.Request, ep *Endpoint) (string, *Error) {
	vs, sent := r.Header[headerIdempotencyKey]
	switch {
	case !ep.Keyed && sent:
		return "", &Error{Code: codeKeyUnsupported, Message: "this endpoint takes no Idempotency-Key"}
	case !ep.Keyed:
		return "", nil
	case !sent:
		return "", &Error{Code: codeKeyRequired, Message: "this endpoint needs an Idempotency-Key"}
	}
	if len(vs) == 1 {
		if key, ok := parseSFString(strings.Trim(vs[0], " \t")); ok && isKeyText(key) {
			return key, nil
		}
	}
	return "", &Error{Code: codeKeyInvalid, Message: "the Idempotency-Key is not one quoted string of 22 to 255 base64url characters"}
}

// isKeyText reports whether key is IdempotencyKeyMin to IdempotencyKeyMax
// characters of the RFC 4648 section 5 alphabet.
func isKeyText(key string) bool {
	if len(key) < IdempotencyKeyMin || len(key) > IdempotencyKeyMax {
		return false
	}
	for i := range len(key) {
		switch c := key[i]; {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// parseSFString unquotes an RFC 9651 section 3.3.3 String: printable ASCII
// between quotes, in which a backslash escapes only a quote or a backslash.
// Nothing may follow the closing quote, parameters included.
func parseSFString(v string) (string, bool) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return "", false
	}
	var b strings.Builder
	for i := 1; i < len(v)-1; i++ {
		switch c := v[i]; {
		case c == '\\':
			i++
			if i == len(v)-1 || v[i] != '"' && v[i] != '\\' {
				return "", false
			}
			b.WriteByte(v[i])
		case c == '"', c < 0x20, c > 0x7e:
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// sfString is s as an RFC 9651 sf-string, for an s of printable ASCII.
func sfString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// isAccountHint reports whether s is a session's account hint: 128 bits
// in canonical unpadded base64url, 22 characters.
func isAccountHint(s string) bool {
	if len(s) != 22 {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil && len(b) == 16
}

// fingerprint is SHA-256 over the row name and the request as sent: its
// path values, query and declared headers, its If-Match tag and a JSON
// body in canonical form, so a body's
// spelling changes nothing while a value the decoder would merge (an
// optional member sent as its zero value) does. Each part is
// length-prefixed.
func fingerprint(row string, d *decoded) ([32]byte, error) {
	var body []byte
	if d.jsonBody != nil {
		var err error
		if body, err = canonicalJSON(d.jsonBody); err != nil {
			return [32]byte{}, err
		}
	}
	parts := append([]string{row, form(d.sent.query), form(d.sent.headers), string(body), d.ifMatch}, d.sent.path...)
	return sha256.Sum256([]byte(lengthPrefixed(parts...))), nil
}
