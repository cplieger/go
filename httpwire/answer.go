package httpwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/httpserver/v3"
)

// writeAnswer writes a JSON row's success to the request d decodes. The
// body is encoded before the status is sent, so a body that cannot encode
// still answers internal_error.
func (a *API) writeAnswer(w http.ResponseWriter, r *http.Request, ep *Endpoint, d *decoded, rep reply) {
	code, body := rep.code, rep.body
	if code == 0 {
		code = primaryStatus(ep)
	}
	declared, hasBody := declaredStatus(ep, code)
	if !declared {
		a.log().ErrorContext(r.Context(), "httpwire: a handler answered a status its row does not declare", "row", ep.Name, "status", code)
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
		return
	}
	if p := rep.headerProblem(); p != "" {
		a.log().ErrorContext(r.Context(), "httpwire: a handler answered a header that breaks its rule", "row", ep.Name, "problem", p)
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
		return
	}
	if !hasBody {
		rep.setHeaders(w.Header())
		w.WriteHeader(code)
		return
	}
	if ep.List {
		var problem string
		if body, problem = checkedPage(body, d.limit); problem != "" {
			a.log().ErrorContext(r.Context(), "httpwire: a List row answered an inconsistent page", "row", ep.Name, "problem", problem)
			a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
			return
		}
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		a.log().ErrorContext(r.Context(), "httpwire: a handler's answer does not encode as JSON", "row", ep.Name, "code", codeInternal, "error_type", errType(err))
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
		return
	}
	httpserver.JSONHeaders(w)
	rep.setHeaders(w.Header())
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// headerProblem says which of rep's Location and ETag breaks Status's
// rule, or "".
func (rep reply) headerProblem() string {
	switch {
	case rep.location != "" && !isOriginPath(rep.location):
		return "a Location that is not a path on this origin"
	case rep.etag != "" && !isEntityTag(rep.etag):
		return "an ETag that is not an entity-tag"
	}
	return ""
}

func (rep reply) setHeaders(h http.Header) {
	if rep.location != "" {
		h.Set("Location", rep.location)
	}
	if rep.etag != "" {
		h.Set("ETag", rep.etag)
	}
}

// isOriginPath reports whether loc stays on this origin as a browser
// resolves it: the URL parser drops tab, CR and LF, then reads "//" and
// "/\" as another host (WHATWG URL, "basic URL parser"). A CR or LF is
// refused rather than dropped, since net/http rewrites it on HTTP/1.1 and
// omits the header on HTTP/2.
func isOriginPath(loc string) bool {
	for i := range len(loc) {
		if c := loc[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return false
		}
	}
	loc = strings.ReplaceAll(loc, "\t", "")
	return strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") && !strings.HasPrefix(loc, `/\`)
}

// declaredStatus reports whether ep declares code and whether that status
// carries a body.
func declaredStatus(ep *Endpoint, code int) (declared, body bool) {
	if code == primaryStatus(ep) {
		return true, ep.Response != nil
	}
	for _, s := range ep.Successes {
		if s.Status == code {
			return true, s.Response != nil
		}
	}
	return false, false
}

func (a *API) writeError(w http.ResponseWriter, r *http.Request, ep *Endpoint, err error) {
	a.table.Catalog.WriteError(w, r, a.mapError(r, ep, err))
}

// mapError answers a handler's error: its *Error when the row's union holds
// the code, else the first owner sentinel it wraps, with the sentinel's own
// text, since the wrapped text may name paths. Anything else is a bug,
// answered internal_error.
func (a *API) mapError(r *http.Request, ep *Endpoint, err error) *Error {
	ctx := r.Context()
	e, isErr := errors.AsType[*Error](err)
	if isErr && e != nil && slices.Contains(ep.Errors, e.Code) {
		return e
	}
	if owned := a.ownerError(ctx, ep, err); owned != nil {
		return owned
	}
	level := slog.LevelError
	if ctx.Err() != nil {
		level = slog.LevelDebug
	}
	switch {
	case isErr && e == nil:
		a.log().Log(ctx, level, "httpwire: a handler returned a nil *Error as its error", "row", ep.Name)
	case isErr:
		a.log().Log(ctx, level, "httpwire: a handler answered a code outside its row's union", append([]any{attrRow, ep.Name}, a.table.Catalog.codeAttr(e.Code)...)...)
	default:
		a.log().Log(ctx, level, "httpwire: a handler's error matches no code of its row", "row", ep.Name, "code", codeInternal, "error_type", errType(err))
	}
	return &Error{Code: codeInternal}
}

// ownerError answers the code of the first owner sentinel err wraps, or
// nil.
func (a *API) ownerError(ctx context.Context, ep *Endpoint, err error) *Error {
	for _, o := range ep.Owners {
		for _, oc := range o.Codes {
			if errors.Is(err, oc.Err) {
				if spec, _ := a.table.Catalog.Lookup(oc.Code); spec.Status >= http.StatusInternalServerError {
					a.log().WarnContext(ctx, "httpwire: a handler answered a server-side owner code", "row", ep.Name, "code", oc.Code)
				}
				return &Error{Code: oc.Code, Message: oc.Err.Error()}
			}
		}
	}
	return nil
}
