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
// session, or the guard's step-up refusal. A JSON handler that returns an
// error whose first *Error (errors.AsType) is that refusal, or a Raw one
// that passes that very pointer to Catalog.WriteError, answers the copy the
// binder took now (docs/binder.md). An unlisted action, a guard answer off
// the row's union or one only the binder answers other than internal_error,
// or a ctx outside a request the binder serves is internal_error, logged,
// and the writer answers a guard's 401 as one. A PersonOnly row's actions
// need no call.
func RequirePerson(ctx context.Context, action string) error {
	s := scopeOf(ctx)
	if s == nil {
		slog.Default().ErrorContext(ctx, "httpwire: RequirePerson called outside a request the binder serves", "action_bytes", len(action))
		return &Error{Code: CodeInternalError}
	}
	a, ep := s.api, s.ep
	if !slices.Contains(ep.PersonActions, action) {
		// An unlisted action may come from the request, so only its length
		// is logged.
		a.log().ErrorContext(ctx, "httpwire: RequirePerson called with an action its row does not list in PersonActions", "row", ep.Name, "action_bytes", len(action))
		return &Error{Code: CodeInternalError}
	}
	if e, _ := s.person(ctx, action); e != nil {
		return e
	}
	return nil
}

// person decides action for s's principal: nil when it may act, else the
// refusal and the code it stands for: internal_error for a guard answer
// off the row's union or only the binder's, standing for that answer's code.
func (s *scope) person(ctx context.Context, action string) (*Error, errcode.Code) {
	a, ep := s.api, s.ep
	var err error
	byGuard := false
	if s.p.kind != ShapeSession {
		err = &Error{Code: CodePersonRequired, Message: "this action needs a signed-in session"}
	} else if pg, ok := a.o.guard.(PersonGuard); ok {
		err, byGuard = pg.Person(ctx, action), true
	}
	if err == nil {
		return nil, ""
	}
	e, ok := errors.AsType[*Error](err)
	switch {
	case !ok || e == nil:
		a.log().ErrorContext(ctx, "httpwire: the guard's PersonGuard answered an error that is no *Error", "row", ep.Name, "error_type", errType(err))
		return &Error{Code: CodeInternalError}, CodeInternalError
	case !slices.Contains(ep.Errors, e.Code):
		a.log().ErrorContext(ctx, "httpwire: the guard's PersonGuard answered a code outside its row's union", append([]any{attrRow, ep.Name}, a.table.Catalog.codeAttr(e.Code)...)...)
		return &Error{Code: CodeInternalError}, e.Code
	case e.Code != CodeInternalError && binderOnly(e.Code):
		a.log().ErrorContext(ctx, "httpwire: the guard's PersonGuard answered a code only the binder answers", attrRow, ep.Name, attrCode, e.Code)
		return &Error{Code: CodeInternalError}, e.Code
	}
	// A guard may reuse its *Error: copy it before setting Reason or
	// issuing it.
	e = errorCopy(e)
	if e.Code == CodePersonRequired {
		e.Reason = action
	}
	markIn(ctx).issue(e, byGuard)
	return e, e.Code
}
