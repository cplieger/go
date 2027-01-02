package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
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

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpserver/v3"
)

const (
	// CodeBadBody answers a body the wire stage cannot read as JSON of its
	// row's shape, or an empty one.
	CodeBadBody errcode.Code = "bad_body"
	// CodeBadQuery answers a query its row's types refuse, naming the fields.
	CodeBadQuery errcode.Code = "bad_query"
	// CodeBadHeader answers a declared header that is missing, repeated or
	// off its bound, with no field.
	CodeBadHeader errcode.Code = "bad_header"
	// CodeBodyTooLarge answers a body over its row's cap, before any run.
	CodeBodyTooLarge errcode.Code = "body_too_large"
	// CodeUploadOverCap answers an upload that passed its cap while the
	// handler read it, so part of it may have taken effect.
	CodeUploadOverCap errcode.Code = "upload_over_cap"
	// CodeUnsupportedMediaType answers a JSON row's body sent as another
	// media type.
	CodeUnsupportedMediaType errcode.Code = "unsupported_media_type"
	// CodeCursorInvalid answers a list cursor that does not open for its
	// list.
	CodeCursorInvalid errcode.Code = "cursor_invalid"
	// CodeIfMatchRequired answers an IfMatch row's write sent with no
	// If-Match.
	CodeIfMatchRequired errcode.Code = "if_match_required"
	// CodeIfMatchInvalid answers an If-Match that is not one quoted tag.
	CodeIfMatchInvalid errcode.Code = "if_match_invalid"
	// CodeStaleVersion answers a write whose If-Match tag the row has moved
	// past.
	CodeStaleVersion errcode.Code = "stale_version"
	// CodeWireMismatch answers a write built for a version of the API this
	// server does not serve, or a Keyed one naming none.
	CodeWireMismatch errcode.Code = "wire_mismatch"
	// CodeIdempotencyKeyInvalid answers an Idempotency-Key that is not one
	// quoted string.
	CodeIdempotencyKeyInvalid errcode.Code = "idempotency_key_invalid"
	// CodeIdempotencyKeyRequired answers a Keyed row's request with no
	// Idempotency-Key.
	CodeIdempotencyKeyRequired errcode.Code = "idempotency_key_required"
	// CodeIdempotencyKeyUnsupported answers an Idempotency-Key on a row that
	// is not Keyed.
	CodeIdempotencyKeyUnsupported errcode.Code = "idempotency_key_unsupported"
	// CodeIdempotencyKeyReused answers a key resent with a different request.
	CodeIdempotencyKeyReused errcode.Code = "idempotency_key_reused"
	// CodeIdempotencyInFlight answers a request whose row and key another
	// request holds.
	CodeIdempotencyInFlight errcode.Code = "idempotency_in_flight"
	// CodeIdempotencyStoreFull answers a Keyed request past the in-flight
	// caps.
	CodeIdempotencyStoreFull errcode.Code = "idempotency_store_full"
	// CodeIdempotencyCredentialChanged answers a key whose record another
	// credential holds.
	CodeIdempotencyCredentialChanged errcode.Code = "idempotency_credential_changed" //nolint:gosec // G101: a wire code, not a credential
	// CodeUpgradeRequired answers a client below the release the table
	// requires, or one sending no Client-Version where the floor requires
	// it.
	CodeUpgradeRequired errcode.Code = "upgrade_required"
	// CodeHeldLimit answers a row that is held, a Held, Stream or Socket one,
	// past the cap of the hold or of the guard.
	CodeHeldLimit errcode.Code = "held_limit"
	// CodePersonRequired answers an API key on an action only a signed-in
	// session may take.
	CodePersonRequired errcode.Code = "person_required"
	// CodeStoreUnavailable is a handler's answer when its data store could
	// not begin its first transaction.
	CodeStoreUnavailable errcode.Code = "store_unavailable"
	// CodeStoreFull is a handler's answer when its data store has no room for
	// the save.
	CodeStoreFull errcode.Code = "store_full"
	// CodeStoreDamaged is a handler's answer when its data store cannot be
	// read, so only a backup helps.
	CodeStoreDamaged errcode.Code = "store_damaged"
	// CodeStoreSavesFailing is a handler's answer when its data store cannot
	// write: the disk is failing, gone or read-only, or the folder is closed to it.
	CodeStoreSavesFailing errcode.Code = "store_saves_failing"
	// CodeAccountsUnavailable answers while the account store is not open.
	CodeAccountsUnavailable errcode.Code = "accounts_unavailable"
	// CodeSealingKeyUnavailable answers a row that seals while the sealing
	// key has not loaded.
	CodeSealingKeyUnavailable errcode.Code = "sealing_key_unavailable"
	// CodeWebsocketRequired answers a request to a Socket row that asks for no
	// WebSocket.
	CodeWebsocketRequired errcode.Code = "websocket_required"
	// CodeHTTP11Required answers a Raw row reached over a protocol that
	// cannot carry its answer.
	CodeHTTP11Required errcode.Code = "http11_required"
	// CodeOutcomeUnknown answers a Keyed run whose result could not be
	// settled, so it may have run.
	CodeOutcomeUnknown errcode.Code = "outcome_unknown"
	// CodeInternalNotRun answers a server failure before the handler ran.
	CodeInternalNotRun errcode.Code = "internal_not_run"
	// CodeAccountMismatch answers a request made as an account other than the
	// one signed in now.
	CodeAccountMismatch errcode.Code = "account_mismatch"
	// CodeInvalidBody answers a body its row's types refuse, naming the
	// fields; a row listing it may answer it from its handler.
	CodeInvalidBody errcode.Code = "invalid_body"
	// CodeInvalidPath answers a path value outside its type.
	CodeInvalidPath errcode.Code = "invalid_path"
	// CodeActionUnresolved answers a press on an object whose earlier outside
	// act has not settled; its detail is an ActionUnresolved.
	CodeActionUnresolved errcode.Code = "action_unresolved"
)

// httpserver's codes, which NewCatalog holds with httpserver.CodeSpecs'
// entries.
const (
	// CodeInternalError answers a failure that may follow a handler's act.
	CodeInternalError errcode.Code = "internal_error"
	// CodeNotFound answers a path no route serves.
	CodeNotFound errcode.Code = "not_found"
	// CodeMethodNotAllowed answers a method the route does not take.
	CodeMethodNotAllowed errcode.Code = "method_not_allowed"
	// CodeBadRequest answers httpserver.DecodeBody's refusal.
	CodeBadRequest errcode.Code = "bad_request"
	// CodeHostNotAllowed answers a host name outside the server's list.
	CodeHostNotAllowed errcode.Code = "host_not_allowed"
	// CodeLoopbackOnly answers a loopback-only route reached from another
	// host.
	CodeLoopbackOnly errcode.Code = "loopback_only"
	// CodeRateLimited answers a request over its rate, an API key's included.
	CodeRateLimited errcode.Code = "rate_limited"
	// CodeTooManyAuthFailures answers a client past its failed-credential
	// limit.
	CodeTooManyAuthFailures errcode.Code = "too_many_auth_failures"
	// CodeCrossOriginRefused answers a gate's refusal of a write that does not
	// prove it came from the app's own origin.
	CodeCrossOriginRefused errcode.Code = "cross_origin_refused"
	// CodeAuthHTTPSRequired answers a credential sent over plain HTTP.
	CodeAuthHTTPSRequired errcode.Code = "auth_https_required"
	// CodeForwardedProtoRequired answers a proxied request without one
	// X-Forwarded-Proto.
	CodeForwardedProtoRequired errcode.Code = "forwarded_proto_required"
	// CodeNonCanonicalPath answers httpserver's CanonicalPaths refusal of a
	// path the router would not serve as written (see CanonicalPaths): one
	// ServeMux would clean, or with a segment that percent-decodes to "." or
	// "..", or holds a percent-encoded "/" or "\".
	CodeNonCanonicalPath errcode.Code = "non_canonical_path"
	// CodeTimeout answers a route past its timeout; it may have run.
	CodeTimeout errcode.Code = "timeout"
	// CodePreconditionFailed answers a static file request whose If-Match
	// tag the file has moved past.
	CodePreconditionFailed errcode.Code = "precondition_failed"
	// CodeUIUnbuilt answers the web UI's routes in a build without it.
	CodeUIUnbuilt errcode.Code = "ui_unbuilt"
)

const (
	internalMessage = "internal error"
	notRunMessage   = "the server failed before running the request"
)

// libraryCodes are the codes httpwire's own layers answer, each with its
// default remediation. NoEffect says no answer path of the code had an
// effect; it describes the attempt, never the key's slot.
var libraryCodes = map[errcode.Code]errcode.Spec{
	CodeBadBody:                      {Status: http.StatusBadRequest, Remediation: "Fix the request body as the fields describe, then resend it.", NoEffect: true},
	CodeBadQuery:                     {Status: http.StatusBadRequest, Remediation: "Fix the query parameters as the fields describe, then resend the request.", NoEffect: true},
	CodeBadHeader:                    {Status: http.StatusBadRequest, Remediation: "Fix the request headers, then send the request again.", NoEffect: true},
	CodeBodyTooLarge:                 {Status: http.StatusRequestEntityTooLarge, Remediation: "Send a smaller request body.", NoEffect: true},
	CodeUploadOverCap:                {Status: http.StatusRequestEntityTooLarge, Remediation: "The body went over its cap while the request ran, so part of it may have taken effect. Read the result, then send a smaller body."},
	CodeUnsupportedMediaType:         {Status: http.StatusUnsupportedMediaType, Remediation: "Send the body as JSON, with Content-Type: application/json.", NoEffect: true},
	CodeCursorInvalid:                {Status: http.StatusBadRequest, Remediation: "Read the list again from its first page, without a cursor.", NoEffect: true},
	CodeIfMatchRequired:              {Status: http.StatusPreconditionRequired, Remediation: "Read the row, then resend with If-Match set to the tag the read returned.", NoEffect: true},
	CodeIfMatchInvalid:               {Status: http.StatusBadRequest, Remediation: "Send If-Match as the quoted tag a read of the row returned.", NoEffect: true},
	CodeStaleVersion:                 {Status: http.StatusPreconditionFailed, Remediation: "Read the row again, reapply the change, and resend with the new tag.", NoEffect: true},
	CodeWireMismatch:                 {Status: http.StatusConflict, Remediation: "Reload the page, or update the program: it was built for a version of the API this server does not have.", NoEffect: true},
	CodeIdempotencyKeyInvalid:        {Status: http.StatusBadRequest, Remediation: `Send the key as a quoted string: Idempotency-Key: "<key>".`, NoEffect: true},
	CodeIdempotencyKeyRequired:       {Status: http.StatusBadRequest, Remediation: `Resend with an Idempotency-Key header: Idempotency-Key: "<key>".`, NoEffect: true},
	CodeIdempotencyKeyUnsupported:    {Status: http.StatusBadRequest, Remediation: "Resend without the Idempotency-Key header; this endpoint does not take one.", NoEffect: true},
	CodeIdempotencyKeyReused:         {Status: http.StatusUnprocessableEntity, Remediation: "This key was used for a different request, or by this program before it was updated. Read what the first request did; then correct the request and resend it under its own key, or use a new key only for a different action.", NoEffect: true},
	CodeIdempotencyInFlight:          {Status: http.StatusConflict, Remediation: "Wait, then resend with the same Idempotency-Key to get the first request's answer.", NoEffect: true},
	CodeIdempotencyStoreFull:         {Status: http.StatusServiceUnavailable, Remediation: "Retry after earlier requests on this account finish.", NoEffect: true},
	CodeUpgradeRequired:              {Status: http.StatusBadRequest, Remediation: "Install the client release the message names.", NoEffect: true},
	CodeHeldLimit:                    {Status: http.StatusTooManyRequests, Remediation: "Wait for an open request or stream to end, then retry.", NoEffect: true},
	CodePersonRequired:               {Status: http.StatusForbidden, Remediation: "Do this from a signed-in session. An API key cannot, unless the message says that it needs a right for it.", NoEffect: true},
	CodeStoreUnavailable:             {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's data store to open, then retry. If it stays closed, the server's status or its log says what is wrong.", NoEffect: true},
	CodeStoreFull:                    {Status: http.StatusInsufficientStorage, Remediation: "The disk with the server's data is full. Free some space on it, then send the request again.", NoEffect: true},
	CodeStoreDamaged:                 {Status: http.StatusServiceUnavailable, Remediation: "The server cannot read its data. Restore a backup, then send the request again.", NoEffect: true},
	CodeStoreSavesFailing:            {Status: http.StatusServiceUnavailable, Remediation: "The server cannot write its data. Check that the disk is connected and not failing, and that the server may write to the folder with its data. Put that right, then send the request again. If the error stays, restart the server.", NoEffect: true},
	CodeAccountsUnavailable:          {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's account store to open, then retry. If it stays closed, the server's status or its log says what is wrong.", NoEffect: true},
	CodeSealingKeyUnavailable:        {Status: http.StatusServiceUnavailable, Remediation: "Wait for the server's sealing key to load, then retry. If it does not load, the server's status or its log says what is wrong.", NoEffect: true},
	CodeWebsocketRequired:            {Status: http.StatusUpgradeRequired, Remediation: "Open a WebSocket at this address, over HTTP/1.1.", NoEffect: true},
	CodeHTTP11Required:               {Status: http.StatusUpgradeRequired, Remediation: "Retry over HTTP/1.1 or HTTP/2.", NoEffect: true},
	CodeOutcomeUnknown:               {Status: http.StatusBadGateway, Remediation: "The request may have run. Read its result before you send it again."},
	CodeIdempotencyCredentialChanged: {Status: http.StatusConflict, Remediation: "This key's request was made under an earlier sign-in and was answered there. Check whether the action happened before doing it again.", NoEffect: true},
	CodeInternalNotRun:               {Status: http.StatusInternalServerError, Remediation: "The server failed before running the request, and nothing ran. Retry it; if it fails again, report its request id.", NoEffect: true},
	CodeAccountMismatch:              {Status: http.StatusConflict, Remediation: "Another account is signed in on this server now; reload, then act again as that account or sign in again.", NoEffect: true},
	CodeInvalidBody:                  {Status: http.StatusBadRequest, Remediation: "Fix the fields the error names, then send the request again.", NoEffect: true},
	CodeInvalidPath:                  {Status: http.StatusNotFound, Remediation: "Check the path's values; nothing is served at them.", NoEffect: true},
	CodeActionUnresolved:             {Status: http.StatusConflict, Remediation: "An earlier action on this object has not settled. Read the action the detail names, then act again once it settles.", NoEffect: true},
}

// preLookupCodes are httpwire's codes answered before the binder reads an
// idempotency slot, so they report nothing about it: the chain's checks,
// the wire stage's readers and the binder's answers that report no read.
// The typed stage, the key-state codes and the codes answering for a run
// are not, since each reports what a slot or a run established.
var preLookupCodes = []errcode.Code{
	CodeUpgradeRequired, CodeAccountMismatch, CodeWireMismatch, CodeAccountsUnavailable, CodeHeldLimit, CodePersonRequired,
	CodeUnsupportedMediaType, CodeCursorInvalid, CodeIfMatchRequired, CodeIfMatchInvalid, CodeIdempotencyKeyInvalid, CodeIdempotencyKeyRequired, CodeIdempotencyKeyUnsupported,
	CodeBadBody, CodeBodyTooLarge, CodeInternalNotRun, CodeIdempotencyStoreFull, CodeSealingKeyUnavailable, CodeHTTP11Required, CodeWebsocketRequired,
}

// libraryDelays are the default waits of the built-in retryable 503s and
// 429s.
var libraryDelays = map[errcode.Code]time.Duration{
	CodeStoreUnavailable: 5 * time.Second, CodeAccountsUnavailable: 5 * time.Second, CodeSealingKeyUnavailable: 5 * time.Second, CodeIdempotencyStoreFull: time.Minute,
	CodeHeldLimit: time.Second, CodeRateLimited: time.Second, CodeTooManyAuthFailures: time.Minute,
}

var libraryDetails = map[errcode.Code]reflect.Type{CodeActionUnresolved: reflect.TypeFor[ActionUnresolved]()}

// preRouteCodes are httpserver's list of the codes its whole-listener gates
// answer before any route, at their defaults: each is PreLookup and in
// every row's union.
var preRouteCodes = httpserver.PreRouteCodes()

// serverPreLookup is Spec.PreLookup for each code of httpserver.CodeSpecs
// outside preRouteCodes.
var serverPreLookup = map[errcode.Code]bool{
	CodeMethodNotAllowed: false, CodeNotFound: false, CodeRateLimited: true, CodeTooManyAuthFailures: true,
	CodeBadRequest: false, CodeInternalError: false, CodePreconditionFailed: false, CodeTimeout: false, CodeUIUnbuilt: false,
}

// Spec is one code's catalog entry. PreLookup marks a code answered before
// the binder reads a Keyed row's idempotency slot, as every code a Guard
// declares must be. NoEffect marks a code every path of which leaves the
// app's state and the caller's retry eligibility unchanged; it is set on
// its own, a PreLookup code's too. Detail, when set, is the struct type an
// Error answering the code may carry as its Detail. RetryAfter is the
// code's default wait (docs/binder.md "Answers and errors").
//
// Finding marks a code that is never an answer itself: it stands at a field of
// a refused request, or among the warnings of a check. Such a Spec has a
// Remediation and nothing else.
type Spec struct {
	Detail      reflect.Type
	Remediation string
	RetryAfter  time.Duration
	Status      int
	NoEffect    bool
	PreLookup   bool
	Finding     bool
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

// NewCatalog returns httpwire's and httpserver's codes plus sets (each
// library's and the app's own), each giving codes and new words or a detail
// type for a built-in one. It refuses, all in one error, a code two sets
// give, a code outside the grammar, a status outside 400 to 599, a
// remediation empty, over 4 KiB or not one line of valid UTF-8, a Detail
// that is no struct or sits on internal_error, a RetryAfter under a second
// or off a 429 and a NoEffect 503, a 429 of the sets' own with none, a Finding
// with anything but a remediation, and a built-in code given other flags,
// status, delay or detail type.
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
	switch {
	case ok:
		s.RetryAfter = have.RetryAfter
		s.Detail = cmp.Or(s.Detail, have.Detail)
	case s.Status == http.StatusTooManyRequests && s.RetryAfter == 0:
		return fmt.Errorf("httpwire: code %q: a 429 needs a RetryAfter, the wait an answer gives when its Error gives none", code)
	}
	c.specs[code] = s
	return nil
}

// PlainSpecs lifts a code set of a library below httpwire into one of
// NewCatalog's sets: each entry keeps its Status, Remediation and NoEffect,
// with no Detail or RetryAfter, and PreLookup on a built-in code that has
// it, so a set may re-word any built-in code, such as httpserver's
// HostRefusalSpecs, and NewCatalog names a changed flag as the built-in's.
// The map is the caller's own.
func PlainSpecs(set map[errcode.Code]errcode.Spec) map[errcode.Code]Spec {
	out := make(map[errcode.Code]Spec, len(set))
	for code, s := range set {
		out[code] = Spec{Status: s.Status, Remediation: s.Remediation, NoEffect: s.NoEffect, PreLookup: builtinPreLookup(code)}
	}
	return out
}

func builtinPreLookup(code errcode.Code) bool {
	return serverPreLookup[code] || slices.Contains(preRouteCodes, code) || slices.Contains(preLookupCodes, code)
}

func builtinSpecs() map[errcode.Code]Spec {
	out := PlainSpecs(libraryCodes)
	maps.Copy(out, PlainSpecs(httpserver.CodeSpecs()))
	for code, s := range out {
		s.RetryAfter = libraryDelays[code]
		s.Detail = libraryDetails[code]
		out[code] = s
	}
	internal := out[CodeInternalError]
	internal.Remediation = internalRemediation
	out[CodeInternalError] = internal
	return out
}

// internalRemediation replaces httpserver's words: inside an API an
// internal_error can follow a handler that acted, so a plain retry could
// repeat the action.
const internalRemediation = "The request may have run: check its result before sending it again; if it fails again, report its request id."

// PreLookup reports whether code is answered before the binder reads a
// Keyed row's idempotency slot, so it says nothing about the slot: a
// document publishes it as pre_lookup. What its answer paths did is
// NoEffect's.
func (c *Catalog) PreLookup(code errcode.Code) bool {
	return c.specs[code].PreLookup
}

// mayHaveActed reports whether a refusal with code may have acted before
// it was answered: c does not hold code with NoEffect, a code c does not hold
// at all included. No code and a bare internal_error stand for no refusal, so
// they answer false.
func (c *Catalog) mayHaveActed(code errcode.Code) bool {
	return code != "" && code != CodeInternalError && !c.specs[code].NoEffect
}

// Detail returns code's Spec.Detail.
func (c *Catalog) Detail(code errcode.Code) (reflect.Type, bool) {
	t := c.specs[code].Detail
	return t, t != nil
}

// Lookup returns code's status and remediation. ok is false for a code that is
// no answer, a [Spec.Finding] included.
func (c *Catalog) Lookup(code errcode.Code) (spec errcode.Spec, ok bool) {
	s, ok := c.specs[code]
	return errcode.Spec{Status: s.Status, Remediation: s.Remediation, NoEffect: s.NoEffect}, ok && !s.Finding
}

// Finding returns the remediation of a code that is a [Spec.Finding].
func (c *Catalog) Finding(code errcode.Code) (remediation string, ok bool) {
	if c == nil || !c.specs[code].Finding {
		return "", false
	}
	return c.specs[code].Remediation, true
}

func checkSpec(code errcode.Code, s Spec) error {
	if !isCode(string(code)) || len(code) > maxEnvelopeString {
		return fmt.Errorf("httpwire: %q is not a code: one or more of a-z, 0-9 and _", textsafe.SanitizeSingleLineBounded(string(code), maxReason))
	}
	switch {
	case code == httpserver.InvalidErrorCode:
		return fmt.Errorf("httpwire: %q is httpserver's substitute for a malformed code", code)
	case s.Finding && s != (Spec{Finding: true, Remediation: s.Remediation}):
		return fmt.Errorf("httpwire: code %q: a Finding is never an answer, so it has a Remediation and nothing else", code)
	case s.Finding:
	case s.Status < 400 || s.Status > 599:
		return fmt.Errorf("httpwire: code %q: status %d is not an error status", code, s.Status)
	case s.Detail != nil && s.Detail.Kind() != reflect.Struct:
		return fmt.Errorf("httpwire: code %q: detail type %s is not a struct", code, s.Detail)
	case s.Detail != nil && code == CodeInternalError:
		return fmt.Errorf("httpwire: code %q carries no detail", code)
	}
	if err := checkLine("remediation", s.Remediation); err != nil {
		return fmt.Errorf("httpwire: code %q: %w", code, err)
	}
	return cmp.Or(checkDetail(code, s.Detail), checkDelay(code, s))
}

func checkDetail(code errcode.Code, t reflect.Type) error {
	if t == nil {
		return nil
	}
	if ps := answerProblems(t, newVisits()); len(ps) > 0 {
		return fmt.Errorf("httpwire: code %q: detail: %s", code, ps[0])
	}
	if holdsOffers(t) {
		return fmt.Errorf("httpwire: code %q: detail type %s holds an httpwire.Offers, which only a success carries", code, t)
	}
	return nil
}

func checkDelay(code errcode.Code, s Spec) error {
	switch {
	case s.RetryAfter == 0:
		return nil
	case s.Status != http.StatusTooManyRequests && (s.Status != http.StatusServiceUnavailable || !s.NoEffect):
		return fmt.Errorf("httpwire: code %q: a RetryAfter is the default wait of a 429 or a NoEffect 503 only", code)
	case s.RetryAfter < time.Second:
		return fmt.Errorf("httpwire: code %q: RetryAfter %v is under a second, Retry-After's unit", code, s.RetryAfter)
	}
	return nil
}

// checkLine refuses s, an envelope's what written as given, unless it is
// one line of valid UTF-8 within the envelope's string bound.
func checkLine(what, s string) error {
	switch {
	case s == "":
		return fmt.Errorf("empty %s", what)
	case len(s) > maxEnvelopeString:
		return fmt.Errorf("%s of %d bytes, over %d", what, len(s), maxEnvelopeString)
	case !utf8.ValidString(s):
		return fmt.Errorf("%s is not valid UTF-8", what)
	case strings.ContainsFunc(s, textsafe.IsUnsafeSingleLine):
		return fmt.Errorf("%s holds a line break or a control character", what)
	}
	return nil
}

// WriteError answers e as the error envelope, taking w's header over, with
// no trailer: an accepted refusal at its code's status (docs/binder.md
// "Answers and errors" says what the writer accepts and what replaces the
// rest). r may be nil. Inside an API, pass the API's writer or one that
// unwraps to it, else the row's request as r: the API's own catalog then
// judges and words e, whichever catalog it is written through, and a refusal
// the binder issued is written from the binder's copy.
func (c *Catalog) WriteError(w http.ResponseWriter, r *http.Request, e *Error) {
	e, _, _ = markFor(w, r).resolve(e)
	var refused errcode.Code
	if e != nil {
		refused = e.Code
	}
	c.writeError(w, r, e, refused)
}

// writeError is WriteError for a refusal with code refused (failBefore).
func (c *Catalog) writeError(w http.ResponseWriter, r *http.Request, e *Error, refused errcode.Code) {
	m := markFor(w, r)
	if m != nil {
		c = m.catalog
	}
	e, issued, decided := m.resolve(e)
	// The row's request holds the id; the caller's r, which may carry the
	// Guard's admitted values, keeps the log lines.
	row, ep := m.route()
	r = cmp.Or(r, row)
	row = cmp.Or(row, r)
	h := w.Header()
	takeOver(h)
	env := c.envelope(r, ep, e, requestID(row, h))
	if code := c.answerCode(r, m, &env, refused, issued && env.Code == e.Code); code != env.Code {
		env = c.failure(code, env.RequestID)
	}
	status := c.specs[env.Code].Status
	m.mark(h, markedRefusal{owed: m.owed(r, status, env.Code, e, decided), code: env.Code, status: status})
	// Inside an API its writer names the refusal it sends, read from this
	// mark, on the access line (send); outside one it is named here.
	if m == nil {
		logCode(row, env.Code)
	}
	// The header says the wait that the envelope says, or none.
	wait := ""
	if env.RetryAfterMS > 0 {
		wait = strconv.FormatInt((env.RetryAfterMS+999)/1000, 10)
	}
	fs := []fieldValue{{headerContentType, mediaJSON}, {headerContentTypeOptions, nosniff}, {httpserver.HeaderRequestID, env.RequestID}, {"Cache-Control", "no-store"}, {headerRetryAfter, wait}}
	if env.Code != refused {
		// The challenge was the refusal's that this one replaces.
		fs = append(fs, fieldValue{headerChallenge, ""})
	}
	if m == nil && closesAfter(r, status) {
		fs = append(fs, fieldValue{headerConnection, "close"})
	}
	put(h, fs...)
	// Outside an API no row writer sends the answer, so its trailers go
	// here, as the row writer drops them.
	dropTrailers(h)
	httpserver.WriteJSONStatus(w, status, env)
}

// answerCode is the code env's refusal, written for a refusal with code
// refused, is answered with: env's own, its fields cut to fit, or the
// failure that takes its place. issued says that the binder issued it under
// that code.
func (c *Catalog) answerCode(r *http.Request, m *handlerMark, env *Envelope, refused errcode.Code, issued bool) errcode.Code {
	code := env.Code
	switch {
	case m.unchallenged(c.specs[code].Status):
		logError(r, nameUnchallenged, "detail", textUnchallenged, "code", code)
		code = CodeInternalError
	case m.mayHaveRun(c, code, issued):
		logError(r, "httpwire.handler.code_reserved", "detail", "The handler refused with a code that is answered only before a handler runs, so the answer became internal_error: refuse with a code of your own that the Codes of the row list.", "code", code)
		code = CodeInternalError
	case !fit(r, env):
		code = CodeInternalError
	}
	return m.failBefore(r, c, refused, code)
}

// failure is the envelope of internal_error or internal_not_run, in
// httpwire's words alone.
func (c *Catalog) failure(code errcode.Code, id string) Envelope {
	message := internalMessage
	if code == CodeInternalNotRun {
		message = notRunMessage
	}
	return Envelope{Code: code, Message: message, Remediation: c.specs[code].Remediation, RequestID: id}
}

// markFor is the mark of the request a refusal written through w for r
// answers: the one the API's writer w is or unwraps to holds, else r's.
func markFor(w http.ResponseWriter, r *http.Request) *handlerMark {
	if aw := rowWriter(w); aw != nil {
		return aw.mark
	}
	return markOf(r)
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
	if _, ok := c.specs[code]; ok {
		return []any{attrCode, code}
	}
	return []any{"code_bytes", len(code)}
}

// fit cuts env to MaxEnvelopeBytes encoded, as WriteJSONStatus encodes it
// with its newline: its fields halved until it fits. It answers false for
// one that does not fit without any.
func fit(r *http.Request, env *Envelope) bool {
	had := len(env.Fields)
	for {
		b, err := json.Marshal(env)
		switch {
		case err == nil && len(b) < MaxEnvelopeBytes:
			if len(env.Fields) < had {
				logError(r, "httpwire.envelope.fields_cut", "detail", "A refusal was over MaxEnvelopeBytes, so fields were left out from the end: kept says how many are left.", "code", env.Code, "fields", had, "kept", len(env.Fields))
			}
			return true
		case len(env.Fields) > 0:
			env.Fields = env.Fields[:len(env.Fields)/2]
		default:
			logError(r, "httpwire.envelope.too_large", "detail", "A refusal is over MaxEnvelopeBytes also without its fields, so it was not sent: make its Detail smaller.", "code", env.Code, "fields", had)
			return false
		}
	}
}

// envelope is e as written for row ep, nil outside an API, whose union a
// field's code may come from: internal_error, logged, for one it cannot write.
func (c *Catalog) envelope(r *http.Request, ep *Endpoint, e *Error, id string) Envelope {
	if e == nil {
		logError(r, "httpwire.refusal.nil", "detail", "A nil *httpwire.Error was given as a refusal, so it was not sent.")
		return c.failure(CodeInternalError, id)
	}
	spec, ok := c.Lookup(e.Code)
	if !ok {
		logError(r, "httpwire.refusal.code_unknown", append([]any{attrDetail, "A refusal has a code that the catalog does not hold or that is a Finding, so it was not sent: refuse with a code that you gave to NewCatalog with a Status or that httpwire brings."}, c.codeAttr(e.Code)...)...)
		return c.failure(CodeInternalError, id)
	}
	detail, problem := c.encodeDetail(e)
	if problem != "" {
		logError(r, "httpwire.refusal.detail_invalid", "detail", "The Detail of a refusal cannot be written, is not what its code declares or breaks a limit, so the refusal was not sent: problem gives the cause.", "code", e.Code, "problem", problem)
		return c.failure(CodeInternalError, id)
	}
	fields, ok := c.fieldsOf(r, ep, e)
	if !ok || e.Code == CodeInternalError {
		return c.failure(CodeInternalError, id)
	}
	env := Envelope{
		Code: e.Code, Message: boundText(e.Message), Remediation: cmp.Or(e.remediation, spec.Remediation), RequestID: id,
		Reason: reasonOf(r, e), Fields: fields, Detail: detail,
	}
	if wait := c.waitOf(r, e); wait > 0 {
		env.RetryAfterMS = ceilDiv(wait, time.Millisecond)
	}
	env.Upstream = upstreamOf(r, e)
	return env
}

// waitOf is the wait e's answer carries: e's own when positive, else its
// code's default (Spec.RetryAfter), which may be none.
func (c *Catalog) waitOf(r *http.Request, e *Error) time.Duration {
	if e.RetryAfter < 0 {
		logError(r, "httpwire.refusal.wait_negative", "detail", "The RetryAfter of a refusal is negative, so the default of its code counts, if it has one.", "code", e.Code)
		return c.specs[e.Code].RetryAfter
	}
	return cmp.Or(e.RetryAfter, c.specs[e.Code].RetryAfter)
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
	var buf bytes.Buffer
	err := jsonv2.MarshalWrite(&buf, e.Detail, answerOptions)
	b := buf.Bytes()
	if err != nil {
		return nil, fmt.Sprintf("the detail does not encode (%T)", err)
	}
	return boundDetail(b, false)
}

func reasonOf(r *http.Request, e *Error) string {
	if e.Reason == "" || isCode(e.Reason) && len(e.Reason) <= maxReason {
		return e.Reason
	}
	logError(r, "httpwire.refusal.reason_dropped", "detail", "The Reason of a refusal is no word like disk_full or is over 64 bytes, so it was left out.", "code", e.Code, "reason_bytes", len(e.Reason))
	return ""
}

// fieldsOf words e's first maxFields fields, or answers false after logging
// the first field errcode refuses, whose path is over the envelope's string
// bound, or whose code is neither one of FieldCodes nor in ep's union or its
// Findings. A log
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
			logError(r, "httpwire.refusal.field_invalid", append(args, "detail", "A field of a refusal breaks the rules of errcode, so the refusal was not sent: field says which one, counted from 0.", "problem", "invalid")...)
			return nil, false
		case len(f.Path) > maxEnvelopeString:
			logError(r, "httpwire.refusal.field_path_too_long", append(args, "detail", "The path of a field in a refusal is over 4096 bytes, so the refusal was not sent: field says which one, counted from 0.", "problem", "path over 4096 bytes")...)
			return nil, false
		}
		message, ok := c.fieldMessage(ep, f.Code)
		if !ok {
			fieldCode := []any{"field_code_bytes", len(f.Code)}
			if _, listed := c.specs[f.Code]; listed {
				fieldCode = []any{"field_code", f.Code}
			}
			logError(r, "httpwire.refusal.field_code_undeclared", append(append(args, "detail", "A field of a refusal has a code that may not stand there, so the refusal was not sent: use a field code of errcode, or a code that the catalog holds and the row lists."), fieldCode...)...)
			return nil, false
		}
		if len(out) < maxFields {
			out = append(out, EnvelopeField{Path: f.Path, Code: f.Code, Message: message, Range: envelopeRange(f.Range)})
		}
	}
	return out, true
}

// fieldMessage is what a field with code says on row ep. ok is false for a code
// that may not stand there.
func (c *Catalog) fieldMessage(ep *Endpoint, code errcode.Code) (message string, ok bool) {
	if message, ok = fixedMessage(code); ok {
		return message, true
	}
	if ep == nil || !slices.Contains(ep.Errors, code) && !slices.Contains(ep.Findings, code) {
		return "", false
	}
	s, ok := c.specs[code]
	return s.Remediation, ok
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
		logError(r, "httpwire.refusal.upstream_dropped", "detail", "The service named in Upstream is no word like tmdb_api or is over 4096 bytes, so Upstream was left out.", "code", e.Code, "service_bytes", len(e.Upstream.Service))
	}
	return out
}

// boundUpstream holds u to the envelope's rules: a status outside 100 to
// 599 left out. ok is false, and out nil, for a service outside the code
// grammar or over 4096 bytes.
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
	return out, true
}

// requestID is the id the request carries, else the one valid id h, a
// canonical map, already holds, since a writer before may have set one;
// else a fresh one, as it is when h holds two valid ids that differ, which
// leaves the request's id unknown.
func requestID(r *http.Request, h http.Header) string {
	if r != nil {
		if id := httpserver.RequestIDFromContext(r.Context()); httpserver.ValidRequestID(id) {
			return id
		}
	}
	id := ""
	for _, v := range h.Values(httpserver.HeaderRequestID) {
		switch {
		case !httpserver.ValidRequestID(v), v == id:
		case id != "":
			return httpserver.NewRequestID()
		default:
			id = v
		}
	}
	if id == "" {
		id = httpserver.NewRequestID()
	}
	return id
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

// withLogger sets l as r's logger; a nil l still shadows one an outer API
// set, so logErrorContext falls back to slog.Default().
func withLogger(r *http.Request, l *slog.Logger) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), loggerKey{}, l))
}

// logError writes a wiring bug's line to the WithLogger logger of the API
// serving r, else to slog's default logger as it is when the line is
// written. The logger rides r's context because one Catalog may serve
// several APIs, each with its own logger.
func logError(r *http.Request, name string, args ...any) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	logErrorContext(ctx, name, args...)
}

func logErrorContext(ctx context.Context, name string, args ...any) {
	l, _ := ctx.Value(loggerKey{}).(*slog.Logger)
	if l == nil {
		l = slog.Default()
	}
	l.ErrorContext(ctx, name, args...)
}
