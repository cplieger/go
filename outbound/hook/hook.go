// Package hook sends a message to a chat, a phone or another program: one POST
// with JSON to an address somebody typed, in the form that service wants.
//
//	sender := hook.New("knell", nil)
//	way := hook.Way{Address: address, Key: key, Header: "Authorization: Bearer {key}", Body: `{"text": "{title}: {text}"}`}
//	if err := way.Check(); err != nil { ... } // a *FieldError: what to change, and in which field
//	err := sender.Send(ctx, &way, &hook.Message{Title: "Backup", Text: "It did not run last night."})
//
// It knows no service. What they want is written in [Ready], as texts a person
// can change. It keeps nothing and tries once; [Error.Again] says whether
// another try can help.
package hook

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/httpclient"
	"golang.org/x/net/http/httpguts"
)

// Way is where messages go, and in which form. {key} in its texts stands for
// Key, and in Body the names of a [Message] do for what it says.
type Way struct {
	// http or https. A secret, since many services put the key into it.
	Address masked.Secret
	Key     masked.Secret
	Header  string // one line such as "X-Gotify-Key: {key}", or empty
	Body    string // JSON
}

// Format shows nothing of it for any verb: a person can have written the key
// right into the header or the body.
func (Way) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[a way out]") }

// LogValue is the same for a log.
func (Way) LogValue() slog.Value { return slog.StringValue("[a way out]") }

// FieldError is what is wrong with a Way. Its text never shows what stands in the
// field.
type FieldError struct {
	Field string // address, key, header or body
	Code  string // for a page: malformed, unknown_name, fill_in, needed or not_used
	Why   string
}

func (f *FieldError) Error() string { return "hook: " + f.Field + ": " + f.Why }

const (
	inAddress = "address"
	inHeader  = "header"
	inBody    = "body"
	malformed = "malformed"

	bodyMost   = 8000
	fillIn     = "CHANGE-ME" // what a ready-made text leaves to the person
	inTheirWay = "Host Content-Length Content-Type Content-Encoding Transfer-Encoding Connection Upgrade Trailer Te User-Agent Accept-Encoding"
)

// Check says what a person must still change before anything is sent.
func (w *Way) Check() error {
	if _, err := w.address(); err != nil {
		return err
	}
	if _, _, err := w.header(); err != nil {
		return err
	}
	if len(w.Body) > bodyMost {
		return &FieldError{inBody, malformed, fmt.Sprintf("it is longer than %d characters", bodyMost)}
	}
	_, used, err := fill(w.Body, w.names(&Message{}))
	if err != nil {
		return err
	}
	path, _, _ := strings.Cut(w.Address.Reveal(), "#")
	used = used || strings.Contains(path+w.Header, keyName)
	for _, f := range [][2]string{{inAddress, w.Address.Reveal()}, {inHeader, w.Header}, {inBody, w.Body}} {
		if strings.Contains(f[1], fillIn) {
			return &FieldError{f[0], "fill_in", "it still holds " + fillIn}
		}
	}
	switch {
	case used && w.Key.IsZero():
		return &FieldError{"key", "needed", "{key} stands in the texts, and there is none"}
	case !used && !w.Key.IsZero():
		return &FieldError{"key", "not_used", "{key} stands nowhere, so the key would not be sent"}
	}
	return nil
}

// Host is the host of the address, to tell two ways apart on a page, or empty.
func (w *Way) Host() string {
	u, err := w.address()
	if err != nil {
		return ""
	}
	return u.Host
}

// Unencrypted reports whether what is sent crosses a network in the clear, as
// rest.Service.Unencrypted does.
func (w *Way) Unencrypted() bool {
	u, err := w.address()
	return err == nil && httpclient.Unencrypted(u)
}

func (w *Way) address() (*url.URL, error) {
	text := strings.TrimSpace(w.Address.Reveal())
	_, rest, _ := strings.Cut(text, "://")
	if host := rest[:min(len(rest), firstOf(rest, "/?#"))]; strings.Contains(host, keyName) {
		return nil, &FieldError{inAddress, malformed, "the key cannot be a part of the host"}
	}
	path, query, _ := strings.Cut(text, "?")
	text = strings.ReplaceAll(path, keyName, url.PathEscape(w.Key.Reveal())) + strings.TrimPrefix(text, path)
	if query != "" {
		text = strings.TrimSuffix(text, query) + strings.ReplaceAll(query, keyName, url.QueryEscape(w.Key.Reveal()))
	}
	u, err := url.Parse(text)
	switch {
	case err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "":
		return nil, &FieldError{inAddress, malformed, "it must begin with http:// or https:// and name a host"}
	case u.User != nil:
		return nil, &FieldError{inAddress, malformed, "a user and a password belong into the header"}
	}
	u.Fragment, u.RawFragment = "", ""
	return u, nil
}

func firstOf(s, chars string) int {
	if i := strings.IndexAny(s, chars); i >= 0 {
		return i
	}
	return len(s)
}

func (w *Way) header() (name, value string, err error) {
	if strings.TrimSpace(w.Header) == "" {
		return "", "", nil
	}
	name, value, found := strings.Cut(w.Header, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(strings.ReplaceAll(value, keyName, w.Key.Reveal()))
	switch {
	case !found || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value):
		return "", "", &FieldError{inHeader, malformed, `it must be one line such as "Authorization: Bearer {key}"`}
	case slices.Contains(strings.Fields(inTheirWay), http.CanonicalHeaderKey(name)):
		return "", "", &FieldError{inHeader, malformed, "this one is set by itself"}
	}
	return name, value, nil
}

// Sender sends messages of one app. It is safe for concurrent use.
type Sender struct {
	over  http.RoundTripper
	agent string
}

// New is a Sender for an app of this name, which is what the other side sees
// as User-Agent; some refuse a request without one. proxy may be nil.
func New(app string, proxy func(*http.Request) (*url.URL, error)) *Sender {
	t := httpclient.Transport(httpclient.WithProxy(proxy))
	t.DisableKeepAlives = true // messages are rare, and an open connection could still say something
	return &Sender{over: t, agent: app}
}

// Send sends m once. Its error is a *[FieldError] or an *[Error]; neither shows the
// address, the key or what the other side answered: whoever sets an address
// could else read with it what only this app reaches.
func (s *Sender) Send(ctx context.Context, w *Way, m *Message) error {
	if err := w.Check(); err != nil {
		return err
	}
	to, err := w.address()
	if err != nil {
		return err
	}
	name, value, err := w.header()
	if err != nil {
		return err
	}
	body, _, err := fill(w.Body, w.names(m))
	if err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to.String(), bytes.NewReader(body))
	if err != nil {
		return &FieldError{inAddress, malformed, "it is no address"}
	}
	req.GetBody = nil // net/http must not send it again by itself
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", s.agent)
	if name != "" {
		req.Header.Set(name, value)
	}
	// Not an http.Client: that would look at where a redirect leads. The answer
	// is closed unread, however long it would go on.
	resp, err := s.over.RoundTrip(req)
	if err != nil {
		return &Error{Code: Unreachable, Cause: httpclient.CauseOf(&url.Error{Op: "Post", Err: err})}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return &Error{Code: codeOf(resp.StatusCode), Status: resp.StatusCode, RetryAfter: httpclient.ParseRetryAfterResponse(resp)}
}

// Code says why nothing was taken.
type Code string

// The codes.
const (
	Unreachable Code = "unreachable" // no answer, see Error.Cause
	KeyRefused  Code = "key_refused" // 401, 403
	NotFound    Code = "not_found"   // 404, 410: the address is wrong, or was taken back
	TooMany     Code = "too_many"    // 429
	Refused     Code = "refused"     // another 4xx: the service does not like the text
	Elsewhere   Code = "elsewhere"   // 3xx: the address leads to another one, and is not followed
	TheirFault  Code = "their_fault" // 5xx, 408, or what is no answer to a message
)

// Values lists the codes.
func (Code) Values() []string {
	return []string{string(Unreachable), string(KeyRefused), string(NotFound), string(TooMany), string(Refused), string(Elsewhere), string(TheirFault)}
}

// Error is a message that was not taken.
type Error struct {
	Code       Code
	Status     int              // 0 without an answer
	Cause      httpclient.Cause // with Unreachable
	RetryAfter time.Duration    // how long the service asks to wait, 0 for nothing said
}

func (e *Error) Error() string {
	if e.Code == Unreachable {
		return "hook: no answer: " + e.Cause.String()
	}
	return fmt.Sprintf("hook: not taken: HTTP %d %s", e.Status, http.StatusText(e.Status))
}

// Again reports whether the same message may be taken later. After an answer
// that broke off it may arrive twice.
func (e *Error) Again() bool {
	return e.Code == Unreachable || e.Code == TooMany || e.Code == TheirFault
}

func codeOf(status int) Code {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return KeyRefused
	case status == http.StatusNotFound, status == http.StatusGone:
		return NotFound
	case status == http.StatusTooManyRequests:
		return TooMany
	case status == http.StatusRequestTimeout, status < 300, status >= 500:
		return TheirFault
	case status >= 400:
		return Refused
	}
	return Elsewhere
}
