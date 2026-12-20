package httpwire

import (
	"bytes"
	"cmp"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
)

// writeAnswer writes a JSON row's success to the request d decodes. The
// body is encoded before the status is sent, so a body that cannot encode
// still answers internal_error.
func (a *API) writeAnswer(w http.ResponseWriter, r *http.Request, ep *Endpoint, d *decoded, rep reply) {
	code, body := rep.code, rep.body
	if code == 0 {
		code = ep.Status
	}
	declared, hasBody := declaredStatus(ep, code)
	if !declared {
		a.log().ErrorContext(r.Context(), "httpwire: a handler answered a status its row does not declare", "row", ep.Name, "status", code)
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	if verbOf(ep.Name) == verbCreate && rep.location == "" {
		a.log().ErrorContext(r.Context(), "httpwire: a create row answered no Location", "row", ep.Name)
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	if p := rep.headerProblem(); p != "" {
		a.log().ErrorContext(r.Context(), "httpwire: a handler answered a header that breaks its rule", "row", ep.Name, "problem", p)
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	if !hasBody {
		put(w.Header(), fieldValue{headerContentType, ""}, fieldValue{headerLocation, rep.location}, fieldValue{headerETag, rep.etag})
		w.WriteHeader(code)
		return
	}
	if ep.List {
		var problem string
		if body, problem = checkedPage(body, d.limit); problem != "" {
			a.log().ErrorContext(r.Context(), "httpwire: a List row answered an inconsistent page", "row", ep.Name, "problem", problem)
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
			return
		}
	}
	buf, err := encodeAnswer(body)
	if err != nil {
		a.log().ErrorContext(r.Context(), "httpwire: a handler's answer does not encode as JSON", "row", ep.Name, "code", CodeInternalError, "error_type", errType(err))
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	buf.WriteByte('\n')
	put(w.Header(), fieldValue{headerContentType, mediaJSON}, fieldValue{headerContentTypeOptions, nosniff},
		fieldValue{headerLocation, rep.location}, fieldValue{headerETag, rep.etag})
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// encodeAnswer encodes a JSON row's answer body as encoding/json does, each
// set sorted (answerOptions).
func encodeAnswer(body any) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	err := jsonv2.MarshalWrite(&buf, body, answerOptions)
	return &buf, err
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
	if code == ep.Status {
		return true, ep.Response != nil
	}
	for _, s := range ep.Successes {
		if s.Status == code {
			return true, s.Response != nil
		}
	}
	return false, false
}

// writeError answers a handler's error. When the first *Error it holds, as
// errors.As finds it, is the very one a List request's OpenCursor refused
// with (cursor), the row answers the binder's own copy of that refusal; any
// other error goes through mapError. errors.Is is not used, since an Is
// method could claim the refusal for an error the handler made.
func (a *API) writeError(w http.ResponseWriter, r *http.Request, ep *Endpoint, err error, cursor cursorEnd) {
	e, isErr := errors.AsType[*Error](err)
	if isErr && e != nil && e == cursor.refused {
		markFor(w, r).cursorRefused(cursor.answer)
		a.table.Catalog.WriteError(w, r, cursor.answer)
		return
	}
	a.table.Catalog.WriteError(w, r, a.mapError(r, ep, err, e, isErr))
}

// mapError answers a handler's error err, whose first *Error is e (isErr
// when it holds one): e when the row's union holds its code, else
// ownerError's answer for err. Anything else is a bug, answered
// internal_error.
func (a *API) mapError(r *http.Request, ep *Endpoint, err error, e *Error, isErr bool) *Error {
	ctx := r.Context()
	if isErr && e != nil && slices.Contains(ep.Errors, e.Code) {
		return e
	}
	owned, tableCode := a.ownerError(ctx, ep, err)
	if owned != nil {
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
		args := []any{attrRow, ep.Name, attrCode, CodeInternalError, "error_type", errType(err)}
		if tableCode != "" {
			args = append(args, "table_code", tableCode)
		}
		a.log().Log(ctx, level, "httpwire: a handler's error matches no code of its row", args...)
	}
	return &Error{Code: CodeInternalError}
}

// ownerError answers the first entry err matches of ep's owners, then of
// the table's, a table-level one only for a code in ep's union; else nil,
// with the code of a table-level entry it matched outside the union.
func (a *API) ownerError(ctx context.Context, ep *Endpoint, err error) (*Error, errcode.Code) {
	var outside errcode.Code
	for _, set := range []struct {
		owners []*Owner
		table  bool
	}{{ep.Owners, false}, {a.table.Owners, true}} {
		for _, o := range set.owners {
			for _, oc := range o.Codes {
				matched := oc.match(err)
				switch {
				case matched == nil:
				case set.table && !slices.Contains(ep.Errors, oc.Code):
					outside = cmp.Or(outside, oc.Code)
				default:
					return a.ownerAnswer(ctx, ep, o, oc, matched), ""
				}
			}
		}
	}
	return nil, outside
}

// match answers the error oc's answer is built from, nil when err does not
// match: err itself for an Err entry, so an Answer reads a wrapping type's
// facts with errors.As, and the value errors.As finds for a Type entry.
func (oc OwnerCode) match(err error) error {
	if oc.Type == nil {
		if errors.Is(err, oc.Err) {
			return err
		}
		return nil
	}
	target := reflect.New(oc.Type)
	if !errors.As(err, target.Interface()) {
		return nil
	}
	matched, _ := reflect.TypeAssert[error](target.Elem()) // Derive holds Type to an error type
	return matched
}

// ownerAnswer is oc's answer to matched. With no Answer, an Err entry
// answers with the sentinel's own text, since the wrapped text may name
// paths, and a Type entry with none, since its text may too, but with the
// fields of an errcode.FieldErrors matched holds.
func (a *API) ownerAnswer(ctx context.Context, ep *Endpoint, o *Owner, oc OwnerCode, matched error) *Error {
	var e *Error
	switch {
	case oc.Answer != nil:
		e = oc.Answer(matched, time.Now())
	case oc.Type != nil:
		e = &Error{Code: oc.Code}
		if fields, ok := errors.AsType[errcode.FieldErrors](matched); ok {
			e.Fields = fields
		}
	default:
		e = &Error{Code: oc.Code, Message: oc.Err.Error()}
	}
	switch {
	case e == nil:
		a.log().ErrorContext(ctx, "httpwire: an owner's Answer returned nil, answered internal_error", attrRow, ep.Name, "owner", o.Name, attrCode, oc.Code)
		return &Error{Code: CodeInternalError}
	case e.Code != oc.Code:
		returned := []any{"returned_bytes", len(e.Code)}
		if _, ok := a.table.Catalog.Lookup(e.Code); ok {
			returned = []any{"returned", e.Code}
		}
		a.log().ErrorContext(ctx, "httpwire: an owner's Answer returned another code, answered internal_error", append([]any{attrRow, ep.Name, "owner", o.Name, attrCode, oc.Code}, returned...)...)
		return &Error{Code: CodeInternalError}
	}
	if spec, _ := a.table.Catalog.Lookup(oc.Code); spec.Status >= http.StatusInternalServerError {
		a.log().WarnContext(ctx, "httpwire: a handler answered a server-side owner code", "row", ep.Name, "code", oc.Code)
	}
	return e
}
