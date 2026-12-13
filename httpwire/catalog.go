package httpwire

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/textsafe"
)

const (
	codeInternal        = "internal_error"
	codeNotFound        = "not_found"
	codeBadBody         = "bad_body"
	codeMediaType       = "unsupported_media_type"
	codeWire            = "wire_mismatch"
	codeCrossOrigin     = "cross_origin_refused"
	codeAccounts        = "accounts_unavailable"
	codeIfMatchReq      = "if_match_required"
	codeIfMatchBad      = "if_match_invalid"
	codeCursor          = "cursor_invalid"
	codePerson          = "person_required"
	codeKeyInvalid      = "idempotency_key_invalid"
	codeKeyRequired     = "idempotency_key_required"
	codeKeyReused       = "idempotency_key_reused"
	codeInFlight        = "idempotency_in_flight"
	codeUpgrade         = "upgrade_required"
	codeStoreFull       = "idempotency_store_full"
	codeBadHeader       = "bad_header"
	codeBadQuery        = "bad_query"
	codeOutcome         = "outcome_unknown"
	codeStale           = "stale_version"
	codeOtherSlot       = "idempotency_credential_changed"
	codeNotRun          = "internal_not_run"
	codeAccountMismatch = "account_mismatch"
	codeInvalidBody     = "invalid_body"
	codeStoreDown       = "store_unavailable"
	codeInvalidPath     = "invalid_path"
	codeBodyTooLarge    = "body_too_large"
	codeUploadOverCap   = "upload_over_cap"
	codeKeyUnsupported  = "idempotency_key_unsupported"
	codeHeld            = "held_limit"
	codeMethod          = "method_not_allowed"
	codeKeyless         = "sealing_key_unavailable"
	codeHTTP11          = "http11_required"
	codeUnresolved      = "action_unresolved"
	internalMessage     = "internal error"
	notRunMessage       = "the server failed before running the request"
)

// libraryCodes are the codes httpwire's own layers answer, each with its
// default remediation. NoEffect marks a code answered without running the
// row's handler; it describes the attempt, never the key's slot.
var libraryCodes = map[errcode.Code]errcode.Spec{
	codeBadBody:         {Status: http.StatusBadRequest, Remediation: "Fix the request body as the fields describe, then resend it.", NoEffect: true},
	codeBadQuery:        {Status: http.StatusBadRequest, Remediation: "Fix the query parameters as the fields describe, then resend the request.", NoEffect: true},
	codeBadHeader:       {Status: http.StatusBadRequest, Remediation: "Fix the request headers, then send the request again.", NoEffect: true},
	codeBodyTooLarge:    {Status: http.StatusRequestEntityTooLarge, Remediation: "Send a smaller request body.", NoEffect: true},
	codeUploadOverCap:   {Status: http.StatusRequestEntityTooLarge, Remediation: "The body went over its cap while the request ran, so part of it may have taken effect. Read the result, then send a smaller body."},
	codeMediaType:       {Status: http.StatusUnsupportedMediaType, Remediation: "Send the body as JSON, with Content-Type: application/json.", NoEffect: true},
	codeCursor:          {Status: http.StatusBadRequest, Remediation: "Read the list again from its first page, without a cursor.", NoEffect: true},
	codeIfMatchReq:      {Status: http.StatusPreconditionRequired, Remediation: "Read the row, then resend with If-Match set to the tag the read returned.", NoEffect: true},
	codeIfMatchBad:      {Status: http.StatusBadRequest, Remediation: "Send If-Match as the quoted tag a read of the row returned.", NoEffect: true},
	codeStale:           {Status: http.StatusPreconditionFailed, Remediation: "Read the row again, reapply the change, and resend with the new tag.", NoEffect: true},
	codeWire:            {Status: http.StatusConflict, Remediation: "Reload the client: the server's API changed since it loaded.", NoEffect: true},
	codeKeyInvalid:      {Status: http.StatusBadRequest, Remediation: `Send the key as a quoted string: Idempotency-Key: "<key>".`, NoEffect: true},
	codeKeyRequired:     {Status: http.StatusBadRequest, Remediation: `Resend with an Idempotency-Key header: Idempotency-Key: "<key>".`, NoEffect: true},
	codeKeyUnsupported:  {Status: http.StatusBadRequest, Remediation: "Resend without the Idempotency-Key header; this endpoint does not take one.", NoEffect: true},
	codeKeyReused:       {Status: http.StatusUnprocessableEntity, Remediation: "This key was used for a different request. Correct the request and resend it under its own key, or use a new key only for a different action.", NoEffect: true},
	codeInFlight:        {Status: http.StatusConflict, Remediation: "Wait, then resend with the same Idempotency-Key to get the first request's answer.", NoEffect: true},
	codeStoreFull:       {Status: http.StatusServiceUnavailable, Remediation: "Retry after earlier requests on this account finish.", NoEffect: true},
	"upgrade_required":  {Status: http.StatusBadRequest, Remediation: "Install the client release the message names.", NoEffect: true},
	codeHeld:            {Status: http.StatusTooManyRequests, Remediation: "Wait for an open request or stream to end, then retry.", NoEffect: true},
	codePerson:          {Status: http.StatusForbidden, Remediation: "Do this from a signed-in session; an API key cannot.", NoEffect: true},
	codeStoreDown:       {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's data store to open, then retry.", NoEffect: true},
	codeAccounts:        {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's account store to open, then retry.", NoEffect: true},
	codeKeyless:         {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's sealing key to load, then retry.", NoEffect: true},
	codeHTTP11:          {Status: http.StatusUpgradeRequired, Remediation: "Retry over HTTP/1.1 or HTTP/2.", NoEffect: true},
	codeOutcome:         {Status: http.StatusBadGateway, Remediation: "The request may have run. Read its result before you send it again."},
	codeOtherSlot:       {Status: http.StatusConflict, Remediation: "This key's request was made under an earlier sign-in and was answered there. Check whether the action happened before doing it again.", NoEffect: true},
	codeNotRun:          {Status: http.StatusInternalServerError, Remediation: "The server failed before running the request, and nothing ran. Retry it; if it fails again, report its request id.", NoEffect: true},
	codeAccountMismatch: {Status: http.StatusConflict, Remediation: "Another account is signed in on this server now; reload, then act again as that account or sign in again.", NoEffect: true},
	codeInvalidBody:     {Status: http.StatusBadRequest, Remediation: "Fix the fields the error names, then send the request again.", NoEffect: true},
	codeInvalidPath:     {Status: http.StatusNotFound, Remediation: "Check the path's values; nothing is served at them.", NoEffect: true},
	codeUnresolved:      {Status: http.StatusConflict, Remediation: "An earlier action on this object has not settled. Read the action the detail names, then act again once it settles.", NoEffect: true},
}

// preLookupCodes are httpwire's codes answered before the binder reads an
// idempotency slot, so they report nothing about it: the chain's checks,
// the wire stage's readers and the binder's answers that report no read.
// The typed stage, the key-state codes and the codes answering for a run
// are not, since each reports what a slot or a run established.
var preLookupCodes = []errcode.Code{
	codeUpgrade, codeAccountMismatch, codeWire, codeAccounts, codeHeld, codePerson,
	codeMediaType, codeCursor, codeIfMatchReq, codeIfMatchBad, codeKeyInvalid, codeKeyRequired, codeKeyUnsupported,
	codeBadBody, codeBodyTooLarge, codeNotRun, codeStoreFull, codeKeyless, codeHTTP11,
}

// libraryDelays are the fixed waits of httpwire's retryable 503s: a store
// or the sealing key reopening takes seconds, and a keyed request's slot
// frees as an earlier one ends, within a run's budget.
var libraryDelays = map[errcode.Code]time.Duration{
	codeStoreDown: 5 * time.Second, codeAccounts: 5 * time.Second, codeKeyless: 5 * time.Second, codeStoreFull: time.Minute,
}

// libraryDetails are the detail types of httpwire's codes that carry one.
var libraryDetails = map[errcode.Code]reflect.Type{codeUnresolved: reflect.TypeFor[ActionUnresolved]()}

// serverPreLookup classifies every code of httpserver.CodeSpecs: true for
// a chain code httpserver flags NoEffect, which answers before a handler
// runs; false for a code a handler or a writer after it answers
// (recovery's internal_error, RouteTimeout's timeout, DecodeBody's
// bad_request, the SPA handler's own codes) and for a chain code without
// NoEffect (not_found, method_not_allowed, host_not_allowed,
// loopback_only), since PreLookup says nothing ran.
var serverPreLookup = map[errcode.Code]bool{
	codeCrossOrigin: true, "host_not_allowed": false, "loopback_only": false, codeMethod: false,
	"not_found": false, "rate_limited": true, "too_many_auth_failures": true,
	"bad_request": false, "internal_error": false, "precondition_failed": false, "timeout": false, "ui_unbuilt": false,
	"auth_https_required": true, "forwarded_proto_required": true, "non_canonical_path": true,
}

// Spec is one code's catalog entry. PreLookup marks a code answered before
// the binder reads a Keyed row's idempotency slot, as every code a Guard
// declares must be; it implies NoEffect. Detail, when set, is the struct type
// an Error answering the code may carry as its Detail. RetryAfter, when set,
// makes a NoEffect 503 retryable: every answer of the code carries it as
// Retry-After and retry_after_ms, in place of the Error's own.
type Spec struct {
	Detail      reflect.Type
	Remediation string
	RetryAfter  time.Duration
	Status      int
	NoEffect    bool
	PreLookup   bool
}

// Catalog is the one code table of an app's listeners: every code any layer
// answers, with its status and remediation. It never changes once built, so
// it is safe for concurrent use.
type Catalog struct {
	specs map[errcode.Code]Spec
	// given are the codes NewCatalog's sets gave, which no adapter may give.
	given map[errcode.Code]bool
	// adapters names the adapter each folded code came from.
	adapters map[errcode.Code]string
}

// NewCatalog returns the catalog of httpwire's and httpserver's codes plus
// sets: each library's code set and the app's own, passed separately, each
// giving codes and new words or a detail type for a built-in one. It refuses
// a code two sets give, a code outside the grammar, a status outside 400 to
// 599, a remediation empty, over 4 KiB or not one line of valid UTF-8,
// PreLookup without NoEffect, a Detail that is no struct or sits on
// internal_error, a RetryAfter under a second or off a NoEffect 503, and a
// built-in code given other flags, status, delay or detail type, all in one
// error.
func NewCatalog(sets ...map[errcode.Code]Spec) (*Catalog, error) {
	c := &Catalog{specs: builtinSpecs(), given: map[errcode.Code]bool{}}
	var errs []error
	given := map[errcode.Code]int{}
	for i, set := range sets {
		for _, code := range slices.Sorted(maps.Keys(set)) {
			if j, ok := given[code]; ok {
				errs = append(errs, fmt.Errorf("httpwire: code %q is given by sets[%d] and sets[%d]", textsafe.SanitizeSingleLineBounded(string(code), maxReason), j, i))
				continue
			}
			given[code] = i
			c.given[code] = true
			if err := c.add(code, set[code]); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}

func (c *Catalog) add(code errcode.Code, s Spec) error {
	if err := checkSpec(code, s); err != nil {
		return err
	}
	have, ok := c.specs[code]
	if ok && (have.Status != s.Status || have.NoEffect != s.NoEffect || have.PreLookup != s.PreLookup ||
		s.RetryAfter != 0 && s.RetryAfter != have.RetryAfter || have.Detail != nil && s.Detail != nil && s.Detail != have.Detail) {
		return fmt.Errorf("httpwire: code %q is httpwire's or httpserver's, fixed at status %d, NoEffect %v, PreLookup %v, RetryAfter %v, detail %v", code, have.Status, have.NoEffect, have.PreLookup, have.RetryAfter, have.Detail)
	}
	if ok {
		s.RetryAfter = have.RetryAfter
		s.Detail = cmp.Or(s.Detail, have.Detail)
	}
	c.specs[code] = s
	return nil
}

// PlainSpecs lifts a code set of a library below httpwire into one of
// NewCatalog's sets: each entry keeps its Status, Remediation and NoEffect,
// with no Detail or RetryAfter, and PreLookup only on a NoEffect entry of a
// built-in code that has it, so a set may re-word any built-in code, such as
// httpserver's HostRefusalSpecs, and NewCatalog names a changed flag as the
// built-in's. The map is the caller's own.
func PlainSpecs(set map[errcode.Code]errcode.Spec) map[errcode.Code]Spec {
	out := make(map[errcode.Code]Spec, len(set))
	for code, s := range set {
		out[code] = Spec{Status: s.Status, Remediation: s.Remediation, NoEffect: s.NoEffect, PreLookup: s.NoEffect && builtinPreLookup(code)}
	}
	return out
}

// builtinPreLookup reports whether code is a built-in code flagged
// PreLookup.
func builtinPreLookup(code errcode.Code) bool {
	return serverPreLookup[code] || slices.Contains(preLookupCodes, code)
}

func builtinSpecs() map[errcode.Code]Spec {
	out := PlainSpecs(libraryCodes)
	maps.Copy(out, PlainSpecs(httpserver.CodeSpecs()))
	for code, s := range out {
		s.RetryAfter = libraryDelays[code]
		s.Detail = libraryDetails[code]
		out[code] = s
	}
	internal := out[codeInternal]
	internal.Remediation = internalRemediation
	out[codeInternal] = internal
	return out
}

// internalRemediation replaces httpserver's words: inside an API an
// internal_error can follow a handler that acted, so a plain retry could
// repeat the action.
const internalRemediation = "The request may have run: check its result before sending it again; if it fails again, report its request id."

// PreLookup reports whether code is answered before the binder reads a
// Keyed row's idempotency slot, so it says nothing about the slot: a
// document publishes it as pre_lookup. It implies NoEffect.
func (c *Catalog) PreLookup(code errcode.Code) bool {
	return c.specs[code].PreLookup
}

// Detail returns code's Spec.Detail.
func (c *Catalog) Detail(code errcode.Code) (reflect.Type, bool) {
	t := c.specs[code].Detail
	return t, t != nil
}

// Lookup returns code's status and remediation.
func (c *Catalog) Lookup(code errcode.Code) (errcode.Spec, bool) {
	s, ok := c.specs[code]
	return errcode.Spec{Status: s.Status, Remediation: s.Remediation, NoEffect: s.NoEffect}, ok
}

func checkSpec(code errcode.Code, s Spec) error {
	if !isCode(string(code)) || len(code) > maxEnvelopeString {
		return fmt.Errorf("httpwire: %q is not a code: one or more of a-z, 0-9 and _", textsafe.SanitizeSingleLineBounded(string(code), maxReason))
	}
	switch {
	case code == httpserver.InvalidErrorCode:
		return fmt.Errorf("httpwire: %q is httpserver's substitute for a malformed code", code)
	case s.Status < 400 || s.Status > 599:
		return fmt.Errorf("httpwire: code %q: status %d is not an error status", code, s.Status)
	case s.PreLookup && !s.NoEffect:
		return fmt.Errorf("httpwire: code %q is PreLookup without NoEffect, which PreLookup implies", code)
	case s.Detail != nil && s.Detail.Kind() != reflect.Struct:
		return fmt.Errorf("httpwire: code %q: detail type %s is not a struct", code, s.Detail)
	case s.Detail != nil && code == codeInternal:
		return fmt.Errorf("httpwire: code %q carries no detail", code)
	}
	if err := checkLine(s.Remediation); err != nil {
		return fmt.Errorf("httpwire: code %q: %w", code, err)
	}
	return checkDelay(code, s)
}

func checkDelay(code errcode.Code, s Spec) error {
	switch {
	case s.RetryAfter == 0:
		return nil
	case s.Status != http.StatusServiceUnavailable || !s.NoEffect:
		return fmt.Errorf("httpwire: code %q: a RetryAfter makes only a NoEffect 503 retryable", code)
	case s.RetryAfter < time.Second:
		return fmt.Errorf("httpwire: code %q: RetryAfter %v is under a second, Retry-After's unit", code, s.RetryAfter)
	}
	return nil
}

func checkLine(s string) error {
	switch {
	case s == "":
		return errors.New("empty remediation")
	case len(s) > maxEnvelopeString:
		return fmt.Errorf("remediation of %d bytes, over %d", len(s), maxEnvelopeString)
	case !utf8.ValidString(s):
		return errors.New("remediation is not valid UTF-8")
	case strings.ContainsFunc(s, textsafe.IsUnsafeSingleLine):
		return errors.New("remediation holds a line break or a control character")
	}
	return nil
}

// WriteError answers e as the error envelope at its code's status, keeping
// w's headers but Content-Length, Content-Type, X-Request-Id, Cache-Control
// (no-store) and Retry-After, the Spec's delay over e's. What breaks the
// wire rules is answered internal_error, logged. Inside an API the row's
// writer, found through w or r's mark (pass the row's request behind a
// writer with no Unwrap), judges the stage and names the request id: a code
// saying nothing ran after an unkeyed handler ran answers internal_error,
// and a refusal on a started answer aborts it. r may be nil.
func (c *Catalog) WriteError(w http.ResponseWriter, r *http.Request, e *Error) {
	aw := rowWriter(w)
	if m := markOf(r); aw == nil && m != nil {
		aw = m.writer
	}
	if aw != nil && aw.ep != nil && aw.status != 0 && !aw.dropped {
		aw.a.failRow(aw, "httpwire: a handler wrote a refusal after its answer started")
		return
	}
	// The row's request holds the mark and the id; the caller's r, which may
	// carry the Guard's admitted values, keeps the log lines.
	row := r
	if aw != nil && aw.r != nil {
		row = aw.r
		r = cmp.Or(r, aw.r)
	}
	h := w.Header()
	deleteFold(h, "Content-Length")
	var ep *Endpoint
	if aw != nil {
		ep = aw.ep
	}
	env, status := c.envelope(r, ep, e)
	m := markOf(row)
	switch {
	case m.mayHaveRun(c, env.Code):
		logError(r, "httpwire: a row whose handler ran answered a code saying nothing ran, answered internal_error", "code", env.Code)
		env, status = c.envelope(r, nil, &Error{Code: codeInternal})
	case m.notRun(r, c, env.Code):
		env, status = c.envelope(r, nil, &Error{Code: codeNotRun, Message: notRunMessage})
	}
	env.RequestID = requestID(row, h)
	status = c.fit(r, &env, status)
	logCode(row, env.Code)
	noteCode(w, env.Code)
	if h.Get(httpserver.HeaderRequestID) != env.RequestID {
		h.Set(httpserver.HeaderRequestID, env.RequestID)
	}
	if env.RetryAfterMS > 0 {
		h.Set("Retry-After", strconv.FormatInt((env.RetryAfterMS+999)/1000, 10))
	}
	h.Set("Cache-Control", "no-store")
	httpserver.WriteJSONStatus(w, status, env)
}

// logCode puts a refusal's code on the access line httpserver's Logging
// writes for r: the code alone, never its message, fields or detail.
func logCode(r *http.Request, code errcode.Code) {
	if r != nil {
		httpserver.AddLogAttrs(r.Context(), slog.String(attrCode, string(code)))
	}
}

// codeAttr names code in a log line when the catalog holds it, else only
// its length: a code no catalog row names came from a value, which can
// hold a secret.
func (c *Catalog) codeAttr(code errcode.Code) []any {
	if _, ok := c.Lookup(code); ok {
		return []any{attrCode, code}
	}
	return []any{"code_bytes", len(code)}
}

// fit cuts env to MaxEnvelopeBytes encoded, as WriteJSONStatus encodes it
// with its newline: its fields halved until it fits, else internal_error,
// whose status it answers.
func (c *Catalog) fit(r *http.Request, env *Envelope, status int) int {
	had := len(env.Fields)
	for {
		b, err := json.Marshal(env)
		switch {
		case err == nil && len(b) < MaxEnvelopeBytes:
			if len(env.Fields) < had {
				logError(r, "httpwire: an error envelope is over MaxEnvelopeBytes, its fields cut", "code", env.Code, "fields", had, "kept", len(env.Fields))
			}
			return status
		case len(env.Fields) > 0:
			env.Fields = env.Fields[:len(env.Fields)/2]
		default:
			logError(r, "httpwire: an error envelope is over MaxEnvelopeBytes without fields, answered internal_error", "code", env.Code, "fields", had)
			id := env.RequestID
			*env, status = c.envelope(r, nil, &Error{Code: codeInternal})
			env.RequestID = id
			return status
		}
	}
}

// envelope is e as written for row ep, nil outside an API, whose union a
// field's code may come from.
func (c *Catalog) envelope(r *http.Request, ep *Endpoint, e *Error) (env Envelope, status int) {
	if e == nil {
		logError(r, "httpwire: a nil *Error was answered")
		e = &Error{Code: codeInternal}
	}
	spec, ok := c.Lookup(e.Code)
	if !ok {
		logError(r, "httpwire: error code with no catalog row", c.codeAttr(e.Code)...)
		spec, _ = c.Lookup(codeInternal)
		e = &Error{Code: codeInternal}
	}
	detail, problem := c.encodeDetail(e)
	if problem != "" {
		logError(r, "httpwire: an error's detail breaks its code's detail type or the detail bounds, answered internal_error", "code", e.Code, "problem", problem)
		spec, _ = c.Lookup(codeInternal)
		e = &Error{Code: codeInternal}
	}
	fields, ok := c.fieldsOf(r, ep, e)
	if !ok {
		spec, _ = c.Lookup(codeInternal)
		e = &Error{Code: codeInternal}
	}
	env = Envelope{Code: e.Code, Remediation: cmp.Or(e.remediation, spec.Remediation)}
	if e.Code == codeInternal {
		env.Message = internalMessage
		return env, spec.Status
	}
	env.Message = boundText(e.Message)
	env.Reason = reasonOf(r, e)
	env.Fields = fields
	if wait := cmp.Or(c.specs[e.Code].RetryAfter, e.RetryAfter); wait > 0 {
		env.RetryAfterMS = ceilDiv(wait, time.Millisecond)
	}
	env.Upstream = upstreamOf(r, e)
	env.Detail = detail
	return env, spec.Status
}

// encodeDetail answers e's detail as a JSON object within boundDetail's
// bounds, or why it breaks them or its code's Spec.Detail.
func (c *Catalog) encodeDetail(e *Error) (detail json.RawMessage, problem string) {
	if e.Detail == nil {
		return nil, ""
	}
	want, ok := c.Detail(e.Code)
	got := reflect.TypeOf(e.Detail)
	switch {
	case !ok:
		return nil, fmt.Sprintf("a %s detail on a code that declares no detail type", got)
	case got != want:
		return nil, fmt.Sprintf("the detail is a %s, not the code's %s", got, want)
	}
	b, err := json.Marshal(e.Detail)
	if err != nil {
		return nil, fmt.Sprintf("the detail does not encode (%T)", err)
	}
	return boundDetail(b, false)
}

func reasonOf(r *http.Request, e *Error) string {
	if e.Reason == "" || isCode(e.Reason) && len(e.Reason) <= maxReason {
		return e.Reason
	}
	logError(r, "httpwire: error reason outside the code grammar or over 64 bytes, left out", "code", e.Code, "reason_bytes", len(e.Reason))
	return ""
}

// fieldsOf words e's first maxFields fields, or answers false after logging
// the first field errcode refuses, whose path is over the envelope's string
// bound, or whose code is neither one of FieldCodes nor in ep's union. A log
// line never holds the path, which can carry a key the client chose.
func (c *Catalog) fieldsOf(r *http.Request, ep *Endpoint, e *Error) ([]EnvelopeField, bool) {
	var out []EnvelopeField
	for i, f := range e.Fields {
		args := append(c.codeAttr(e.Code), "field", i)
		if ep != nil {
			args = append(args, attrRow, ep.Name)
		}
		switch {
		case !f.Valid():
			logError(r, "httpwire: an error's field breaks errcode's rules, answered internal_error", append(args, "problem", "invalid")...)
			return nil, false
		case len(f.Path) > maxEnvelopeString:
			logError(r, "httpwire: an error's field breaks errcode's rules, answered internal_error", append(args, "problem", "path over 4096 bytes")...)
			return nil, false
		}
		message, ok := fixedMessage(f.Code)
		if spec, listed := c.Lookup(f.Code); !ok && listed && ep != nil && slices.Contains(ep.Errors, f.Code) {
			message, ok = spec.Remediation, true
		}
		if !ok {
			fieldCode := []any{"field_code_bytes", len(f.Code)}
			if _, listed := c.Lookup(f.Code); listed {
				fieldCode = []any{"field_code", f.Code}
			}
			logError(r, "httpwire: an error's field code is neither a field code nor in the row's union, answered internal_error", append(args, fieldCode...)...)
			return nil, false
		}
		if len(out) < maxFields {
			out = append(out, EnvelopeField{Path: f.Path, Code: f.Code, Message: message, Range: envelopeRange(f.Range)})
		}
	}
	return out, true
}

func envelopeRange(r *errcode.Range) *EnvelopeRange {
	if r == nil {
		return nil
	}
	return &EnvelopeRange{Min: r.Min, Max: r.Max, Of: r.Of}
}

func upstreamOf(r *http.Request, e *Error) *Upstream {
	out, ok := boundUpstream(e.Upstream)
	if !ok {
		logError(r, "httpwire: upstream service outside the code grammar, left out", "code", e.Code, "service_bytes", len(e.Upstream.Service))
	}
	return out
}

// boundUpstream holds u to the envelope's rules: a status outside 100 to
// 599 left out, the message one line of at most 512 bytes. ok is false,
// and out nil, for a service outside the code grammar.
func boundUpstream(u *Upstream) (out *Upstream, ok bool) {
	if u == nil {
		return nil, true
	}
	if !isCode(u.Service) || len(u.Service) > maxEnvelopeString {
		return nil, false
	}
	out = &Upstream{Service: u.Service}
	if u.Status >= 100 && u.Status <= 599 {
		out.Status = u.Status
	}
	out.Message, _ = textsafe.SanitizeSingleLineCapped(u.Message, maxUpstreamMessage, "…")
	return out, true
}

// Responder adapts WriteError to httpserver's ErrorResponder, for the
// listener's own writers (the gates, host policy, SPA, not found): the
// catalog's status replaces the one the caller passes, and a code missing
// from the catalog answers internal_error.
func (c *Catalog) Responder() httpserver.ErrorResponder {
	return func(w http.ResponseWriter, r *http.Request, _ int, code errcode.Code, msg string) {
		c.WriteError(w, r, &Error{Code: code, Message: msg})
	}
}

// requestID is the id the request carries, else one already set on the
// response, else a fresh one.
func requestID(r *http.Request, h http.Header) string {
	if r != nil {
		if id := httpserver.RequestIDFromContext(r.Context()); httpserver.ValidRequestID(id) {
			return id
		}
	}
	if id := h.Get(httpserver.HeaderRequestID); httpserver.ValidRequestID(id) {
		return id
	}
	return httpserver.NewRequestID()
}

// boundText makes s valid UTF-8 of at most the envelope's string bound. The
// raw cap comes first so a huge s costs nothing, and the second one covers
// an invalid byte growing into the three-byte U+FFFD.
func boundText(s string) string {
	s = textsafe.CapBytes(s, maxEnvelopeString)
	return textsafe.CapBytes(strings.ToValidUTF8(s, "\uFFFD"), maxEnvelopeString)
}

// ceilDiv is d in whole units, rounded up, without overflowing near the
// largest Duration.
func ceilDiv(d, unit time.Duration) int64 {
	n := d / unit
	if d%unit != 0 {
		n++
	}
	return int64(n)
}

type loggerKey struct{}

// logError writes a wiring bug's line to the WithLogger logger of the API
// serving r, else to slog's default logger as it is when the line is
// written. The logger rides r's context because one Catalog may serve
// several APIs, each with its own logger.
func logError(r *http.Request, msg string, args ...any) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	logErrorContext(ctx, msg, args...)
}

func logErrorContext(ctx context.Context, msg string, args ...any) {
	l, _ := ctx.Value(loggerKey{}).(*slog.Logger)
	if l == nil {
		l = slog.Default()
	}
	l.ErrorContext(ctx, msg, args...)
}
