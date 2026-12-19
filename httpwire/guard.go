package httpwire

import (
	"context"
	"net/http"

	"github.com/cplieger/go/errcode"
)

// Guard decides who reaches each row, from the row's Access. It answers a
// value; the binder writes every answer.
type Guard interface {
	// Admit decides one request on one row, before any decoding. r is a
	// bodiless copy and a a copy of the row's Access; holds is true on a
	// Held or Stream row, which runs only under a non-nil admission
	// context that ends with the credential.
	Admit(r *http.Request, row string, a Access, holds bool) Admission
	// Codes are the refusal codes Admit may answer for a row with this
	// Access; each must be PreLookup in the catalog, and neither
	// internal_error nor one of httpwire's own but person_required and
	// accounts_unavailable.
	Codes(a Access) []errcode.Code
}

// ShapeGuard is the optional part of a Guard that projects a principal to
// its shape, for httpwiretest's same-shape check and a feed's views.
type ShapeGuard interface {
	// Shape is the shape of a principal Admit admitted.
	Shape(p Principal) Shape
	// Shapes are every shape the guard can admit.
	Shapes() []Shape
	// Admits reports whether a principal of shape s passes a row with this
	// Access with no step-up: false on every RecentAuth row, and false for
	// a key shape on a PersonOnly row.
	Admits(s Shape, a Access) bool
}

// PersonGuard is the optional part of a Guard that decides an action a row
// lists in PersonActions for a session. New requires it when any row
// lists an action; the binder asks it before a PersonOnly row's handler.
type PersonGuard interface {
	// Person answers nil when the session in ctx may take action now, else
	// an *Error whose code is in the row's union and not one only the
	// binder answers, such as a step-up refusal from Codes, and PreLookup
	// on a PersonOnly row, which decides it before the handler. A 401 is
	// Admit's alone: the writer refuses one Person returns. RequirePerson
	// answers internal_error for any other error.
	Person(ctx context.Context, action string) error
}

// RefusalAuditor is the optional part of a Guard that records a 403 the
// guard did not decide itself: the app's own answer about the caller. A
// 401 is Admit's alone: one written through the catalog after admission
// is refused.
// The binder selects by status, so an app answers another service's
// refusal with a code of another status. It calls Refused once,
// synchronously, just before it sends an answer of status 403
// carrying the code of the *Error the catalog wrote, for every such answer
// after admission that neither Admit nor PersonGuard.Person returned: a
// binding's own *Error, such as a job another caller owns, a hold's, and
// the binder's person_required for a key. An answer the writer replaces
// before it is sent, one a wrapper inside the row discards, and one a
// Keyed run prepared but did not send, are not handed; a replay of a kept
// refusal answers the same request again and is not handed again. The
// gates' and Admit's refusals come before admission and are the request
// log's and the guard's own.
type RefusalAuditor interface {
	// Refused records e, the refusal about to answer r on row. r holds
	// only the request's method, its socket peer's address (RemoteAddr,
	// a proxy's behind one) and the handler's context: its URL is empty,
	// and it has no host, header, TLS state, body, trailer or form, so a
	// credential the request carried in its target, its headers, its
	// connection or its body never reaches the auditor through r's
	// fields. The row's name stands for the target. The context is the
	// handler's, its values included (among them the request id
	// httpserver read from X-Request-Id), and holds the admitted principal
	// (PrincipalOf answers Anonymous() on a Public row), but it reaches
	// neither KeepAnswer nor the row's mark. e is a copy the auditor may
	// edit, its Detail shared and read only. Record e's code, the row and
	// the principal, never e's Message, field paths or Upstream as
	// written: they can hold what the request or another service sent. A
	// panic in Refused is logged by its type and the answer still goes
	// out.
	Refused(r *http.Request, row string, e *Error)
}

// Shape is a principal's kind and the scopes it holds: the unit every
// principal of one view shares.
type Shape struct {
	// Scopes are sorted.
	Scopes    []string
	Principal ShapeKind
}

// ShapeKind is a principal's kind.
type ShapeKind uint8

// The principal kinds.
const (
	ShapeAnonymous ShapeKind = iota + 1
	ShapeSession
	ShapeKey
)

// Principal is who a request runs as: anonymous, a session or a key, built
// only by Anonymous, SessionPrincipal and KeyPrincipal. The zero Principal is none of them,
// and no row admits it.
type Principal struct {
	ext                     any
	credential, hint, owner string
	kind                    ShapeKind
}

// Anonymous is the principal of a request carrying no credential, the only
// one a Public row admits.
func Anonymous() Principal { return Principal{kind: ShapeAnonymous} }

// SessionPrincipal is a session's principal: credential is its stable namespaced
// id, hint its 128-bit base64url account hint, and ext the guard's own
// facts, which httpwire never reads. It panics on an empty credential or a
// malformed hint.
func SessionPrincipal(credential, hint string, ext any) Principal {
	if credential == "" || !isAccountHint(hint) {
		panic("httpwire: SessionPrincipal needs a credential and a 128-bit base64url hint")
	}
	return Principal{kind: ShapeSession, credential: credential, hint: hint, ext: ext}
}

// KeyPrincipal is an API key's principal; it panics on an empty credential.
func KeyPrincipal(credential string, ext any) Principal {
	if credential == "" {
		panic("httpwire: KeyPrincipal needs a credential")
	}
	return Principal{kind: ShapeKey, credential: credential, ext: ext}
}

// Kind is the principal's kind, 0 for the zero Principal.
func (p Principal) Kind() ShapeKind { return p.kind }

// Credential is a session's or a key's credential, "" for anonymous.
func (p Principal) Credential() string { return p.credential }

// Hint is a session's account hint, "" for any other principal.
func (p Principal) Hint() string { return p.hint }

// Owner is the cursor owner WithCursorOwner named for the admitted
// principal on a row that is not Public, else "".
func (p Principal) Owner() string { return p.owner }

// Ext is the guard's own value given to SessionPrincipal or KeyPrincipal.
func (p Principal) Ext() any { return p.ext }

// Admission is Admit's answer, built only by Admitted, Refuse and Unknown.
// The zero Admission admits no principal, so its row answers
// internal_not_run.
type Admission struct {
	ctx       context.Context
	refusal   *Error
	scheme    string
	challenge string
	p         Principal
	unknown   bool
}

// Admitted admits p by the table Scheme named scheme ("" on a Public row);
// the row runs under ctx, nil keeping the request's, except that a Held or
// Stream row given nil answers internal_not_run, logged. A non-nil ctx must
// derive from the request's context, which carries the row's request id
// and answer state. A row runs only on a principal of its class, by a
// scheme its Access names.
func Admitted(ctx context.Context, p Principal, scheme string) Admission {
	return Admission{ctx: ctx, p: p, scheme: scheme}
}

// Refuse answers e for p, with challenge as WWW-Authenticate; e's code must
// be in the guard's Codes for the row, and a 401 needs a challenge. It
// panics on a nil e or accounts_unavailable, which only Unknown answers.
func Refuse(p Principal, e *Error, challenge string) Admission {
	if e == nil || e.Code == CodeAccountsUnavailable {
		panic("httpwire: Refuse needs an *Error other than accounts_unavailable")
	}
	refusal := *e
	return Admission{p: p, refusal: &refusal, challenge: challenge}
}

// Unknown answers accounts_unavailable, with the catalog's Retry-After and
// no Account-Hint: the principal could not be looked up.
func Unknown() Admission {
	return Admission{refusal: &Error{Code: CodeAccountsUnavailable, Message: "the account store is unavailable"}, unknown: true}
}

// PrincipalOf answers the principal the request ctx belongs to runs as:
// the admitted one, its Owner set on a row that is not Public, and
// Anonymous on a Public row of a table with no guard. Outside a request
// the binder serves it is the zero Principal.
func PrincipalOf(ctx context.Context) Principal {
	if s := scopeOf(ctx); s != nil {
		return s.p
	}
	return Principal{}
}
