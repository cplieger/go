package httpwire

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
)

// A Public row reads no account, so admit's answers on it name no
// Account-Hint but the one a SetsCredential handler sets.
func (a *API) admit(ep *Endpoint, next http.Handler) http.Handler {
	g := a.o.guard
	if g == nil {
		return a.anonymous(ep, next)
	}
	codes := slices.Clone(a.o.guardCodes(cloneAccess(ep.Access)))
	public, holds := ep.Access.Class == Public, rowHolds(ep)
	if holds {
		codes = append(codes, CodeHeldLimit)
	}
	reads, heard := guardReads(a.table, ep), guardRow(ep)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		adm := g.Admit(bodiless(r), heard, cloneAccess(ep.Access), holds)
		rowWriter(w).onEnd(adm.ends...)
		if adm.refusal != nil {
			a.refuse(w, r, ep, codes, &adm)
			return
		}
		if !eligible(ep.Access, adm.p, adm.scheme) {
			a.log().ErrorContext(r.Context(), "httpwire.guard.principal_ineligible",
				append([]any{attrDetail, "The guard admitted a principal that the row does not admit, or one by a scheme that the row does not accept, so the request was refused with internal_not_run: let the guard refuse it.", attrRow, ep.Name, "kind", adm.p.kind}, a.schemeAttr(adm.scheme)...)...)
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalNotRun})
			return
		}
		s := &scope{api: a, ep: ep, p: adm.p, scheme: adm.scheme, public: public, guardSent: sentGuardHeaders(r.Header, reads[adm.p.kind])}
		if !public {
			hintOf(r).resolve(adm.p.hint)
			if s.p.owner = a.o.cursorOwner(adm.p); s.p.owner == "" {
				a.log().ErrorContext(r.Context(), "httpwire.cursor.owner_missing", "detail", "The function given to WithCursorOwner answered an empty text for an admitted principal, so the request was refused with internal_not_run: name an owner for each principal.", "row", ep.Name)
				a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalNotRun})
				return
			}
		}
		ctx := r.Context()
		switch {
		case adm.ctx != nil:
			ctx = adm.ctx
		case holds:
			a.log().ErrorContext(ctx, "httpwire.guard.context_missing", "detail", "The guard admitted a call with holds set and gave no context to end it by, so the request was refused with internal_not_run: pass Admitted a context that ends with the credential.", "row", ep.Name)
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalNotRun})
			return
		}
		markOf(r).admit(s)
		ctx = context.WithValue(ctx, scopeKey{}, s)
		if e, refused := s.wholeRow(ctx); e != nil {
			a.table.Catalog.writeError(w, r, e, refused)
			return
		}
		next.ServeHTTP(w, a.strip(r).WithContext(ctx))
	})
}

// wholeRow decides a PersonOnly row's listed actions: the first refusal and
// the code it stands for (person).
func (s *scope) wholeRow(ctx context.Context) (*Error, errcode.Code) {
	if !s.ep.Access.PersonOnly {
		return nil, ""
	}
	for _, action := range s.ep.PersonActions {
		if e, refused := s.person(ctx, action, false); e != nil {
			return e, refused
		}
	}
	return nil, ""
}

// refuse writes adm's refusal: a code outside codes, or a 401 with no
// challenge, gives the writer internal_error; once both checks pass a
// challenge that is not blank goes to WWW-Authenticate. On a row that is not Public
// it names the principal's Account-Hint; Unknown's names none.
func (a *API) refuse(w http.ResponseWriter, r *http.Request, ep *Endpoint, codes []errcode.Code, adm *Admission) {
	e, refused := adm.refusal, adm.refusal.Code
	spec, _ := a.table.Catalog.Lookup(e.Code)
	challenge := strings.TrimSpace(adm.challenge)
	switch {
	case !slices.Contains(codes, e.Code):
		a.log().ErrorContext(r.Context(), "httpwire.guard.code_undeclared", append([]any{attrDetail, "The guard refused with a code that its Codes does not list for the Access of the row, so the refusal was not sent: refuse with a listed code, or for Unknown() list accounts_unavailable there.", attrRow, ep.Name}, a.table.Catalog.codeAttr(e.Code)...)...)
		e = &Error{Code: CodeInternalError}
	case spec.Status == http.StatusUnauthorized && challenge == "":
		// RFC 9110 section 15.5.2: a 401 carries WWW-Authenticate.
		a.log().ErrorContext(r.Context(), "httpwire.guard.challenge_missing", "detail", "The guard refused with a 401 and gave no challenge for WWW-Authenticate, so the refusal was not sent: pass a challenge to Refuse.", "row", ep.Name)
		e = &Error{Code: CodeInternalError}
	case challenge != "":
		put(w.Header(), fieldValue{headerChallenge, challenge})
	}
	if !adm.unknown && ep.Access.Class != Public {
		hintOf(r).resolve(adm.p.hint)
	}
	a.table.Catalog.writeError(w, r, e, refused)
}

// eligible reports whether p is of a's class and, on a row that is not
// Public, admitted by one of a's schemes. A PersonOnly row is a Session row,
// so only a session is eligible there (docs/binder.md "The order on every
// row", step 2, says what Admit owes such a row).
func eligible(a Access, p Principal, scheme string) bool {
	switch {
	case a.Class == Public:
		return p.kind == ShapeAnonymous
	case a.Class == Session && p.kind != ShapeSession,
		a.Class == Key && p.kind != ShapeKey,
		a.Class == Scoped && p.kind != ShapeSession && p.kind != ShapeKey:
		return false
	}
	return slices.Contains(a.Schemes, scheme)
}

// guardRow is the row Admit hears for a request to ep. A socket's check is
// asked under the socket's name, so that no guard can tell the two apart.
func guardRow(ep *Endpoint) string {
	if checksSocket(ep) {
		return ep.Checks
	}
	return ep.Name
}

// rowHolds reports whether ep holds its connection past an ordinary answer.
func rowHolds(ep *Endpoint) bool {
	return ep.Held || ep.Kind == Stream || ep.Kind == Socket || checksSocket(ep)
}

// schemeAttr names scheme in a log line when the table declares it, else
// only its length: a name no table scheme holds may come from the request.
func (a *API) schemeAttr(scheme string) []any {
	if slices.ContainsFunc(a.table.Schemes, func(s Scheme) bool { return s.Name == scheme }) {
		return []any{"scheme", scheme}
	}
	return []any{"scheme_bytes", len(scheme)}
}

// bodiless is the copy of r Admit and the hold see: its body and trailer
// are cleared, and its header, URL and form maps are its own, so their
// edits reach no other request. Its context, its TLS state, a Response an
// adapter set and the files of a multipart form a middleware parsed are
// shared, and a caller treats them as read only.
func bodiless(r *http.Request) *http.Request {
	c := r.Clone(r.Context())
	c.Body, c.GetBody, c.ContentLength, c.Trailer = http.NoBody, nil, 0, nil
	return c
}

func (a *API) anonymous(ep *Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := &scope{api: a, ep: ep, p: Anonymous(), public: true}
		markOf(r).admit(s)
		r = r.WithContext(context.WithValue(r.Context(), scopeKey{}, s))
		next.ServeHTTP(w, a.strip(r))
	})
}
