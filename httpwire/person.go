package httpwire

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/cplieger/go/errcode"
)

// RequirePerson answers nil when the request ctx belongs to may take
// action, one its row lists in PersonActions: a session the Guard's
// PersonGuard passes for it. Else it answers the *Error to return:
// person_required, the action its Reason, for any principal but a
// session, or the guard's step-up refusal. An unlisted action, a guard
// error with no non-nil first *Error, and a guard refusal off the row's
// union or with a code only the binder answers other than internal_error
// are an internal_error refusal, logged. A handler calls it before the
// effect it guards, with its request's ctx or one derived from it, and the
// binder issues the refusal: a JSON handler that returns an error whose
// first *Error (errors.AsType) is that refusal, or a Raw one that passes
// that very pointer to Catalog.WriteError, has the row write the copy the
// binder took now in its place (docs/binder.md "Answers and errors"); its
// Detail is the guard's own value, so read it, never change it. A ctx
// outside a request the binder serves answers an internal_error refusal,
// logged, and a ctx that reaches no row's mark, as the RefusalAuditor's
// does not, answers its refusal as it decides it: neither is issued. A
// PersonOnly row's actions need no call.
func RequirePerson(ctx context.Context, action string) error {
	s := scopeOf(ctx)
	if s == nil {
		slog.Default().ErrorContext(ctx, "httpwire: RequirePerson called outside a request the binder serves", "action_bytes", len(action))
		return &Error{Code: CodeInternalError}
	}
	if e, _ := s.person(ctx, action); e != nil {
		return e
	}
	return nil
}

// person decides action for s's principal and issues its refusal: nil when
// it may act, else the refusal and the code it stands for.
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
// code. A guard answer the binder issued is judged as issued (resolve).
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
		// A Person that returns a refusal the binder issued, such as one
		// RequirePerson answered for another action, answers it as issued:
		// a copy of the binder's, which person issues again for its caller.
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
