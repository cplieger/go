package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"time"
)

// Code names one reason for a refusal. A code says it all; the message is
// for a person reading the answer.
type Code struct {
	Name   string `json:"code"`
	Status int    `json:"status"`
	About  string `json:"about"`
	// Values are the names in Error.Detail with their types: string, strings
	// (a list), integer, number, boolean or time.
	Values map[string]string `json:"values,omitempty"`
}

// The codes the layer answers itself.
var (
	SignInNeeded       = Code{"sign_in_needed", 401, "Send a key or sign in.", nil}
	PermissionNeeded   = Code{"permission_needed", 403, "This key or person lacks the permission in detail.permission. Its owner or an admin can give it.", map[string]string{"permission": kindString}}
	FreshSignInNeeded  = Code{"fresh_sign_in_needed", 403, "Sign in again, then repeat.", nil}
	codeOtherCaller    = Code{"other_caller", 409, "This was meant for somebody else, who is no longer the one signed in. Nothing was done. Load the page anew.", nil}
	OtherSite          = Code{"other_site", 403, "A write from a browser must come from the app's own page.", nil}
	codeNotFound       = Code{"not_found", 404, "Nothing is at this address.", nil}
	WrongMethod        = Code{"wrong_method", 405, "The Allow header names the methods this address takes.", nil}
	InvalidRequest     = Code{"invalid_request", 400, "Correct the parts named in fields.", nil}
	codeUpgradeNeeded  = Code{"upgrade_needed", 426, "Open this as a WebSocket, over HTTP/1.1.", nil}
	codeWrongRange     = Code{"wrong_range", 416, "The file has no such part. Ask without Range.", nil}
	InvalidNext        = Code{"invalid_next", 400, "next or after does not belong to this question. Start again without it.", nil}
	codeTooLarge       = Code{"too_large", 413, "Send a smaller body.", map[string]string{"max_bytes": kindInteger}}
	codeWrongType      = Code{"wrong_content_type", 415, "Send one of the content types in detail.accepted.", map[string]string{"accepted": kindString}}
	codeTagNeeded      = Code{"tag_needed", 428, "Send If-Match with the ETag of your last read.", nil}
	codeTooSlow        = Code{"too_slow", 408, "The body took too long.", nil}
	Changed            = Code{"changed", 412, "It changed since you read it. Read again.", nil}
	codeTooManyWaiting = Code{"too_many_waiting", 429, "End an open request first.", map[string]string{"max": kindInteger}}
	Stopping           = Code{"stopping", 503, "The server restarts. Try again.", nil}
	codeOtherVersion   = Code{"other_version", 409, "The client needs another version of this API. detail names both.", map[string]string{"server": kindString, "needed": kindString}}
	codeTookTooLong    = Code{"took_too_long", 504, "There was no answer in time. Ask again.", nil}
	Internal           = Code{"internal_error", 500, "Look for the request_id in the app's log.", nil}
)

// The refusals of what stands in front of every call (package serve).
var (
	EncryptionNeeded = Code{"encryption_needed", 403, "Use the https address of this app, at the port in detail.port.", map[string]string{"port": kindInteger}}
	HomeUnproven     = Code{"home_unproven", 403, "This server cannot see where the request comes from, so it takes no key without encryption. Use the https address, or let the container see its callers' real addresses (host network, or Docker's userland proxy switched off). A caller in a second Docker network is known once that network stands in the app's settings.", map[string]string{"port": kindInteger}}
	HostNotAllowed   = Code{"host_not_allowed", 403, "This app is not known under the name in the address. Add the name to its settings.", nil}
	ProxyMute        = Code{"forwarded_proto_required", 400, "The proxy in front must say in one X-Forwarded-Proto header how its client came.", nil}
	ProxyWrong       = Code{"proxy_secret_wrong", 403, "The proxy in front sent another secret than the app has in its settings. Both must be the same.", nil}
	CrookedPath      = Code{"non_canonical_path", 400, "Write the address without //, dots and an escaped slash.", nil}

	front = []Code{EncryptionNeeded, HomeUnproven, HostNotAllowed, ProxyMute, ProxyWrong, CrookedPath}
)

// common are the refusals of every call, also of an address without one.
var common = append([]Code{Internal, codeNotFound, WrongMethod, codeOtherVersion, InvalidRequest}, front...)

// Field is one part of a request that was refused, with the values that
// were allowed, so a page can say it in any language.
type Field struct {
	Path    string   `json:"path"`
	Code    string   `json:"code"`
	Min     *int64   `json:"min,omitempty"`
	Max     *int64   `json:"max,omitempty"`
	Allowed []string `json:"allowed,omitempty"`
}

// Error is a refusal. Every error answer has this form.
type Error struct {
	Code       Code
	Message    string
	Fields     []Field
	Detail     map[string]any
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Code.Name + ": " + e.Message }

// Faulty refuses a part of the request that only the handler can judge. path
// is as in every other fault: "sites[2].url" for a part of the body, else
// "query.sort", "path.id". code is a word of FieldCodes or Config.FieldCodes.
func Faulty(path, code string, allowed ...string) *Error {
	return &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: []Field{{Path: path, Code: code, Allowed: allowed}}}
}

// Refuse makes a refusal of code; the message falls back to the code's own.
func Refuse(code Code, message string) *Error {
	return &Error{Code: code, Message: cmp.Or(message, code.About)}
}

// refuseWith is a refusal that carries one of the values its code names.
func refuseWith(code Code, name string, value any) *Error {
	e := Refuse(code, "")
	e.Detail = map[string]any{name: value}
	return e
}

// declared reports whether the code names every value of the detail, and each
// is what it says.
func (e *Error) declared() bool {
	for name, v := range e.Detail {
		if is := valueTypes[e.Code.Values[name]]; is == nil || !is(reflect.ValueOf(v)) {
			return false
		}
	}
	return true
}

var valueTypes = map[string]func(reflect.Value) bool{
	kindString: func(v reflect.Value) bool { return v.Kind() == reflect.String },
	"strings": func(v reflect.Value) bool {
		return v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String
	},
	kindInteger: func(v reflect.Value) bool { return v.CanInt() || v.CanUint() },
	kindNumber:  func(v reflect.Value) bool { return v.CanInt() || v.CanUint() || v.CanFloat() },
	kindBoolean: func(v reflect.Value) bool { return v.Kind() == reflect.Bool },
	"time":      func(v reflect.Value) bool { return v.IsValid() && v.Type() == timeType },
}

type envelope struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id"`
	Fields    []Field        `json:"fields,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
	RetryMS   int64          `json:"retry_after_ms,omitempty"`
}

type idKey struct{}

// WithRequestID gives r the id its log lines already have, so that an answer
// names the same one. Without it every request gets a new id.
func WithRequestID(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), idKey{}, id))
}

// withID is r with an id, the one it has or a new one.
func withID(r *http.Request) (named *http.Request, id string) {
	if id = requestID(r.Context()); id != "" {
		return r, id
	}
	id = rand.Text()
	return WithRequestID(r, id), id
}

func requestID(ctx context.Context) string { return kept[string](ctx, idKey{}) }

// refusalOf is the refusal c may answer for err, or nil: then it is internal.
func (a *API) refusalOf(c *Call, err error) *Error {
	var e *Error
	for i := 0; !errors.As(err, &e) && i < len(a.Translate); i++ {
		if t := a.Translate[i](err); t != nil {
			err = t
		}
	}
	if e == nil || !mayAnswer(c, e.Code) || !e.declared() {
		return nil
	}
	return e
}

// fail writes err. Anything but an *Error whose code the call lists is an
// internal error, whose text goes to the log and never out.
func (a *API) fail(w http.ResponseWriter, r *http.Request, c *Call, err error) {
	e := a.refusalOf(c, err)
	if e == nil {
		name := ""
		if c != nil {
			name = c.Name
		}
		a.Log.ErrorContext(r.Context(), "call failed", "call", name, "request_id", requestID(r.Context()), "error", err)
		e = Refuse(Internal, "")
	}
	a.logRefusal(r, c, e)
	for _, name := range []string{"ETag", "Last-Modified", "Content-Disposition", "Content-Length", "Content-Encoding"} {
		w.Header().Del(name) // of the good answer that did not come about
	}
	w.Header().Set("Cache-Control", "no-store")
	wait := max(e.RetryAfter, 0) // e may be shared, so it stays as it is
	if wait == 0 && e.Code.Status == http.StatusTooManyRequests {
		wait = time.Second
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	}
	if e.Code.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	b, err := json.Marshal(envelope{e.Code.Name, e.Message, requestID(r.Context()), e.Fields[:min(len(e.Fields), maxFaults)], e.Detail, wait.Milliseconds()})
	if err != nil {
		a.Log.ErrorContext(r.Context(), "the detail of a refusal cannot be written", "code", e.Code.Name, "request_id", requestID(r.Context()))
		e = Refuse(Internal, "")
		b, _ = json.Marshal(envelope{Code: e.Code.Name, Message: e.Message, RequestID: requestID(r.Context())})
	}
	if asPage(r, c) {
		writePage(w, e.Code.Status, "'none'", "That did not work", e.Message, "")
		return
	}
	write(w, e.Code.Status, b)
}

// logRefusal tells the app's author of a word nobody can look up, and its
// admin who was refused for what they are or may.
func (a *API) logRefusal(r *http.Request, c *Call, e *Error) {
	for _, f := range e.Fields {
		if a.FieldCodes[f.Code] == "" {
			a.Log.WarnContext(r.Context(), "Config.FieldCodes does not name this word for a faulty field", "word", f.Code, "request_id", requestID(r.Context()))
		}
	}
	if c != nil && (e.Code.Status == http.StatusUnauthorized || e.Code.Status == http.StatusForbidden) {
		line := []any{"call", c.Name, "code", e.Code.Name, "request_id", requestID(r.Context())}
		if who := Caller(r.Context()); who != nil {
			line = append(line, "who", who.ID)
		}
		a.Log.InfoContext(r.Context(), "refused", line...)
	}
}

const mediaJSON = "application/json"

func write(w http.ResponseWriter, status int, body []byte) {
	if body != nil {
		w.Header().Set("Content-Type", mediaJSON)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
