package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Code names one reason for a refusal. A code says it all; the message is
// for a person reading the answer.
type Code struct {
	Name   string `json:"code"`
	Status int    `json:"status"`
	About  string `json:"about"`
	// Values are the names in Error.Detail with their types: string, integer,
	// number, boolean or time.
	Values map[string]string `json:"values,omitempty"`
}

// The codes the layer answers itself.
var (
	SignInNeeded      = Code{"sign_in_needed", 401, "Send a key or sign in.", nil}
	PermissionNeeded  = Code{"permission_needed", 403, "The key or person lacks the permission named in detail.permission.", map[string]string{"permission": "string"}}
	FreshSignInNeeded = Code{"fresh_sign_in_needed", 403, "Sign in again, then repeat.", nil}
	KeyInClear        = Code{"key_in_clear", 403, "This key is too powerful to be sent without encryption, and whoever listens could read it now: replace it, and use the https address.", nil}
	OtherSite         = Code{"other_site", 403, "A write with a cookie must come from the app's own page.", nil}
	NotFound          = Code{"not_found", 404, "Nothing is at this address.", nil}
	WrongMethod       = Code{"wrong_method", 405, "The Allow header names the methods this address takes.", nil}
	InvalidRequest    = Code{"invalid_request", 400, "Correct the parts named in fields.", nil}
	InvalidNext       = Code{"invalid_next", 400, "next belongs to another question. Start again without it.", nil}
	TooLarge          = Code{"too_large", 413, "Send a smaller body.", map[string]string{"max_bytes": "integer"}}
	WrongType         = Code{"wrong_content_type", 415, "Send application/json.", nil}
	TagNeeded         = Code{"tag_needed", 428, "Send If-Match with the ETag of your last read.", nil}
	TooSlow           = Code{"too_slow", 408, "The body took too long.", nil}
	Changed           = Code{"changed", 412, "It changed since you read it. Read again.", nil}
	TooManyWaiting    = Code{"too_many_waiting", 429, "End an open request first.", map[string]string{"max": "integer"}}
	Stopping          = Code{"stopping", 503, "The server restarts. Try again.", nil}
	OtherVersion      = Code{"other_version", 409, "The client needs another version of this API. detail names both.", map[string]string{"server": "string", "needed": "string"}}
	Internal          = Code{"internal_error", 500, "Look for the request_id in the app's log.", nil}
)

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

// Refuse makes a refusal of code; the message falls back to the code's own.
func Refuse(code Code, message string, args ...any) *Error {
	if message == "" {
		return &Error{Code: code, Message: code.About}
	}
	return &Error{Code: code, Message: fmt.Sprintf(message, args...)}
}

// declared reports whether the code names every value of the detail.
func (e *Error) declared() bool {
	for name := range e.Detail {
		if e.Code.Values[name] == "" {
			return false
		}
	}
	return true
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

func withID(r *http.Request) (*http.Request, string) {
	if id := requestID(r.Context()); id != "" {
		return r, id
	}
	id := rand.Text()
	return WithRequestID(r, id), id
}

func requestID(ctx context.Context) string { id, _ := ctx.Value(idKey{}).(string); return id }

// fail writes err. Anything but an *Error whose code the call lists is an
// internal error, whose text goes to the log and never out.
func (a *API) fail(w http.ResponseWriter, r *http.Request, c *Call, err error) {
	var e *Error
	if !errors.As(err, &e) || !a.mayAnswer(c, e.Code) || !e.declared() {
		name := ""
		if c != nil {
			name = c.Name
		}
		a.Log.ErrorContext(r.Context(), "call failed", "call", name, "request_id", requestID(r.Context()), "error", err)
		e = Refuse(Internal, "")
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((e.RetryAfter+time.Second-1)/time.Second)))
	}
	if e.Code.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	b, err := json.Marshal(envelope{e.Code.Name, e.Message, requestID(r.Context()), e.Fields, e.Detail, e.RetryAfter.Milliseconds()})
	if err != nil {
		a.Log.ErrorContext(r.Context(), "the detail of a refusal cannot be written", "code", e.Code.Name, "request_id", requestID(r.Context()))
		e = Refuse(Internal, "")
		b, _ = json.Marshal(envelope{Code: e.Code.Name, Message: e.Message, RequestID: requestID(r.Context())})
	}
	write(w, e.Code.Status, b)
}

func write(w http.ResponseWriter, status int, body []byte) {
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
