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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/textsafe"
)

const (
	codeInternal        = "internal_error"
	codeNotFound        = "not_found"
	codeBadBody         = "bad_body"
	codeMediaType       = "unsupported_media_type"
	codeWire            = "wire_mismatch"
	codeAccounts        = "accounts_unavailable"
	codeMaintenance     = "maintenance"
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
	codeOutcome         = "outcome_unknown"
	codeStale           = "stale_version"
	codeRecordStale     = "idempotency_record_stale"
	codeRecordExpired   = "idempotency_record_expired"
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
	internalMessage     = "internal error"
	notRunMessage       = "the server failed before running the request"
)

// libraryCodes are the codes httpwire's own layers answer, each with its
// default remediation. NoEffect marks a code answered without running the
// row's handler; it describes the attempt, never the key's slot.
var libraryCodes = map[httpserver.ErrorCode]httpserver.CodeSpec{
	codeBadBody:         {Status: http.StatusBadRequest, Remediation: "Fix the request body as the fields describe, then resend it.", NoEffect: true},
	"bad_query":         {Status: http.StatusBadRequest, Remediation: "Fix the query parameters as the fields describe, then resend the request.", NoEffect: true},
	codeBadHeader:       {Status: http.StatusBadRequest, Remediation: "Fix the request headers as the fields describe, then resend the request.", NoEffect: true},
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
	codeStoreFull:       {Status: http.StatusServiceUnavailable, Remediation: "Wait for earlier keyed requests to expire, then retry.", NoEffect: true},
	"upgrade_required":  {Status: http.StatusBadRequest, Remediation: "Install the client release the message names.", NoEffect: true},
	codeHeld:            {Status: http.StatusTooManyRequests, Remediation: "Wait for an open request or stream to end, then retry.", NoEffect: true},
	codePerson:          {Status: http.StatusForbidden, Remediation: "Do this from a signed-in session; an API key cannot.", NoEffect: true},
	codeStoreDown:       {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's data store to open, then retry.", NoEffect: true},
	codeAccounts:        {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's account store to open, then retry.", NoEffect: true},
	codeMaintenance:     {Status: http.StatusServiceUnavailable, Remediation: "Wait for the Retry-After delay, then retry.", NoEffect: true},
	codeKeyless:         {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's sealing key to load, then retry.", NoEffect: true},
	codeOutcome:         {Status: http.StatusBadGateway, Remediation: "The request may have run. Resend it with the same Idempotency-Key, or read its result first."},
	codeRecordStale:     {Status: http.StatusUnprocessableEntity, Remediation: "The first request may have completed. Read the outcome first; never resend it under a new key.", NoEffect: true},
	codeRecordExpired:   {Status: http.StatusUnprocessableEntity, Remediation: "This request's answer is no longer kept, and it may have completed. Read the outcome first; use a new key only for a new action.", NoEffect: true},
	codeOtherSlot:       {Status: http.StatusConflict, Remediation: "This key belongs to another sign-in; read the outcome before acting again.", NoEffect: true},
	codeNotRun:          {Status: http.StatusInternalServerError, Remediation: "The server failed before running the request, and nothing ran. Retry it; if it fails again, report its request id.", NoEffect: true},
	codeAccountMismatch: {Status: http.StatusConflict, Remediation: "Another account is signed in on this server now; reload, then act again as that account or sign in again.", NoEffect: true},
	codeInvalidBody:     {Status: http.StatusBadRequest, Remediation: "Fix the request body as the fields describe, then resend it under a new key.", NoEffect: true},
	codeInvalidPath:     {Status: http.StatusNotFound, Remediation: "Check the path's values; nothing is served at them.", NoEffect: true},
}

// preLookupCodes are httpwire's codes answered before the binder reads an
// idempotency slot, so they report nothing about it: the chain's checks,
// the wire stage's readers and the binder's answers that report no read.
// The typed stage, the key-state codes and the codes answering for a run
// are not, since each reports what a slot or a run established.
var preLookupCodes = []httpserver.ErrorCode{
	codeUpgrade, codeAccountMismatch, codeWire, codeMaintenance, codeAccounts, codeStoreDown, codeHeld, codePerson,
	codeMediaType, codeCursor, codeIfMatchReq, codeIfMatchBad, codeKeyInvalid, codeKeyRequired, codeKeyUnsupported,
	codeBadBody, codeBodyTooLarge, codeNotRun, codeStoreFull, codeKeyless,
}

// serverPreLookup classifies every code of httpserver.CodeSpecs: true for
// a chain code httpserver flags NoEffect, which answers before a handler
// runs; false for a code a handler or a writer after it answers
// (recovery's internal_error, RouteTimeout's timeout, DecodeBody's
// bad_request, the SPA handler's own codes) and for a chain code without
// NoEffect (not_found, method_not_allowed, host_not_allowed,
// loopback_only), since PreLookup says nothing ran.
var serverPreLookup = map[httpserver.ErrorCode]bool{
	"cross_origin_refused": true, "host_not_allowed": false, "loopback_only": false, codeMethod: false,
	"not_found": false, "rate_limited": true, "too_many_auth_failures": true,
	"bad_request": false, "internal_error": false, "precondition_failed": false, "timeout": false, "ui_unbuilt": false,
}

// Catalog is the one code table of an app's listeners: every code any layer
// answers, with its status and remediation. It is safe for concurrent use.
// Once New builds an API serving it, every change answers an error.
type Catalog struct {
	specs   map[httpserver.ErrorCode]httpserver.CodeSpec // each code as it was added
	words   map[httpserver.ErrorCode]string              // the app's remediation, replacing the added one
	details map[httpserver.ErrorCode]reflect.Type
	pre     map[httpserver.ErrorCode]bool
	mu      sync.RWMutex
	// frozen is set once an API serves the catalog: New checked its flags
	// against the document, so they hold for that Wire-Version's life.
	frozen bool
}

var errFrozen = errors.New("httpwire: the catalog serves an API, so it no longer changes")

// NewCatalog returns a catalog holding httpwire's own codes and every code of
// httpserver.CodeSpecs.
func NewCatalog() *Catalog {
	c := &Catalog{specs: maps.Clone(libraryCodes), words: map[httpserver.ErrorCode]string{}, details: map[httpserver.ErrorCode]reflect.Type{}, pre: map[httpserver.ErrorCode]bool{}}
	maps.Copy(c.specs, httpserver.CodeSpecs())
	for _, code := range preLookupCodes {
		c.pre[code] = true
	}
	maps.Copy(c.pre, serverPreLookup)
	return c
}

// PreLookup reports whether code is answered before the binder reads a
// Keyed row's idempotency slot, so it says nothing about the slot: a
// document publishes it as pre_lookup. It implies NoEffect.
func (c *Catalog) PreLookup(code httpserver.ErrorCode) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pre[code]
}

// SetPreLookup flags an app's code PreLookup, as every code a Guard
// declares must be. It refuses a code not in the catalog, one without
// NoEffect, and httpwire's and httpserver's codes, whose flag is fixed.
func (c *Catalog) SetPreLookup(code httpserver.ErrorCode) error {
	_, lib := libraryCodes[code]
	_, srv := serverPreLookup[code]
	if lib || srv {
		return fmt.Errorf("httpwire: code %q is a library code, whose PreLookup is fixed", code)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen {
		return errFrozen
	}
	s, ok := c.specs[code]
	switch {
	case !ok:
		return fmt.Errorf("httpwire: code %q is not in the catalog", code)
	case !s.NoEffect:
		return fmt.Errorf("httpwire: code %q is not NoEffect, which PreLookup implies", code)
	}
	c.pre[code] = true
	return nil
}

// Add adds an app's own code. It refuses a code already in the catalog, a
// code outside the grammar, a status outside 400 to 599, and a remediation
// that is empty, over 4 KiB or more than one line of valid UTF-8.
func (c *Catalog) Add(code httpserver.ErrorCode, s httpserver.CodeSpec) error {
	if err := checkSpec(code, s); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen {
		return errFrozen
	}
	if _, ok := c.specs[code]; ok {
		return fmt.Errorf("httpwire: code %q is already in the catalog", code)
	}
	c.specs[code] = s
	return nil
}

// AddOwned adds the codes another module answers itself, under Add's rules.
// A code already present with the identical spec is skipped, so a module may
// add its codes twice; one present with another spec is refused. A refusal
// adds none of specs.
func (c *Catalog) AddOwned(specs map[httpserver.ErrorCode]httpserver.CodeSpec) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen {
		return errFrozen
	}
	var errs []error
	add := map[httpserver.ErrorCode]httpserver.CodeSpec{}
	for _, code := range slices.Sorted(maps.Keys(specs)) {
		s := specs[code]
		if err := checkSpec(code, s); err != nil {
			errs = append(errs, err)
			continue
		}
		if have, ok := c.specs[code]; ok {
			if have != s {
				errs = append(errs, fmt.Errorf("httpwire: code %q is in the catalog as %+v, not %+v", code, have, s))
			}
			continue
		}
		add[code] = s
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	maps.Copy(c.specs, add)
	return nil
}

// SetRemediation replaces the remediation of a code already in the catalog,
// keeping its status: the app's words for a library's code. It refuses an
// unknown code and a remediation Add would refuse.
func (c *Catalog) SetRemediation(code httpserver.ErrorCode, remediation string) error {
	if err := checkLine(remediation); err != nil {
		return fmt.Errorf("httpwire: code %q: %w", code, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen {
		return errFrozen
	}
	if _, ok := c.specs[code]; !ok {
		return fmt.Errorf("httpwire: code %q is not in the catalog", code)
	}
	c.words[code] = remediation
	return nil
}

// SetDetail declares the struct type F as code's detail: an Error answering
// code may carry an F as its Detail. It refuses an F that is not a struct, a
// code not in the catalog, internal_error, and a code that already has a
// detail type.
func SetDetail[F any](c *Catalog, code httpserver.ErrorCode) error {
	t := reflect.TypeFor[F]()
	if t.Kind() != reflect.Struct {
		return fmt.Errorf("httpwire: code %q: detail type %s is not a struct", code, t)
	}
	if code == codeInternal {
		return fmt.Errorf("httpwire: code %q carries no detail", code)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen {
		return errFrozen
	}
	if _, ok := c.specs[code]; !ok {
		return fmt.Errorf("httpwire: code %q is not in the catalog", code)
	}
	if have, ok := c.details[code]; ok {
		return fmt.Errorf("httpwire: code %q already has the detail type %s", code, have)
	}
	c.details[code] = t
	return nil
}

// Detail returns the detail type SetDetail declared for code.
func (c *Catalog) Detail(code httpserver.ErrorCode) (reflect.Type, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t, ok := c.details[code]
	return t, ok
}

// Lookup returns code's status and remediation.
func (c *Catalog) Lookup(code httpserver.ErrorCode) (httpserver.CodeSpec, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.specs[code]
	if w, set := c.words[code]; set {
		s.Remediation = w
	}
	return s, ok
}

func checkSpec(code httpserver.ErrorCode, s httpserver.CodeSpec) error {
	if !isCode(string(code)) || len(code) > maxEnvelopeString {
		return fmt.Errorf("httpwire: %q is not a code: one or more of a-z, 0-9 and _", textsafe.SanitizeSingleLineBounded(string(code), maxReason))
	}
	if code == httpserver.InvalidErrorCode {
		return fmt.Errorf("httpwire: %q is httpserver's substitute for a malformed code", code)
	}
	if s.Status < 400 || s.Status > 599 {
		return fmt.Errorf("httpwire: code %q: status %d is not an error status", code, s.Status)
	}
	if err := checkLine(s.Remediation); err != nil {
		return fmt.Errorf("httpwire: code %q: %w", code, err)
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

// WriteError answers e as the error envelope at its code's catalog status,
// keeping the caller's headers but Content-Type, X-Request-Id, Cache-Control
// (no-store) and, with a wait, Retry-After; the body always decodes with
// DecodeEnvelope. What breaks the wire rules is answered internal_error or
// left out, logged at ERROR; r may be nil, w's row then judging the stage.
// Inside an API, a code saying nothing ran after a write's handler ran
// answers internal_error, and a refusal on a started answer aborts it.
func (c *Catalog) WriteError(w http.ResponseWriter, r *http.Request, e *Error) {
	aw := rowWriter(w)
	if aw != nil && aw.wrote && !aw.dropped {
		aw.a.failRow(aw, "httpwire: a handler wrote a refusal after its answer started")
		return
	}
	h := w.Header()
	env, status := c.envelope(r, e)
	m := markOf(r)
	if m == nil && aw != nil {
		m = markOf(aw.r)
	}
	m.latch()
	switch {
	case (env.Code == codeNotRun || c.PreLookup(env.Code)) && m.mayHaveRun(env.Code):
		logError(r, "httpwire: a write whose handler ran answered a code saying nothing ran, answered internal_error", "code", env.Code)
		env, status = c.envelope(r, &Error{Code: codeInternal})
	case m.notRun(r, c, env.Code):
		env, status = c.envelope(r, &Error{Code: codeNotRun, Message: notRunMessage})
	}
	env.RequestID = requestID(r, h)
	status = c.fit(r, &env, status)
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

// codeAttr names code in a log line when the catalog holds it, else only
// its length: a code no catalog row names came from a value, which can
// hold a secret.
func (c *Catalog) codeAttr(code httpserver.ErrorCode) []any {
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
			*env, status = c.envelope(r, &Error{Code: codeInternal})
			env.RequestID = id
			return status
		}
	}
}

func (c *Catalog) envelope(r *http.Request, e *Error) (env Envelope, status int) {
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
	env = Envelope{Code: e.Code, Remediation: cmp.Or(e.remediation, spec.Remediation)}
	if e.Code == codeInternal {
		env.Message = internalMessage
		return env, spec.Status
	}
	env.Message = boundText(e.Message)
	env.Reason = reasonOf(r, e)
	env.Fields = boundFields(r, e.Fields)
	if e.RetryAfter > 0 {
		env.RetryAfterMS = ceilDiv(e.RetryAfter, time.Millisecond)
	}
	env.Upstream = upstreamOf(r, e)
	env.Detail = detail
	return env, spec.Status
}

// encodeDetail answers e's detail as a JSON object within boundDetail's
// bounds, or why it breaks them or the type SetDetail declared for e's code.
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

func boundFields(r *http.Request, fields []FieldError) []FieldError {
	if len(fields) == 0 {
		return nil
	}
	out := make([]FieldError, min(len(fields), maxFields))
	for i := range out {
		f := fields[i]
		out[i] = FieldError{Path: boundText(f.Path), Code: boundText(f.Code), Message: boundText(f.Message)}
		if f.Range == nil {
			continue
		}
		if problem := rangeProblem(f.Code, f.Range); problem != "" {
			logError(r, "httpwire: a field range breaks the wire rules, left out", "field", i, "problem", problem)
			continue
		}
		rng := *f.Range
		out[i].Range = &rng
	}
	return out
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
// listener's own writers (host policy, SPA, not found): the catalog's status
// replaces the one the caller passes, and a code missing from the catalog
// answers internal_error.
func (c *Catalog) Responder() httpserver.ErrorResponder {
	return func(w http.ResponseWriter, r *http.Request, _ int, code httpserver.ErrorCode, msg string) {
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

func (c *Catalog) freeze() {
	c.mu.Lock()
	c.frozen = true
	c.mu.Unlock()
}
