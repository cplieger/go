package httpwire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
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
	// Position is the position a List row's cursor sealed; nil on the first
	// page. OpenCursor(nil) answers it with Backward. See SealNext and
	// SealPrev.
	Position []byte
	// Limit is a List row's page size.
	Limit int
	// Backward marks a List row's prev_cursor: answer the Limit rows ending
	// just before Position, in list order.
	Backward bool
}

// Handler is a JSON row's handler. Its error is answered through the row's
// union: an *Error whose code the union holds, else the first owner
// sentinel it wraps, else internal_error.
type Handler[P, Q, B, H, R any] func(context.Context, Call[P, Q, B, H]) (R, error)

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
)

var bindNames = map[bindKind]string{bindJSON: "Bind", bindRaw: "BindProducer", bindStream: "BindStream"}

// Binding pairs a row, by name, with its handler. New checks it against
// the row.
type Binding struct {
	params, query, body, headers, result reflect.Type
	// produce writes a Raw, Redirect or Stream row's answer, answering
	// the error it failed with.
	produce func(http.ResponseWriter, *http.Request) error
	// run answers the handler's status, zero for the row's primary one,
	// its body and its error.
	run        func(context.Context, *decoded) (reply, error)
	name       string
	kind       bindKind
	nilHandler bool
	stub       bool // serves any row of its kind, its types unchecked
	document   bool // New sets handler to WithSchema's bytes
	reference  bool // New sets handler to WithReference's bytes
	catalog    bool // New sets handler to the table's API catalog
}

// decoded is a request's decoded parts, each a value of the binding's type
// or nil for its zero value, and sent, what the request carried for them.
type decoded struct {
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
		if d.list != nil {
			c.Position, c.Backward = slices.Clone(d.list.position), d.list.backward
		}
		r, err := h(ctx, c)
		if s, ok := any(r).(statusAnswer); ok && isStatus {
			return s.answer(), err
		}
		return reply{body: r}, err
	}
	return b
}

var errStub = errors.New("httpwire: a stub binding ran")

// stubBinding binds ep to a handler that answers internal_error, for a
// test that never runs the row past its guard.
func stubBinding(ep *Endpoint) Binding {
	return Binding{
		name: ep.Name, kind: kindBinding(ep.Kind), stub: true,
		run:     func(context.Context, *decoded) (reply, error) { return reply{}, errStub },
		produce: func(http.ResponseWriter, *http.Request) error { panic(errStub) },
	}
}

// BindProducer binds a Raw or Redirect row to a producer that writes its
// answer and returns the error it failed with: before anything of the
// answer went out the row answers internal_error, after it the connection
// aborts, so a client never reads a failed producer's answer as whole.
func BindProducer(name string, p func(w http.ResponseWriter, r *http.Request) error) Binding {
	return Binding{name: name, kind: bindRaw, produce: p, nilHandler: p == nil}
}

// BindStream binds a Stream row to a handler that writes the event stream.
func BindStream(name string, h http.Handler) Binding {
	return Binding{name: name, kind: bindStream, produce: serve(h), nilHandler: h == nil}
}

func serve(h http.Handler) func(http.ResponseWriter, *http.Request) error {
	if h == nil {
		return nil
	}
	return func(w http.ResponseWriter, r *http.Request) error { h.ServeHTTP(w, r); return nil }
}

func kindBinding(k Kind) bindKind {
	switch k {
	case Raw, Redirect:
		return bindRaw
	case Stream:
		return bindStream
	case JSON:
		return bindJSON
	}
	return bindJSON
}

// bodyOf is the one Go type a row's declared bodies share, nil with none.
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
	case !b.document && !b.reference && !b.catalog:
		return ""
	case ep.Access.Class != Public:
		return fmt.Sprintf("row %q serves the API's description, which is Public", ep.Name)
	case b.document:
		return documentProblem(ep)
	case b.reference:
		return referenceProblem(ep)
	}
	return apiCatalogProblem(ep)
}

func typeName(t reflect.Type) string {
	if t == nil {
		return "none (httpwire.None)"
	}
	return t.String()
}

// bindingProblems answers why b cannot serve ep, each naming the row.
func bindingProblems(ep *Endpoint, b *Binding) []string {
	at := fmt.Sprintf("row %q", ep.Name)
	if p := descriptionProblem(ep, b); p != "" {
		return []string{p}
	}
	if want := kindBinding(ep.Kind); b.kind != want {
		return []string{fmt.Sprintf("%s is a %s row, bound with %s; bind it with %s", at, kindNames[ep.Kind], bindNames[b.kind], bindNames[want])}
	}
	if b.kind != bindJSON || b.stub {
		return nil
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
			p = append(p, fmt.Sprintf("%s: the binding's %s is %s, but the row's %s is %s", at, part.letter, part.got, part.field, typeName(part.want)))
		}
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
		return fmt.Sprintf("the binding's Status body is %s, but the row's body is %s", inner, typeName(body))
	case len(ep.Successes) == 0 && isStatus && !declares(inner, ep.Response):
		return fmt.Sprintf("the binding's Status body is %s, but the row's Response is %s", inner, typeName(ep.Response))
	case len(ep.Successes) == 0 && !isStatus && !declares(r, ep.Response):
		return fmt.Sprintf("the binding's R is %s, but the row's Response is %s", r, typeName(ep.Response))
	}
	return ""
}
