package httpwire

import (
	"context"
	"errors"
	"log/slog"
	"slices"
)

// RequirePerson answers nil when the request ctx belongs to may take
// action, one its row lists in PersonActions: a session the Guard's
// PersonGuard passes for it. Else it answers the *Error to return:
// person_required, the action its Reason, for any principal but a
// session, or the guard's step-up refusal. An unlisted action, a guard
// answer off the row's union, or a ctx outside a request the binder serves
// is internal_error, logged, and the writer answers a guard's 401 as one,
// since it carries no challenge. A PersonOnly row's actions need no call.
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
	if e := s.person(ctx, action); e != nil {
		return e
	}
	return nil
}

// person decides action for s's principal: nil when it may act, else the
// refusal, internal_error for a guard answer off the row's union.
func (s *scope) person(ctx context.Context, action string) *Error {
	a, ep := s.api, s.ep
	var err error
	byGuard := false
	if s.p.kind != ShapeSession {
		err = &Error{Code: CodePersonRequired, Message: "this action needs a signed-in session"}
	} else if pg, ok := a.o.guard.(PersonGuard); ok {
		err, byGuard = pg.Person(ctx, action), true
	}
	if err == nil {
		return nil
	}
	e, ok := errors.AsType[*Error](err)
	switch {
	case !ok || e == nil || !slices.Contains(ep.Errors, e.Code):
		a.log().ErrorContext(ctx, "httpwire: RequirePerson got a guard answer outside its row's union", "row", ep.Name, "error_type", errType(err))
		return &Error{Code: CodeInternalError}
	case e.Code == CodePersonRequired:
		refusal := *e
		refusal.Reason = action
		e = &refusal
	}
	personRefused(ctx, e, byGuard)
	return e
}
