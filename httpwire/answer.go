package httpwire

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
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
		a.log().ErrorContext(r.Context(), "httpwire.answer.status_undeclared", "detail", "The handler answered a status that the row does not declare, so the answer became internal_error: answer the Status of the row or one of its Successes.", "row", ep.Name, "status", code)
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	if verbOf(ep.Name) == verbCreate && rep.location == "" {
		a.log().ErrorContext(r.Context(), "httpwire.answer.location_missing", "detail", "The handler of a create row named no Location for the new thing, so the answer became internal_error, although the thing may exist now.", "row", ep.Name)
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	if p := rep.headerProblem(); p != "" {
		a.log().ErrorContext(r.Context(), "httpwire.answer.header_invalid", "detail", "The handler answered a Location or an ETag that breaks the rule the problem names, so the answer became internal_error.", "row", ep.Name, "problem", p)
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
			a.log().ErrorContext(r.Context(), "httpwire.page.inconsistent", "detail", "The handler of a List row answered a page that breaks the rule the problem names, so the answer became internal_error.", "row", ep.Name, "problem", problem)
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
			return
		}
	}
	if t := forgotten(reflect.ValueOf(body)); t != nil {
		a.log().ErrorContext(r.Context(), "httpwire.answer.offers_unfilled", "detail", "The answer has offers that nobody filled: call OffersOf before you return it.", "row", ep.Name, "type", t.String())
	}
	buf, err := encodeAnswer(body)
	if err != nil {
		a.log().ErrorContext(r.Context(), "httpwire.answer.encode_failed", "detail", "The answer of the handler cannot be written as JSON, so it became internal_error.", "row", ep.Name, "code", CodeInternalError, "error_type", errType(err))
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		return
	}
	buf.WriteByte('\n')
	put(w.Header(), fieldValue{headerContentType, mediaJSON}, fieldValue{headerContentTypeOptions, nosniff},
		fieldValue{headerLocation, rep.location}, fieldValue{headerETag, rep.etag})
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

func encodeAnswer(body any) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	err := jsonv2.MarshalWrite(&buf, body, answerOptions)
	return &buf, err
}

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

// writeError answers a handler's error: the binder's answer when its first
// *Error is a refusal the binder issued (resolve), else mapError's. One
// lookup serves both, since an As method may answer differently each call.
func (a *API) writeError(w http.ResponseWriter, r *http.Request, ep *Endpoint, err error) {
	m := markFor(w, r)
	e, isErr := errors.AsType[*Error](err)
	if answer, issued, _ := m.resolve(e); issued {
		a.table.Catalog.WriteError(w, r, answer)
		return
	}
	a.table.Catalog.WriteError(w, r, a.mapError(r, m, ep, err, e, isErr))
}

func (a *API) mapError(r *http.Request, m *handlerMark, ep *Endpoint, err error, e *Error, isErr bool) *Error {
	ctx := r.Context()
	if isErr && e != nil && slices.Contains(ep.Errors, e.Code) {
		return e
	}
	owned, tableCode := a.ownerError(ctx, m, ep, err)
	if owned != nil {
		return owned
	}
	level := slog.LevelError
	if ctx.Err() != nil {
		level = slog.LevelDebug
	}
	switch {
	case isErr && e == nil:
		a.log().Log(ctx, level, "httpwire.handler.error_nil", "detail", "The handler returned a nil *httpwire.Error as its error, so the answer became internal_error: return a plain nil for a success.", "row", ep.Name)
	case isErr:
		a.log().Log(ctx, level, "httpwire.handler.code_undeclared", append([]any{attrDetail, "The handler refused with a code that the row does not list, so the answer became internal_error: refuse with a code of your own that the Codes of the row list.", attrRow, ep.Name}, a.table.Catalog.codeAttr(e.Code)...)...)
	default:
		args := []any{attrDetail, "The error of the handler matches no code of the row, so the answer became internal_error: name the error in an Owner of the row, or refuse with a code of your own that the Codes of the row list.", attrRow, ep.Name, attrCode, CodeInternalError, "error_type", errType(err)}
		if tableCode != "" {
			args = append(args, "table_code", tableCode)
		}
		a.log().Log(ctx, level, "httpwire.handler.error_unmatched", args...)
	}
	return &Error{Code: CodeInternalError}
}

// ownerError answers the first entry err matches of ep's owners, then of
// the table's, a table-level one only for a code in ep's union; else nil,
// with the code of a table-level entry it matched outside the union, the one
// of a failure of the server before any other.
func (a *API) ownerError(ctx context.Context, m *handlerMark, ep *Endpoint, err error) (*Error, errcode.Code) {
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
					outside = a.table.Catalog.graver(outside, oc.Code)
				default:
					return a.ownerAnswer(ctx, m, ep, o, oc, matched), ""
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

// sentence is the text of a sentinel without the name of its package in front, "notes: ",
// which says nothing to a caller.
func sentence(text string) string {
	name, rest, _ := strings.Cut(text, ": ")
	if rest == "" || strings.ContainsFunc(name, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
		return text
	}
	return rest
}

// ownerAnswer resolves an Answer's result first, so a refusal the binder
// issued is judged as issued; a nil one, or one with another code than
// oc's, gives the writer internal_error. With no Answer, an Err entry
// answers with the sentence of its sentinel, since the wrapped text may name
// paths, and a Type entry with none, since its text may too, but with the
// fields of an errcode.FieldErrors matched holds.
func (a *API) ownerAnswer(ctx context.Context, m *handlerMark, ep *Endpoint, o *Owner, oc OwnerCode, matched error) *Error {
	var e *Error
	switch {
	case oc.Answer != nil:
		e, _, _ = m.resolve(oc.Answer(matched, time.Now()))
	case oc.Type != nil:
		e = &Error{Code: oc.Code}
		if fields, ok := errors.AsType[errcode.FieldErrors](matched); ok {
			e.Fields = fields
		}
	default:
		e = &Error{Code: oc.Code, Message: sentence(oc.Err.Error())}
	}
	switch {
	case e == nil:
		a.log().ErrorContext(ctx, "httpwire.owner.answer_nil", "detail", "The Answer function of an Owner returned nil, so internal_error took its place: return a refusal with the code of its entry.", attrRow, ep.Name, "owner", o.Name, attrCode, oc.Code)
		return &Error{Code: CodeInternalError}
	case e.Code != oc.Code:
		returned := []any{"returned_bytes", len(e.Code)}
		if _, ok := a.table.Catalog.Lookup(e.Code); ok {
			returned = []any{"returned", e.Code}
		}
		a.log().ErrorContext(ctx, "httpwire.owner.code_changed", append([]any{attrDetail, "The Answer function of an Owner returned another code than that of its entry, so internal_error took its place: return the code of the entry.", attrRow, ep.Name, "owner", o.Name, attrCode, oc.Code}, returned...)...)
		return &Error{Code: CodeInternalError}
	}
	if spec, _ := a.table.Catalog.Lookup(oc.Code); spec.Status >= http.StatusInternalServerError {
		a.log().WarnContext(ctx, "httpwire.owner.server_fault", "detail", "An Owner mapped an error to this code, which stands for a failure of the server: look at the part of the app that the code names.", "row", ep.Name, "code", oc.Code)
	}
	return e
}
