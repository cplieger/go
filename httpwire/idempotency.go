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

	"github.com/cplieger/go/core/errcode"
)

// IdempotencyKey is the (row, key) a kept answer is held under. A store
// keys a record by Sum and keeps neither string.
type IdempotencyKey struct {
	Row string
	Key string
	// revision is one of the former revisions, or empty for the one of now.
	revision string
}

// revisions lead every replay hash, the first one all that are made now. What a
// hash covers changes with a new first one. The one before stays behind it
// until every app has had the update for 7 days, the longest window: a record
// under it says that the key was used before the update, and nothing more. Each
// hash takes a distinct count of parts, which lengthPrefixed keeps apart.
var revisions = []string{"httpwire-replay-2"}

// Sum is the (row, key) digest a store keys the record by.
func (k IdempotencyKey) Sum() [32]byte {
	return revisionHash(cmp.Or(k.revision, revisions[0]), k.Row, k.Key)
}

// credentialSum is the digest a record and the binder's count carry for
// p's credential, admitted by scheme. It covers p's kind and the scheme, so a
// session and a key never match, and two issuers of keys neither, whatever
// strings the guard gives them.
func credentialSum(p Principal, scheme string) [32]byte {
	return replayHash("credential", kindWords[p.kind], scheme, p.credential)
}

// kindWords names each principal kind in a credential digest.
var kindWords = map[ShapeKind]string{ShapeSession: "session", ShapeKey: "key"}

func replayHash(parts ...string) [32]byte { return revisionHash(revisions[0], parts...) }

func revisionHash(revision string, parts ...string) [32]byte {
	return sha256.Sum256([]byte(lengthPrefixed(append([]string{revision}, parts...)...)))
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
	// RunID is the request id of the run that produced the answer.
	RunID string
	Body  []byte
	// RetryAfter is a kept refusal's; zero on a success.
	RetryAfter time.Duration
	// Status is the status the first run answered, a declared success or
	// a refusal.
	Status      int
	Fingerprint [32]byte
	// Credential is the digest of the scheme, kind and credential of the principal
	// the first run was admitted as; an arrival under another answers
	// idempotency_credential_changed.
	Credential [32]byte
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

// IdempotencyOptions configures every Keyed row. Each zero value is its
// default; New refuses a value outside its bound.
type IdempotencyOptions struct {
	// Store keeps settled answers; a table with a Keyed row needs one.
	Store IdempotencyStore
	// MaxAnswer is the largest body kept: 64 KiB when zero, else 1 KiB to
	// 1 MiB. KeepAnswer refuses a larger one with ErrAnswerTooLarge.
	MaxAnswer int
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
	// Now is the wall time of the key's lookup, a whole millisecond.
	Now         time.Time
	Key         IdempotencyKey
	Fingerprint [32]byte
}

// Idempotency answers, inside a Keyed row's handler, its key, fingerprint,
// Expires and lookup time; ok is false anywhere else.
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
		WindowS: int64(ep.Window / time.Second),
	}, true
}

type idemCallKey struct{}

// The length bounds of an Idempotency-Key, in base64url characters inside its
// RFC 9651 String, the quotes not counted. A UUID is 36 such characters.
const (
	IdempotencyKeyMin = 22
	IdempotencyKeyMax = 255
)

const headerIdempotencyKey = "Idempotency-Key"

// idemLimits are IdempotencyOptions with each default filled in.
type idemLimits struct {
	maxAnswer int
}

// limits checks o against each bound, answering every refusal.
func (o IdempotencyOptions) limits() (l idemLimits, problems []string) {
	l = idemLimits{maxAnswer: cmp.Or(o.MaxAnswer, 64<<10)}
	bound := func(name string, set bool, v, lo, hi int64, unit string) {
		if set && (v < lo || v > hi) {
			problems = append(problems, fmt.Sprintf("%s %d is outside %d to %d%s", name, v, lo, hi, unit))
		}
	}
	bound("MaxAnswer", o.MaxAnswer != 0, int64(o.MaxAnswer), 1<<10, 1<<20, " bytes")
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
		return "", &Error{Code: CodeIdempotencyKeyUnsupported, Message: "this endpoint takes no Idempotency-Key"}
	case !ep.Keyed:
		return "", nil
	case !sent:
		return "", &Error{Code: CodeIdempotencyKeyRequired, Message: "this endpoint needs an Idempotency-Key"}
	}
	if len(vs) == 1 {
		if key, ok := parseSFString(strings.Trim(vs[0], " \t")); ok && isKeyText(key) {
			return key, nil
		}
	}
	return "", &Error{Code: CodeIdempotencyKeyInvalid, Message: "the Idempotency-Key is not one quoted string of 22 to 255 base64url characters"}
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

// fingerprint is SHA-256 over the row name, the version the request
// names, for which its answer was written, and the request as sent: its path values, query and declared headers, its If-Match tag, the JSON body
// bytes the strict reader passed and the guard headers it carries. Each part
// is length-prefixed. A query url.ParseQuery refuses is its raw bytes as one
// field, which no form is, so it never shares a fingerprint with a query
// that parses. The guard headers are a last part exactly where the guard
// reads one from the principal on the row (guardSent is nil elsewhere), with
// the name of each it reads, sent or not: a row's path gives every request
// the same number of parts before it, and a record kept before the table
// declared one of them, which may be another identity's, matches no request.
func fingerprint(row string, built APIVersion, d *decoded, guardSent map[string][]string) [32]byte {
	query := form(d.sent.query)
	if d.sent.rawQuery != "" {
		query = lengthPrefixed(d.sent.rawQuery)
	}
	parts := append([]string{row, built.String(), query, form(d.sent.headers), string(d.jsonBody), d.ifMatch}, d.sent.path...)
	if guardSent != nil {
		parts = append(parts, form(guardSent))
	}
	return sha256.Sum256([]byte(lengthPrefixed(parts...)))
}
