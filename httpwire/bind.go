package httpwire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
)

// Call is what a bound handler receives: the request's decoded parts.
type Call[P, Q, B, H any] struct {
	Params  P
	Query   Q
	Body    B
	Headers H
	list    *listCursor
	// Upload is a bytes row's body, held to the row's cap, and UploadType
	// the RequestTypes entry it was sent as; nil and empty on any other row.
	Upload     io.Reader
	UploadType string
	// IfMatch is the tag an IfMatch row's If-Match quoted, as sent; the
	// handler answers stale_version unless it equals the store's current
	// tag byte for byte. Empty on any other row.
	IfMatch string
	// Limit is the most items a List row's page holds.
	Limit int
}

// Handler is a JSON row's handler. Its error is answered through the row's
// union, as docs/binder.md "Answers and errors" says.
type Handler[P, Q, B, H, R any] func(context.Context, Call[P, Q, B, H]) (R, error)

// NoParts is the Call of a row that declares no Params, Query, Request or
// Headers.
type NoParts = Call[None, None, None, None]

// None is a row's type where it declares none: a P, Q, B or H the row has
// no Params, Query, Request or Headers for, and the R of a row with no Response (a
// 204 or a 202).
type None struct{}

// Status is a JSON row's answer with its status, body and the Location and
// ETag it sends, each on any declared status when set: required on a row
// that declares Successes, and allowed on one that does not.
type Status[T any] struct {
	// Body is written as JSON when Code declares a body, and never on a
	// bodiless status.
	Body T
	// Location is a path on this origin: no control byte but tab, and with
	// tabs removed one "/" followed by neither "/" nor "\". Any other value
	// is answered internal_error.
	Location string
	// ETag is an entity-tag, weak allowed (RFC 9110 section 8.8.3). Any
	// other value is answered internal_error.
	ETag string
	// Code is the row's Status or one of its Successes; zero is the row's
	// Status. Any other code is answered internal_error.
	Code int
}

// Answer is the status and body a handler of a row with Successes returns.
func Answer[T any](code int, body T) Status[T] { return Status[T]{Code: code, Body: body} }

// reply is a JSON handler's success; code zero is the row's primary
// status.
type reply struct {
	body           any
	location, etag string
	code           int
}

// statusAnswer is implemented by every Status[T], and by a type embedding
// one, which statusBody tells apart.
type statusAnswer interface {
	statusType() reflect.Type
	bodyType() reflect.Type
	answer() reply
}

func (Status[T]) statusType() reflect.Type { return reflect.TypeFor[Status[T]]() }
func (Status[T]) bodyType() reflect.Type   { return reflect.TypeFor[T]() }
func (s Status[T]) answer() reply {
	return reply{code: s.Code, body: s.Body, location: s.Location, etag: s.ETag}
}

var noneType = reflect.TypeFor[None]()

// statusBody answers T when rt is exactly a Status[T]; a type embedding one
// carries its methods but is not one.
func statusBody(rt reflect.Type) (reflect.Type, bool) {
	s, ok := methodOf[statusAnswer](rt)
	if !ok || s.statusType() != rt {
		return nil, false
	}
	return s.bodyType(), true
}

type bindKind uint8

const (
	bindJSON bindKind = iota + 1
	bindRaw
	bindStream
	bindHandler
	bindSocket
)

var bindNames = map[bindKind]string{bindJSON: "Bind", bindRaw: "BindProducer", bindStream: "BindStream", bindHandler: "BindHandler", bindSocket: "BindSocket"}

// Binding pairs a row, by name, with its handler. New checks it against
// the row.
type Binding struct {
	params, query, body, headers, result reflect.Type
	// produce writes a Raw, Redirect or Stream row's answer.
	produce func(http.ResponseWriter, *http.Request, *decoded) error
	// run's status zero is the row's primary one.
	run func(context.Context, *decoded) (reply, error)
	// may decides whether a Socket row's connection opens, and take opens it.
	may        func(context.Context, *decoded) error
	take       func(http.ResponseWriter, *http.Request, *decoded)
	name       string
	kind       bindKind
	nilHandler bool
	stub       bool // serves any row of its kind, its types unchecked
	document   bool // New sets handler to WithSchema's bytes
	reference  bool // New sets handler to WithReference's bytes
	catalog    bool // New sets handler to the table's API catalog
	version    bool // VersionRow's, which New binds to the table's Version
}

// decoded is a request's parts, a nil part standing for its type's zero
// value; sent is what the request carried for them.
type decoded struct {
	result                       reflect.Type // what the row's handler answers
	params, query, body, headers any
	list                         *listCursor
	upload                       io.Reader
	key                          string
	uploadType                   string
	ifMatch                      string
	sent                         sent
	jsonBody                     []byte // the JSON body as received
	limit                        int
}

// sent is what a request carried for its declared text parts, as the
// binder parsed them: the path wildcards' values in path order, and each
// declared query parameter and header it was given, by name, with its
// values in request order. The cursor purpose binds these, and the
// fingerprint binds them beside the body as received, never the decoded query
// or headers, whose json.Marshal can drop a field or miss what a type's
// own decoder read; for a query url.ParseQuery refuses, which leaves no
// query map, the fingerprint binds rawQuery, the query as received.
type sent struct {
	query, headers map[string][]string
	rawQuery       string
	path           []string
}

// Bind binds a JSON row: P, Q, B and H are its Params, Query, Request and
// Headers types (None where it has none), and R its Response type, None
// when it has none, or Status[T] of it; Status[T] when it declares
// Successes.
func Bind[P, Q, B, H, R any](name string, h Handler[P, Q, B, H, R]) Binding {
	b := Binding{
		name: name, kind: bindJSON, nilHandler: h == nil,
		params: reflect.TypeFor[P](), query: reflect.TypeFor[Q](), body: reflect.TypeFor[B](), headers: reflect.TypeFor[H](),
		result: reflect.TypeFor[R](),
	}
	_, isStatus := statusBody(b.result)
	b.run = func(ctx context.Context, d *decoded) (reply, error) {
		r, err := h(ctx, callOf[P, Q, B, H](d))
		if s, ok := any(r).(statusAnswer); ok && isStatus {
			return s.answer(), err
		}
		return reply{body: r}, err
	}
	return b
}

func callOf[P, Q, B, H any](d *decoded) Call[P, Q, B, H] {
	var c Call[P, Q, B, H]
	if v, ok := d.params.(P); ok {
		c.Params = v
	}
	if v, ok := d.query.(Q); ok {
		c.Query = v
	}
	if v, ok := d.body.(B); ok {
		c.Body = v
	}
	if v, ok := d.headers.(H); ok {
		c.Headers = v
	}
	c.IfMatch = d.ifMatch
	c.Upload, c.UploadType = d.upload, d.uploadType
	c.Limit, c.list = d.limit, d.list
	return c
}

var errStub = errors.New("httpwire: a stub binding ran")

// stubBinding binds ep to a handler that answers internal_error, for a
// test that never runs the row past its guard.
func stubBinding(ep *Endpoint) Binding {
	return Binding{
		name: ep.Name, kind: kindBinding(ep.Kind), stub: true,
		run:     func(context.Context, *decoded) (reply, error) { return reply{}, errStub },
		produce: func(http.ResponseWriter, *http.Request, *decoded) error { panic(errStub) },
		may:     func(context.Context, *decoded) error { return errStub },
	}
}

// BindProducer binds a Raw or Redirect row to a producer that writes its
// answer and returns the error it failed with. P, Q, B and H are the row's
// Params, Query, Request and Headers types as Bind takes them (NoParts where
// it has none), and c holds what the binder read and checked of them; an
// upload is c.Upload, which r.Body reads too. An error it returns before it has
// written anything is answered as a [Handler]'s is, by the row's codes and
// owners. After that the row answers internal_error while nothing went out,
// and then the connection aborts, so a client never reads a failed producer's
// answer as whole. A
// body read past the row's upload cap takes priority over the producer's
// error, answered upload_over_cap the same way: before anything went out,
// else an abort. An answer the binder already wrote in the producer's place
// stands.
func BindProducer[P, Q, B, H any](name string, p func(w http.ResponseWriter, r *http.Request, c Call[P, Q, B, H]) error) Binding {
	return Binding{
		name: name, kind: bindRaw, nilHandler: p == nil,
		params: reflect.TypeFor[P](), query: reflect.TypeFor[Q](), body: reflect.TypeFor[B](), headers: reflect.TypeFor[H](),
		produce: func(w http.ResponseWriter, r *http.Request, d *decoded) error { return p(w, r, callOf[P, Q, B, H](d)) },
	}
}

// BindStream binds a Stream row to a handler that writes the event stream.
func BindStream(name string, h http.Handler) Binding {
	return Binding{name: name, kind: bindStream, produce: serve(h), nilHandler: h == nil}
}

// BindHandler binds a row of an adapter, JSON or Redirect, to h, which
// decides itself who may call it: h gets the request as it reached the API,
// its credentials and body included, and the table's Guard is not asked. An
// adapter binds all its rows so or none, and the table that lists it says
// that it agrees (AdapterUse.Admits). docs/binder.md "Rows an adapter admits"
// says what the binder still does for such a row and what h owes.
func BindHandler(name string, h http.Handler) Binding {
	return Binding{name: name, kind: bindHandler, produce: serve(h), nilHandler: h == nil}
}

func serve(h http.Handler) func(http.ResponseWriter, *http.Request, *decoded) error {
	if h == nil {
		return nil
	}
	return func(w http.ResponseWriter, r *http.Request, _ *decoded) error { h.ServeHTTP(w, r); return nil }
}

func kindBinding(k Kind) bindKind {
	switch k {
	case Raw, Redirect:
		return bindRaw
	case Stream:
		return bindStream
	case Socket:
		return bindSocket
	case JSON:
		return bindJSON
	}
	return bindJSON
}

func bodyOf(ep *Endpoint) reflect.Type {
	if ep.Response != nil {
		return ep.Response
	}
	for _, s := range ep.Successes {
		if s.Response != nil {
			return s.Response
		}
	}
	return nil
}

// descriptionProblem answers why b, one of DescriptionAdapter's bindings,
// cannot serve ep, "" when it can or b is none of them.
func descriptionProblem(ep *Endpoint, b *Binding) string {
	switch {
	case !b.document && !b.reference && !b.catalog && !b.version:
		return ""
	case ep.Access.Class != Public:
		return fmt.Sprintf("row %q serves the API's description, which is Public", ep.Name)
	case b.document:
		return documentProblem(ep)
	case b.reference:
		return referenceProblem(ep)
	case b.version:
		return versionProblem(ep)
	}
	return apiCatalogProblem(ep)
}

func typeName(t reflect.Type) string {
	if t == nil {
		return "none (httpwire.None)"
	}
	return t.String()
}

// typeNames is how one line names two types that differ: each with its
// package where both have one name, a pointer's star aside.
func typeNames(got, want reflect.Type) (g, w string) {
	g, w = typeName(got), typeName(want)
	if strings.TrimLeft(g, "*") == strings.TrimLeft(w, "*") && deref(got) != deref(want) {
		return wholeName(got), wholeName(want)
	}
	return g, w
}

// wholeName is t's name with the packages that declare it or, for a pointer,
// a list or a map, what it holds.
func wholeName(t reflect.Type) string {
	if at := slices.Compact(packagesOf(t)); len(at) > 0 {
		return t.String() + " (" + strings.Join(at, ", ") + ")"
	}
	return t.String()
}

func packagesOf(t reflect.Type) []string {
	if at := t.PkgPath(); at != "" {
		return []string{at}
	}
	switch t.Kind() {
	case reflect.Map:
		return append(packagesOf(t.Key()), packagesOf(t.Elem())...)
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return packagesOf(t.Elem())
	default:
		return nil
	}
}

// bindingProblems answers why b cannot serve ep, each naming the row.
func bindingProblems(ep *Endpoint, b *Binding) []string {
	at := fmt.Sprintf("row %q", ep.Name)
	if p := descriptionProblem(ep, b); p != "" {
		return []string{p}
	}
	if b.kind == bindHandler {
		if ep.Adapter == "" {
			return []string{at + " is the app's own row, which the table's Guard admits; BindHandler binds the rows of an adapter that admits them itself"}
		}
		return nil // Derive holds an adapter's bindings to AdapterUse.Admits
	}
	if want := kindBinding(ep.Kind); b.kind != want {
		return []string{fmt.Sprintf("%s is a %s row, bound with %s; bind it with %s", at, kindNames[ep.Kind], bindNames[b.kind], bindNames[want])}
	}
	if b.stub || b.kind == bindStream {
		return nil // a stub fits any row, and an http.Handler takes no parts
	}
	var p []string
	for _, part := range []struct {
		got, want     reflect.Type
		letter, field string
	}{
		{b.params, ep.Params, "P", partParams},
		{b.query, ep.Query, "Q", partQuery},
		{b.body, ep.Request, "B", "Request"},
		{b.headers, ep.Headers, "H", partHeaders},
	} {
		if !declares(part.got, part.want) {
			got, want := typeNames(part.got, part.want)
			p = append(p, fmt.Sprintf("%s: the binding's %s is %s, but the row's %s is %s", at, part.letter, got, part.field, want))
		}
	}
	if b.kind != bindJSON {
		return p
	}
	if s := resultProblem(ep, b.result); s != "" {
		p = append(p, at+": "+s)
	}
	return p
}

// declares reports whether a binding's type got serves a row's declared
// type want, where nil is None.
func declares(got, want reflect.Type) bool {
	if want == nil {
		return got == noneType
	}
	return got == want
}

func resultProblem(ep *Endpoint, r reflect.Type) string {
	body := bodyOf(ep)
	inner, isStatus := statusBody(r)
	switch {
	case verbOf(ep.Name) == verbCreate && !isStatus:
		return fmt.Sprintf("a create row answers 201 with a Location, so the binding's R is httpwire.Status[T] with T %s, not %s", typeName(body), r)
	case len(ep.Successes) > 0 && !isStatus:
		return fmt.Sprintf("the row declares Successes, so the binding's R is httpwire.Status[T] with T the row's body %s, not %s", typeName(body), r)
	case len(ep.Successes) > 0 && !declares(inner, body):
		got, want := typeNames(inner, body)
		return fmt.Sprintf("the binding's Status body is %s, but the row's body is %s", got, want)
	case len(ep.Successes) == 0 && isStatus && !declares(inner, ep.Response):
		got, want := typeNames(inner, ep.Response)
		return fmt.Sprintf("the binding's Status body is %s, but the row's Response is %s", got, want)
	case len(ep.Successes) == 0 && !isStatus && !declares(r, ep.Response):
		got, want := typeNames(r, ep.Response)
		return fmt.Sprintf("the binding's R is %s, but the row's Response is %s", got, want)
	}
	return ""
}
