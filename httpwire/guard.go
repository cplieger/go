package httpwire

import (
	"context"
	"net/http"
	"slices"

	"github.com/cplieger/go/core/errcode"
)

// Guard decides who reaches each row, from the row's Access. It answers a
// value; the binder writes every answer.
type Guard interface {
	// Admit decides one request on one row, before any decoding. r is a
	// bodiless copy and a a copy of the row's Access; holds is true on a
	// Held, Stream or Socket row, which run only under a non-nil admission
	// context that ends with the credential. There Admit may also refuse with
	// held_limit, which Codes does not name. A Socket's check asks under the
	// Socket's own name, and counts as held while it runs. A row that names a
	// Scope, of whatever Class, admits only who holds one of [Access.Scopes]:
	// that is Admit's to refuse.
	Admit(r *http.Request, row string, a Access, holds bool) Admission
	// Codes are the refusal codes Admit may answer for a row with this
	// Access; on a row listing PersonActions it is also asked for a Session
	// Access of each RecentAuth form, which PersonGuard.Person may ask.
	// Each code must be PreLookup in the catalog, and neither
	// internal_error nor one of httpwire's own but person_required and
	// accounts_unavailable. Derive also asks it for an event's Readers, which
	// name no Schemes, and drops the answer: a guard that knows the app's
	// scopes panics on one that is none of them.
	Codes(a Access) []errcode.Code
}

// ShapeGuard is the optional part of a Guard that projects a principal to
// its shape, for httpwiretest's checks.
type ShapeGuard interface {
	// Shape is the shape of a principal Admit admitted.
	Shape(p Principal) Shape
}

// HoldGuard is a Guard whose Admit counts what is held, by session or key, and
// refuses with held_limit past its cap. A Held, Stream or Socket row then needs
// no WithHold, which stays for a cap over all callers and for a Public row,
// whose caller no guard knows.
type HoldGuard interface {
	Guard
	CountsHolds()
}

// counts reports whether g counts the holds of ep, which a Public row's caller
// is not among.
func counts(g Guard, ep *Endpoint) bool {
	_, ok := g.(HoldGuard)
	return ok && ep.Access.Class != Public
}

func heldKind(ep *Endpoint) string {
	if ep.Held {
		return "Held"
	}
	return kindNames[ep.Kind]
}

// PersonGuard is the optional part of a Guard that decides an action a row
// lists in PersonActions for a session. New requires it when any row
// lists an action; the binder asks it before a PersonOnly row's handler.
type PersonGuard interface {
	// Person answers nil when the session in ctx may take action now, else
	// the refusal, such as a step-up refusal from Codes; docs/binder.md
	// "Person-only actions" says which answers the binder takes.
	Person(ctx context.Context, action string) error
}

// KeyActionGuard is the optional part of a PersonGuard that lets an API key take
// an action a row lists in PersonActions, such as a key that somebody has given
// the right for it. [RequirePersonOrKey] asks it. Without it every key is refused
// with person_required, as each is on a PersonOnly row in any case.
type KeyActionGuard interface {
	PersonGuard
	// KeyMay reports whether the key in ctx may take action now. A key that may
	// not gets person_required.
	KeyMay(ctx context.Context, action string) bool
}

// RefusalAuditor is the optional part of a Guard that records a 403 the
// guard did not decide itself, the app's own answer about the caller. The
// binder calls Refused once, synchronously, just before it sends each such
// answer after admission that neither Admit nor PersonGuard.Person
// returned: a binding's own, a hold's, and the binder's person_required
// for a key. One a handler wrote as a bare status, not through the catalog,
// comes with an Error that has no code. A 401 is Admit's alone, and another service's refusal is
// answered with a code that is neither 401 nor 403. docs/binder.md
// "Refusals the guard did not decide" holds which answers are handed.
type RefusalAuditor interface {
	// Refused records e, the refusal about to answer r on row: its code,
	// the row and the principal alone, since e is the producer's data as
	// given. r holds only the request's method, its socket peer's address
	// and the handler's context, which holds the admitted principal, so no
	// credential the request carried reaches the auditor through r's
	// fields. e is a copy, its Detail shared and read only. A panic in
	// Refused is logged by its type and the answer still goes out.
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
// only by Anonymous, SessionPrincipal and KeyPrincipal. The zero Principal is
// none of them, and no row admits it.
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

// KeyPrincipal is an API key's principal: credential is its stable id, which no
// other key the guard admits has, so an app with keys of two issuers names the
// issuer in it. It panics on an empty credential.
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
	ends      []func()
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

// OnEnd is a with f to run once when the call it decides has ended, whatever
// ended it: a refusal after it and a panic too. The row's handler has returned
// then, a Keyed row's answer is settled, and neither has an answer of a known
// length gone out whole nor a Socket's connection closed, so a caller that asks
// again at once finds free what f frees. A panic in f is logged, and the answer
// stands. A guard around another adds its f to the other's: all run, the last
// first.
func (a Admission) OnEnd(f func()) Admission {
	a.ends = append(slices.Clip(a.ends), f)
	return a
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

// Unknown refuses with accounts_unavailable, with the catalog's Retry-After
// and no Account-Hint: the principal could not be looked up. As for any
// refusal, Guard.Codes must list the code for the row's Access.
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

// Detached answers a ctx for work that a call begins and that goes on after its answer,
// such as a job. It has the values of ctx, [PrincipalOf] among them, and does not end with
// the request. The call's row says nothing about the work: [FindingsOf] takes the fields of
// the value it is given and every code, as outside of a request, and [Attempt] is "".
func Detached(ctx context.Context) context.Context {
	s := scopeOf(ctx)
	ctx = context.WithoutCancel(ctx)
	if s == nil {
		return ctx
	}
	after := *s
	after.detached, after.sent, after.guardSent, after.faults = true, nil, nil, nil
	return context.WithValue(ctx, scopeKey{}, &after)
}
