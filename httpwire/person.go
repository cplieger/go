package httpwire

import (
	"context"
	"errors"
	"slices"

	"github.com/cplieger/go/core/errcode"
)

// RequirePerson answers nil when the request ctx belongs to may take
// action, one its row lists in PersonActions, else the *Error it issued, to
// return or write as is (docs/binder.md "Person-only actions" and "Answers
// and errors"). A mixed row's handler calls it before the effect it guards;
// a PersonOnly row's actions need none. It reads the row's scope and mark
// from ctx: without the scope, as in Admit, it answers internal_error,
// logged; without the mark, as in the RefusalAuditor's, nothing is issued.
// It refuses every API key: see [RequirePersonOrKey].
func RequirePerson(ctx context.Context, action string) error {
	return require(ctx, action, false)
}

// RequirePersonOrKey is [RequirePerson] for an action that somebody can give an
// API key the right for, such as sending a stored password to a new address.
// It asks the guard's [KeyActionGuard] about a key, and a guard that is none
// refuses each of them.
func RequirePersonOrKey(ctx context.Context, action string) error {
	return require(ctx, action, true)
}

func require(ctx context.Context, action string, orKey bool) error {
	s := scopeOf(ctx)
	if s == nil {
		logErrorContext(ctx, "httpwire.person.scope_missing", "detail", "RequirePerson was called with a context that belongs to no row, so it answered internal_error: call it in the handler of a row that the guard admits, with the context the handler got.", "action_bytes", len(action))
		return &Error{Code: CodeInternalError}
	}
	if e, _ := s.person(ctx, action, orKey); e != nil {
		return e
	}
	return nil
}

// AtFields is err with a field at each of paths that has the refusal's own code, so a page
// shows it where it belongs: a save that shortens a history is refused at the field with the
// days. A refusal [RequirePerson] issued stays one. An error that is no *Error comes back as
// it is, and so does internal_error.
func AtFields(ctx context.Context, err error, paths ...string) error {
	e, ok := errors.AsType[*Error](err)
	if !ok || e == nil || len(paths) == 0 {
		return err
	}
	m := markIn(ctx)
	answer, issued, decided := m.resolve(e)
	if answer.Code == CodeInternalError {
		return err
	}
	at := errorCopy(answer)
	for _, p := range paths {
		at.Fields = append(at.Fields, errcode.Field{Path: p, Code: at.Code})
	}
	if issued {
		m.issue(at, decided)
	}
	return at
}

func (s *scope) person(ctx context.Context, action string, orKey bool) (*Error, errcode.Code) {
	e, refused, byGuard := s.decide(ctx, action, orKey)
	if e != nil {
		markIn(ctx).issue(e, byGuard)
	}
	return e, refused
}

// decide is person's answer and whether the guard's PersonGuard gave it:
// internal_error for an action the row does not list, a guard error with
// no non-nil first *Error, or a guard refusal off the row's union or only
// the binder's other than internal_error, standing for that refusal's
// code. A guard answer the binder issued keeps its issued code, reason and
// provenance, in a fresh copy that shares Detail.
func (s *scope) decide(ctx context.Context, action string, orKey bool) (e *Error, refused errcode.Code, byGuard bool) {
	a, ep := s.api, s.ep
	if !slices.Contains(ep.PersonActions, action) {
		// An unlisted action may come from the request, so only its length
		// is logged.
		a.log().ErrorContext(ctx, "httpwire.person.action_undeclared", "detail", "RequirePerson was called with an action that the row does not list, so it answered internal_error: pass one of the PersonActions of the row.", "row", ep.Name, "action_bytes", len(action))
		return &Error{Code: CodeInternalError}, CodeInternalError, false
	}
	byGuard, err := s.askGuard(ctx, action, orKey)
	if err == nil {
		return nil, "", false
	}
	e, ok := errors.AsType[*Error](err)
	if answer, issued, decided := markIn(ctx).resolve(e); issued {
		// A fresh copy, which person issues again: the caller may edit it,
		// and the saved answer keeps its provenance.
		return errorCopy(answer), answer.Code, decided
	}
	switch {
	case !ok || e == nil:
		a.log().ErrorContext(ctx, "httpwire.person.error_unmatched", "detail", "The PersonGuard of the guard answered an error that holds no refusal, or a nil one, so its answer was not used: answer a non-nil *httpwire.Error, or nil where the person may go on.", "row", ep.Name, "error_type", errType(err))
		return &Error{Code: CodeInternalError}, CodeInternalError, false
	case !slices.Contains(ep.Errors, e.Code):
		a.log().ErrorContext(ctx, "httpwire.person.code_undeclared", append([]any{attrDetail, "The PersonGuard of the guard refused with a code that the row does not list, so the refusal was not sent: refuse with person_required, or with a code of your own that Codes of the guard lists and that is no 401.", attrRow, ep.Name}, a.table.Catalog.codeAttr(e.Code)...)...)
		return &Error{Code: CodeInternalError}, e.Code, false
	case e.Code != CodeInternalError && binderOnly(e.Code):
		a.log().ErrorContext(ctx, "httpwire.person.code_reserved", "detail", "The PersonGuard of the guard refused with a code that only httpwire itself answers, so the refusal was not sent: refuse with person_required, or with a code of your own that Codes of the guard lists and that is no 401.", attrRow, ep.Name, attrCode, e.Code)
		return &Error{Code: CodeInternalError}, e.Code, false
	}
	// A guard may reuse its *Error: copy it before setting Reason or
	// issuing it.
	e = errorCopy(e)
	if e.Code == CodePersonRequired {
		e.Reason = action
	}
	return e, e.Code, byGuard
}

// askGuard is what the guard says of the caller, and person_required for one
// it is not asked about.
func (s *scope) askGuard(ctx context.Context, action string, orKey bool) (byGuard bool, err error) {
	says := "this action needs a signed-in session"
	switch g := s.api.o.guard; s.p.kind {
	case ShapeSession:
		if pg, ok := g.(PersonGuard); ok {
			return true, pg.Person(ctx, action)
		}
		return false, nil
	case ShapeKey:
		if kg, ok := g.(KeyActionGuard); ok && orKey {
			if kg.KeyMay(ctx, action) {
				return false, nil
			}
			says = "this action needs a signed-in session, or an API key with the right for it"
		}
	}
	return false, &Error{Code: CodePersonRequired, Message: says}
}
