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
func RequirePerson(ctx context.Context, action string) error {
	s := scopeOf(ctx)
	if s == nil {
		logErrorContext(ctx, "httpwire: RequirePerson called with a context that holds no row's scope", "action_bytes", len(action))
		return &Error{Code: CodeInternalError}
	}
	if e, _ := s.person(ctx, action); e != nil {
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

func (s *scope) person(ctx context.Context, action string) (*Error, errcode.Code) {
	e, refused, byGuard := s.decide(ctx, action)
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
func (s *scope) decide(ctx context.Context, action string) (e *Error, refused errcode.Code, byGuard bool) {
	a, ep := s.api, s.ep
	if !slices.Contains(ep.PersonActions, action) {
		// An unlisted action may come from the request, so only its length
		// is logged.
		a.log().ErrorContext(ctx, "httpwire: RequirePerson called with an action its row does not list in PersonActions", "row", ep.Name, "action_bytes", len(action))
		return &Error{Code: CodeInternalError}, CodeInternalError, false
	}
	var err error
	if s.p.kind != ShapeSession {
		err = &Error{Code: CodePersonRequired, Message: "this action needs a signed-in session"}
	} else if pg, ok := a.o.guard.(PersonGuard); ok {
		err, byGuard = pg.Person(ctx, action), true
	}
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
		a.log().ErrorContext(ctx, "httpwire: the guard's PersonGuard answered an error with no non-nil first *Error", "row", ep.Name, "error_type", errType(err))
		return &Error{Code: CodeInternalError}, CodeInternalError, false
	case !slices.Contains(ep.Errors, e.Code):
		a.log().ErrorContext(ctx, "httpwire: the guard's PersonGuard answered a code outside its row's union", append([]any{attrRow, ep.Name}, a.table.Catalog.codeAttr(e.Code)...)...)
		return &Error{Code: CodeInternalError}, e.Code, false
	case e.Code != CodeInternalError && binderOnly(e.Code):
		a.log().ErrorContext(ctx, "httpwire: the guard's PersonGuard answered a code only the binder answers", attrRow, ep.Name, attrCode, e.Code)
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
