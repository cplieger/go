// Package rest calls another program's JSON API, such as Plex's or Sonarr's:
//
//	plex, err := rest.New(address, client, func(r *http.Request) {
//		r.Header.Set("X-Plex-Token", token.Reveal())
//	})
//	err = plex.Do(ctx, rest.Request{Route: "/library/metadata/{id}", Path: []string{id}}, &answer)
//
// It puts the address together, tries a read again, limits the answer, and
// names the field that did not fit. No error holds the address, a value, the
// key or anything of the answer: the route stands in it as it is written.
package rest

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"path"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/outbound/httpclient"
)

var (
	// ErrAddress is an address [New] does not take. The text around it says
	// which rule it breaks and never repeats it.
	ErrAddress = errors.New("the address")
	// ErrNotSent is a failure before a byte of the request left, said only when
	// that is certain: no connection could be had, or package site held the
	// request back. After any other failure without a status the server may have
	// done what was asked. A transport of your own that holds something back says
	// so by an error with a method NotSent().
	ErrNotSent = errors.New("nothing was sent")
)

const (
	defaultMax = 10 << 20
	maxValues  = 5 << 20 // in one answer, more if its Max allows for more than 40 MiB
	maxSaid    = 4 << 10 // of a refusal
)

// Service is one server with a JSON API. It is safe for concurrent use once its
// fields are set.
type Service struct {
	reads *http.Client
	once  *http.Client
	sign  func(*http.Request)
	base  *url.URL

	// Max is the longest answer in bytes, 10 MiB unless it is changed here or
	// in the Request. A whole library in one answer, as Radarr sends it, can
	// take 64 MiB and more.
	Max int64
	// Retry changes how a read is tried again, three times unless it says so.
	Retry []httpclient.Option
}

// New is the server at address, which a person may have typed: http or https,
// and a path in front of every route if the server has one. sign puts the key
// on each request; nil if there is none. Of client everything counts but its rule
// for redirects: a read follows one below the service's own address, since Go
// would take the key along, and what goes once follows none, since it would go again. It
// must not try again by itself.
func New(address string, client *http.Client, sign func(*http.Request)) (*Service, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	broken := ""
	switch {
	case err != nil || u.Scheme != "http" && u.Scheme != "https":
		broken = "must begin with http:// or https://, such as http://192.0.2.10:8080"
	case u.Hostname() == "":
		broken = "names no host"
	case u.User != nil:
		broken = "must not hold a user or a password"
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		broken = "must end before a ? or #"
	}
	if broken != "" {
		return nil, fmt.Errorf("%w %s", ErrAddress, broken)
	}
	reads, once := *client, *client
	reads.CheckRedirect = within(u.JoinPath().Path)
	once.CheckRedirect = httpclient.RefuseAllRedirects
	if sign == nil {
		sign = func(*http.Request) {}
	}
	return &Service{reads: &reads, once: &once, sign: sign, base: u.JoinPath(), Max: defaultMax}, nil
}

// within follows a redirect only on the same server and below the service's own
// path: behind one proxy another path can be another app.
func within(own string) func(*http.Request, []*http.Request) error {
	same := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true))
	own = strings.TrimSuffix(own, "/") + "/"
	return func(req *http.Request, via []*http.Request) error {
		if err := same(req, via); err != nil {
			return err
		}
		if to := path.Clean("/" + req.URL.Path); !strings.HasPrefix(to+"/", own) {
			return &httpclient.RedirectRefusedError{Reason: httpclient.RedirectOtherOrigin}
		}
		return nil
	}
}

// InTheClear is what the log says once when [Service.Unencrypted] is true.
const InTheClear = "the key for this service crosses the network unencrypted; give its https address if it has one"

// Unencrypted reports whether the key crosses a network in the clear: http to
// anything but this machine or a container beside it.
func (s *Service) Unencrypted() bool {
	host := s.base.Hostname()
	if s.base.Scheme != "http" || host == "localhost" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.Unmap().IsLoopback()
	}
	return strings.Contains(host, ".")
}

// Request is one call.
type Request struct {
	Method string   // GET when empty
	Route  string   // from the service's own path on, such as "/api/v3/series/{id}"
	Path   []string // the values for the {...} of Route, in their order
	Query  url.Values
	Body   any   // url.Values are sent as a form, anything else as JSON; nil is none
	Max    int64 // the longest answer in bytes, that of the Service when 0
	// Once says that a GET changes something: neither this package nor Go's
	// own client sends it a second time. A POST, PUT or DELETE goes once
	// anyway.
	Once bool
}

// Do sends r and reads the answer into out: JSON, or the bytes as they came if
// out is a *[]byte; nil if none is wanted. Its errors are a *[RefusedError] for
// any status but 2xx, a *[httpclient.ResponseTooLargeError], an *[AnswerError],
// or what httpclient says of a failed connection, which is [ErrNotSent] if there
// was none. Each has the method and the route in front.
func (s *Service) Do(ctx context.Context, r Request, out any) error {
	if r.Method == "" {
		r.Method = http.MethodGet
	}
	address, err := s.address(r)
	if err != nil {
		return fmt.Errorf("%s %s: %w", r.Method, r.Route, &notSentError{err})
	}
	header := http.Header{"Accept": {"application/json"}}
	raw, asBytes := out.(*[]byte)
	if asBytes {
		header.Set("Accept", "*/*")
	}
	var body []byte
	switch b := r.Body.(type) {
	case nil:
	case url.Values:
		body = []byte(b.Encode())
		header.Set("Content-Type", "application/x-www-form-urlencoded")
	default:
		if body, err = json.Marshal(b); err != nil {
			return fmt.Errorf("%s %s: a %T cannot be written as JSON", r.Method, r.Route, b) // its own error can quote a value
		}
		header.Set("Content-Type", "application/json")
	}
	if r.Method != http.MethodGet {
		r.Once = true
	}
	tries := append([]httpclient.Option{httpclient.WithLabel(r.Method + " " + r.Route)}, s.Retry...)
	if r.Once {
		tries = append(tries, httpclient.WithMaxAttempts(1))
	}
	var w way
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { w.asked.Store(true) }, GotConn: func(httptrace.GotConnInfo) { w.sent.Store(true) },
	})
	answer, err := httpclient.Do(ctx, func(ctx context.Context) ([]byte, error) { return s.send(ctx, r, &w, address, header, body) }, tries...)
	switch {
	case err != nil && w.neverLeft(err):
		err = &notSentError{err}
	case err != nil || out == nil:
	case asBytes:
		*raw = answer
	default:
		err = decode(answer, out, max(maxValues, int(s.limit(r)/8)))
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", r.Method, r.Route, err)
	}
	return nil
}

// address fills the route's places and puts it behind the service's own path.
func (s *Service) address(r Request) (string, error) {
	var route strings.Builder
	rest, values := r.Route, r.Path
	for {
		before, after, found := strings.Cut(rest, "{")
		route.WriteString(before)
		if !found {
			break
		}
		_, rest, found = strings.Cut(after, "}")
		if !found || len(values) == 0 {
			return "", errors.New("the route and its values do not fit together")
		}
		if v := values[0]; v == "" || v == "." || v == ".." {
			return "", errors.New("a value cannot stand in an address")
		}
		route.WriteString(url.PathEscape(values[0]))
		values = values[1:]
	}
	if len(values) > 0 || !strings.HasPrefix(r.Route, "/") {
		return "", errors.New("the route and its values do not fit together")
	}
	if len(r.Query) > 0 {
		// A space as %20, which every server reads as one, and not as +, which
		// some take for a plus. Encode writes a real plus as %2B.
		route.WriteString("?" + strings.ReplaceAll(r.Query.Encode(), "+", "%20"))
	}
	return strings.TrimSuffix(s.base.String(), "/") + route.String(), nil
}

// limit is the longest answer to r, in bytes.
func (s *Service) limit(r Request) int64 {
	if r.Max > 0 {
		return r.Max
	}
	return s.Max
}

// way is how far a request came, over all its tries.
type way struct {
	asked atomic.Bool // Go's transport looked for a connection, so it would tell of one
	sent  atomic.Bool // there was one, or an answer: a byte can have left
}

func (w *way) neverLeft(err error) bool {
	_, held := errors.AsType[interface {
		error
		NotSent()
	}](err)
	return !w.sent.Load() && (held || w.asked.Load())
}

// send is one try.
func (s *Service) send(ctx context.Context, r Request, w *way, address string, header http.Header, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, address, bytes.NewReader(body))
	if err != nil {
		return nil, httpclient.LogSafeError(err)
	}
	client := s.reads
	if r.Once {
		client = s.once
		if r.Method == http.MethodGet {
			// Go sends a GET again by itself when a kept connection breaks,
			// unless it has a body that cannot be had twice.
			req.Body, req.GetBody = io.NopCloser(http.NoBody), nil
		}
	}
	req.Header = header.Clone()
	s.sign(req)
	resp, err := client.Do(req)
	if resp != nil {
		w.sent.Store(true) // also with an error, as at a redirect that is refused
	}
	if err != nil {
		return nil, tryError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var said []byte
		if resp.StatusCode != http.StatusSwitchingProtocols { // that one is no body but the open line
			said, _ = io.ReadAll(io.LimitReader(resp.Body, maxSaid)) // as much as came
			httpclient.Drain(resp.Body)
		}
		return nil, &RefusedError{status: httpclient.NewStatusError(resp.StatusCode, httpclient.ParseRetryAfterResponse(resp)), said: said}
	}
	answer, err := httpclient.ReadLimitedBody(resp.Body, s.limit(r))
	if _, long := errors.AsType[*httpclient.ResponseTooLargeError](err); err != nil && !long {
		return nil, httpclient.MarkTransient(tryError(ctx, err)) // it broke off
	}
	return answer, err
}

// tryError makes err safe to log, and one of the client's own time limit the
// end of this try and not of the caller's time.
func tryError(ctx context.Context, err error) error {
	err = httpclient.LogSafeError(err)
	if ctx.Err() == nil && httpclient.CauseOf(err) == httpclient.CauseTimeout {
		err = httpclient.AttemptTimeout(err)
	}
	return err
}

type notSentError struct{ cause error }

func (e *notSentError) Error() string      { return ErrNotSent.Error() + ": " + e.cause.Error() }
func (*notSentError) Is(target error) bool { return target == ErrNotSent }
func (e *notSentError) Unwrap() error      { return e.cause }

// RefusedError is an answer with a status that is not 2xx. Its text is the
// status alone, and the *[httpclient.StatusError] is in it.
type RefusedError struct {
	status *httpclient.StatusError
	said   []byte
}

func (e *RefusedError) Error() string { return e.status.Error() }

// Unwrap gives the status.
func (e *RefusedError) Unwrap() error { return e.status }

// Said is what the server wrote with the refusal, 4 KiB at most, for a service
// that says only there what is wrong. It can hold anything, a key you sent
// included: look into it, but neither show nor log it.
func (e *RefusedError) Said() []byte { return e.said }

// AnswerError is an answer that came whole and is not what was expected.
type AnswerError struct {
	cause error
	// Field is where, such as "/data/[]/year": the names your type has, [] for
	// a place in a list, ... for a name only the answer knows. Empty for the
	// answer as a whole.
	Field string
	msg   string
}

// NewAnswerError is for a library on top of this one, when an answer fits its
// type and is of no use all the same, such as an item without its path. field is
// the place as in Field, "" for the whole; text is fixed words of the library's
// own, never anything of the answer: it goes into logs.
func NewAnswerError(field, text string) *AnswerError {
	e := &AnswerError{Field: field, msg: "the answer does not fit"}
	if field != "" {
		e.msg += " at " + field
	}
	e.msg += ": " + text
	return e
}

func (e *AnswerError) Error() string { return e.msg }

// Unwrap gives what the reader of the JSON said. It can quote the answer: do not
// log it.
func (e *AnswerError) Unwrap() error { return e.cause }

// LogSafe marks an error whose text holds nothing of the answer.
func (*AnswerError) LogSafe() {}

func decode(answer []byte, out any, most int) error {
	if len(bytes.TrimSpace(answer)) == 0 {
		return &AnswerError{msg: "the answer is empty"}
	}
	// File names on Linux are bytes. One that is no UTF-8 must not cost the whole
	// list: its broken places become the sign for that, U+FFFD.
	err := jsonx.Unmarshal(answer, out, most, jsontext.AllowInvalidUTF8(true))
	if err == nil {
		return nil
	}
	e := &AnswerError{cause: err, msg: "the answer is not what was expected"}
	if wrong, ok := errors.AsType[*json.SemanticError](err); ok {
		text := "it cannot be read"
		if wrong.JSONKind != 0 && wrong.GoType != nil {
			text = "it has " + kindName(wrong.JSONKind) + ", wanted is " + wrong.GoType.Kind().String()
		}
		e = NewAnswerError(place(reflect.TypeOf(out), wrong.JSONPointer), text)
		e.cause = err
	} else if errors.Is(err, jsonx.ErrTooMany) {
		e.msg = "the answer has too many values"
	} else if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		e.msg = "the answer is no JSON; is the address right?"
	}
	return e
}

// place is p in the names of t, the type that was read into. What only the
// answer knows, a name in a map, is no name but a value.
func place(t reflect.Type, p jsontext.Pointer) string {
	var out strings.Builder
	for name := range p.Tokens() {
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		step := "..."
		switch {
		case t == nil:
		case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
			step, t = "[]", t.Elem()
		case t.Kind() == reflect.Map:
			t = t.Elem()
		case t.Kind() == reflect.Struct:
			step, t = field(t, name)
		default:
			t = nil
		}
		out.WriteString("/" + step)
	}
	return out.String()
}

// field is the field of t that JSON calls name, as t writes it.
func field(t reflect.Type, name string) (string, reflect.Type) {
	for _, f := range reflect.VisibleFields(t) {
		own, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if own == "" {
			own = f.Name
		}
		if f.IsExported() && strings.EqualFold(own, name) {
			return own, f.Type
		}
	}
	return "...", nil
}

func kindName(k jsontext.Kind) string {
	switch k {
	case '"':
		return "a text"
	case '0':
		return "a number"
	case '{':
		return "an object"
	case '[':
		return "a list"
	case 'n':
		return "null"
	}
	return "true or false"
}
