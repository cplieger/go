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

	"github.com/cplieger/go/httpserver/v2"
)

// IdempotencyKey is the slot a kept answer is held under: the key one
// credential sent on one row. Credential is a non-secret identifier
// namespaced by its kind (session:, key:), never token or key material.
type IdempotencyKey struct {
	Credential string
	Row        string
	Key        string
}

// replayRevision leads every slot hash, so records of another revision
// are never found. Each hash takes a distinct count of parts, which
// lengthPrefixed keeps apart.
const replayRevision = "httpwire-replay-2"

// Sum is the slot's digest, which every record, hold and claim is keyed by.
func (k IdempotencyKey) Sum() [32]byte {
	return replayHash(k.Credential, k.Row, k.Key)
}

// HolderSum is the digest of a row's key across credentials, which a
// store maps to the Sum of the slot holding it.
func HolderSum(row, key string) [32]byte {
	return replayHash(row, key)
}

// CredentialSum is the digest a credential's count of claims is kept
// under; no record or holder carries it.
func CredentialSum(cred string) [32]byte {
	return replayHash(cred)
}

func replayHash(parts ...string) [32]byte {
	return sha256.Sum256([]byte(lengthPrefixed(append([]string{replayRevision}, parts...)...)))
}

// KeptAnswer is a Keyed row's settled answer, frozen once, which a resend
// with the same key and fingerprint is answered with until Expires. Every
// value a store answers is owned by the caller.
type KeptAnswer struct {
	// Expires ends the replay; from it until Expires plus SlotGrace the
	// record is a tombstone, answered idempotency_record_expired.
	Expires     time.Time
	ContentType string
	ETag        string
	Location    string
	// Code is a refusal's envelope code; empty on a success.
	Code httpserver.ErrorCode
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
	// Unconfirmed marks a record the store holds but will not replay, since
	// its own state no longer stands behind it: it answers
	// idempotency_record_stale.
	Unconfirmed bool
}

// SlotGrace is how long past its Expires a slot stays held, as a
// tombstone: the slot's end is Expires plus SlotGrace.
const SlotGrace = 30 * 24 * time.Hour

// IdempotencyStore keeps settled answers for one serving process, which
// holds its exclusive lock from before New returns. A store reads no
// clock: every call is handed the binder's time, by which it judges each
// slot's end, and every slot-writing transaction raises the store's mark
// to that time. Every time the binder hands a store, a KeptAnswer's
// Expires included, is a whole millisecond, and the store answers it
// unchanged. Every call honours its context's deadline.
type IdempotencyStore interface {
	// Load answers slot k's record or tombstone before the slot's end.
	Load(ctx context.Context, k IdempotencyKey, now time.Time) (KeptAnswer, bool, error)
	// Holder answers the Sum of the slot holding (row, key) before its end.
	Holder(ctx context.Context, row, key string, now time.Time) (slot [32]byte, found bool, err error)
	// Confirm reads slot k in one write transaction: a record there is
	// answered as committed; with none and insert set, it writes a under
	// the insert rule and answers it; else it answers not found.
	Confirm(ctx context.Context, k IdempotencyKey, a KeptAnswer, insert bool, now time.Time) (KeptAnswer, bool, error)
	// Sweep deletes every entry past its slot's end, and only those.
	Sweep(ctx context.Context, now time.Time) error
	// Mark answers the greatest time a slot write was handed.
	Mark(ctx context.Context) (time.Time, error)
	// LatestExpiry answers the greatest Expires over every entry, unfiltered
	// by time; found is false for an empty store.
	LatestExpiry(ctx context.Context) (latest time.Time, found bool, err error)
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
	// Expires is the record's, the binder's time at admission plus the
	// run's budget plus the row's Window.
	Expires time.Time
	// Now is the binder's time at admission, by which an insert judges an
	// entry's end.
	Now         time.Time
	Key         IdempotencyKey
	Fingerprint [32]byte
}

// Idempotency answers, inside a Keyed row's handler, its slot, fingerprint,
// Expires and the binder's time; ok is false anywhere else.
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
	return err == nil && len(b) == 16 && base64.RawURLEncoding.EncodeToString(b) == s
}

// isHintText reports whether s is printable ASCII, all an sf-string holds
// (RFC 9651 section 3.3.3).
func isHintText(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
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
	parts := append([]string{row, form(d.sent.query), form(d.sent.headers), string(body), d.ifMatch.String()}, d.sent.path...)
	return sha256.Sum256([]byte(lengthPrefixed(parts...))), nil
}
