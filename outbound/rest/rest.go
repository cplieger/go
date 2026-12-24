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
	"strings"
	"sync/atomic"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/outbound/httpclient"
)

var (
	// ErrAddress is an address [New] does not take. The text around it says
	// which rule it breaks and never repeats it.
	ErrAddress = errors.New("the address")
	// ErrNotSent is a failure before a byte of the request left. After any
	// other failure without a status the server may have done what was asked.
	ErrNotSent = errors.New("nothing was sent")
)

const (
	defaultMax = 10 << 20
	maxValues  = 5 << 20 // in one answer
	maxSaid    = 4 << 10 // of a refusal
)

// Service is one server with a JSON API. It is safe for concurrent use once its
// fields are set.
type Service struct {
	client *http.Client
	sign   func(*http.Request)
	base   *url.URL

	// Max is the longest answer in bytes, 10 MiB unless it is changed here or
	// in the Request.
	Max int64
	// Retry changes how a read is tried again, three times unless it says so.
	Retry []httpclient.Option
}

// New is the server at address, which a person may have typed: http or https,
// and a path in front of every route if the server has one. sign puts the key
// on each request; nil if there is none. A client without a rule for redirects
// follows none, since Go would take a key in a header of its own along.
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
	own := *client
	if own.CheckRedirect == nil {
		own.CheckRedirect = httpclient.RefuseAllRedirects
	}
	if sign == nil {
		sign = func(*http.Request) {}
	}
	return &Service{client: &own, sign: sign, base: u.JoinPath(), Max: defaultMax}, nil
}

// Unencrypted reports whether the key crosses a network in the clear: http to
// anything but this machine or a container beside it. Say so once in the log.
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
	// own client sends it a second time. Everything that is no GET goes once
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
		return fmt.Errorf("%s %s: %w", r.Method, r.Route, err)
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
			return fmt.Errorf("%s %s: the request is no JSON: %w", r.Method, r.Route, err)
		}
		header.Set("Content-Type", "application/json")
	}
	tries := append([]httpclient.Option{httpclient.WithLabel(r.Method + " " + r.Route)}, s.Retry...)
	if r.Once || r.Method != http.MethodGet {
		tries = append(tries, httpclient.WithMaxAttempts(1))
	}
	answer, err := httpclient.Do(ctx, func(ctx context.Context) ([]byte, error) { return s.send(ctx, r, address, header, body) }, tries...)
	switch {
	case err != nil || out == nil:
	case asBytes:
		*raw = answer
	default:
		err = decode(answer, out)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", r.Method, r.Route, err)
	}
	return nil
}

// address fills the route's places and puts it behind the service's own path.
func (s *Service) address(r Request) (string, error) {
	var path strings.Builder
	rest, values := r.Route, r.Path
	for {
		before, after, found := strings.Cut(rest, "{")
		path.WriteString(before)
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
		path.WriteString(url.PathEscape(values[0]))
		values = values[1:]
	}
	if len(values) > 0 || !strings.HasPrefix(r.Route, "/") {
		return "", errors.New("the route and its values do not fit together")
	}
	if len(r.Query) > 0 {
		path.WriteString("?" + r.Query.Encode())
	}
	return strings.TrimSuffix(s.base.String(), "/") + path.String(), nil
}

// send is one try.
func (s *Service) send(ctx context.Context, r Request, address string, header http.Header, body []byte) ([]byte, error) {
	var sent atomic.Bool // it can have been: there was a connection to the server itself
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, r.Method, address, bytes.NewReader(body))
	if err != nil {
		return nil, &notSentError{httpclient.LogSafeError(err)}
	}
	if r.Once {
		// Go sends a request again by itself when a kept connection breaks,
		// unless it has a body that cannot be had twice.
		req.Body, req.GetBody = io.NopCloser(bytes.NewReader(body)), nil
	}
	req.Header = header.Clone()
	s.sign(req)
	resp, err := s.client.Do(req)
	if err != nil {
		if err = httpclient.LogSafeError(err); !sent.Load() {
			err = &notSentError{err}
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		said, _ := io.ReadAll(io.LimitReader(resp.Body, maxSaid)) // as much as came
		httpclient.Drain(resp.Body)
		return nil, &RefusedError{status: httpclient.NewStatusError(resp.StatusCode, httpclient.ParseRetryAfterResponse(resp)), said: said}
	}
	limit := s.Max
	if r.Max > 0 {
		limit = r.Max
	}
	answer, err := httpclient.ReadLimitedBody(resp.Body, limit)
	return answer, httpclient.LogSafeError(err)
}

type notSentError struct{ cause error }

func (e *notSentError) Error() string        { return ErrNotSent.Error() + ": " + e.cause.Error() }
func (e *notSentError) Is(target error) bool { return target == ErrNotSent }
func (e *notSentError) Unwrap() error        { return e.cause }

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
	// Field is where, such as "/data/[]/year". Empty if the whole answer is no
	// JSON.
	Field string
	msg   string
}

func (e *AnswerError) Error() string { return e.msg }

// Unwrap gives what the reader of the JSON said. It can quote the answer: do not
// log it.
func (e *AnswerError) Unwrap() error { return e.cause }

// LogSafe marks an error whose text holds nothing of the answer.
func (*AnswerError) LogSafe() {}

func decode(answer []byte, out any) error {
	if len(bytes.TrimSpace(answer)) == 0 {
		return &AnswerError{msg: "the answer is empty"}
	}
	err := jsonx.Unmarshal(answer, out, maxValues)
	if err == nil {
		return nil
	}
	e := &AnswerError{cause: err, msg: "the answer is not what was expected"}
	if wrong, ok := errors.AsType[*json.SemanticError](err); ok {
		e.Field = place(wrong.JSONPointer)
		e.msg = "the answer does not fit"
		if e.Field != "" {
			e.msg += " at " + e.Field
		}
		if kind := wrong.JSONKind; kind != 0 {
			e.msg += ": it has " + kindName(kind)
		}
		if wrong.GoType != nil {
			e.msg += ", wanted is " + wrong.GoType.Kind().String()
		}
	} else if errors.Is(err, jsonx.ErrTooMany) {
		e.msg = "the answer has too many values"
	} else if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		e.msg = "the answer is no JSON; is the address right?"
	}
	return e
}

// place is where in the answer something is, without what only the answer
// knows: a list's index becomes [], and a name that is no plain word, so
// perhaps no name but a value, becomes "...".
func place(p jsontext.Pointer) string {
	var out strings.Builder
	for name := range p.Tokens() {
		switch {
		case strings.Trim(name, "0123456789") == "":
			name = "[]"
		case len(name) > 40 || strings.Trim(strings.ToLower(name), "abcdefghijklmnopqrstuvwxyz_") != "":
			name = "..."
		}
		out.WriteString("/" + name)
	}
	return out.String()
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
