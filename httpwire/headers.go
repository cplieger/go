package httpwire

import (
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/httpserver/v3"
)

// HeaderPassive is the request header a client sends as ?1 on a read it
// starts on its own, such as the change feed's re-read after a changed
// frame or its catch-up, so an app that tracks a person's activity counts
// the read as a poll. Any other value counts as activity. It is the wire's
// own header, like Wire-Version: no row lists it, Derive refuses a Headers
// field, a header scheme or a ClientHeader naming it, and the binder
// neither reads nor strips it, so the app's Guard reads it from the request.
const HeaderPassive = "Wire-Passive"

// ownedHeaders are the request headers no Headers field, header scheme or
// ClientHeader may name, in canonical form: the connection-specific ones
// (RFC 9110 section 7.6.1, and net/http/httputil's hop-by-hop list), the
// body's framing and type, the credentials, the ones the binder reads
// itself, and HeaderPassive, which it leaves to the app.
var ownedHeaders = []string{
	headerConnection, "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer",
	headerTransferEncoding, "Upgrade", headerContentType, headerContentLength, "Host", headerAuthorization, "Cookie",
	"Idempotency-Key", "If-Match", "If-None-Match", headerWireVersion, headerAccountExpect, textproto.CanonicalMIMEHeaderKey(httpserver.HeaderRequestID),
	HeaderPassive,
}

// fetchForbidden are the Fetch standard's forbidden request-header names
// (https://fetch.spec.whatwg.org/#forbidden-request-header) not already in
// ownedHeaders, in canonical form: a browser sets each itself or drops it,
// so a browser caller cannot send the value the row reads.
var fetchForbidden = []string{
	"Accept-Charset", "Accept-Encoding", "Access-Control-Request-Headers", "Access-Control-Request-Method",
	"Cookie2", "Date", "Dnt", "Expect", "Origin", "Referer", "Set-Cookie", "Via",
}

// fetchForbids reports whether canonical is a header a browser's fetch
// cannot set: one of fetchForbidden, or a Proxy- or Sec- name.
func fetchForbids(canonical string) bool {
	lower := strings.ToLower(canonical)
	return slices.Contains(fetchForbidden, canonical) || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "sec-")
}

// isHeaderText reports whether a header value matches PatternHeader:
// visible ASCII and spaces (RFC 9110 section 5.5), the bytes a browser's
// Headers sends as they are.
func isHeaderText(v string) bool {
	for i := range len(v) {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

// CheckHeaders answers every reason Derive refuses t as a table row's
// Headers under a table whose ClientHeader is clientHeader, joined with
// errors.Join, or nil.
func CheckHeaders(t reflect.Type, clientHeader string) error {
	if t == nil {
		return errors.New("httpwire: CheckHeaders of a nil type")
	}
	var errs []error
	for _, p := range headerProblems(t, clientHeader, map[reflect.Type]bool{}) {
		errs = append(errs, errors.New(p))
	}
	return errors.Join(errs...)
}

// headerProblems is every reason t cannot be a row's Headers: its names,
// its value types, their Refusals and the rules the text they cross in
// takes, seen shared with the row's other text parts so a type is named
// once.
func headerProblems(t reflect.Type, clientHeader string, seen map[reflect.Type]bool) []string {
	fields, problems := headerFields(t, clientHeader)
	return append(problems, textPartProblems(fields, seen)...)
}

// headerFields lists struct t's fields, each named by its header tag in
// canonical form, with every reason one cannot be decoded.
func headerFields(t reflect.Type, clientHeader string) (fields []textField, problems []string) {
	if t.Kind() != reflect.Struct {
		return nil, []string{fmt.Sprintf("Headers %s is not a struct", t)}
	}
	seen := map[string]bool{}
	for f := range t.Fields() {
		tf, problem := headerFieldOf(&f, clientHeader)
		switch {
		case problem != "":
			problems = append(problems, problem)
			continue
		case seen[tf.name]:
			problems = append(problems, fmt.Sprintf("Headers field %q is declared twice", tf.name))
			continue
		}
		seen[tf.name] = true
		if p := headerTypeProblem(tf, f.Type); p != "" {
			problems = append(problems, p)
		}
		fields = append(fields, *tf)
	}
	return fields, problems
}

func headerFieldOf(f *reflect.StructField, clientHeader string) (tf *textField, problem string) {
	tag := f.Tag.Get("header")
	name, opts, _ := strings.Cut(tag, ",")
	canonical := textproto.CanonicalMIMEHeaderKey(name)
	switch {
	case !f.IsExported():
		return nil, fmt.Sprintf("Headers field %s is unexported, so the binder cannot set it", f.Name)
	case name == "":
		return nil, fmt.Sprintf("Headers field %s names no header", f.Name)
	case !isToken(name):
		return nil, fmt.Sprintf("Headers field %s names %q, which is not a header name", f.Name, name)
	case slices.Contains(ownedHeaders, canonical):
		return nil, fmt.Sprintf("Headers field %q names a header httpwire or the platform owns", canonical)
	case clientHeader != "" && canonical == textproto.CanonicalMIMEHeaderKey(clientHeader):
		return nil, fmt.Sprintf("Headers field %q names the table's ClientHeader", canonical)
	case fetchForbids(canonical):
		return nil, fmt.Sprintf("Headers field %q names a header a browser's Fetch forbids a script to set", canonical)
	}
	tf = &textField{name: canonical, index: f.Index, typ: f.Type}
	if tf.typ.Kind() == reflect.Pointer {
		tf.typ, tf.pointer = tf.typ.Elem(), true
	}
	tf.optional = tf.pointer || hasOption(opts, "omitempty") || hasOption(opts, "omitzero")
	return tf, ""
}

// headerTypeProblem says why tf, declared as t, cannot be parsed from one
// header value.
func headerTypeProblem(tf *textField, t reflect.Type) string {
	switch {
	case tf.typ == cursorType:
		return fmt.Sprintf("Headers field %q is an httpwire.Cursor, which only an embedded httpwire.Page carries", tf.name)
	case isList(tf.typ):
		return fmt.Sprintf("Headers field %q is a list; a header takes one value", tf.name)
	case !inBinderSet(tf.typ):
		return fmt.Sprintf("Headers field %q is %s, outside the types a header value parses into: "+
			"a TextUnmarshaler, a string type with Bytes, an integer type with Range or a bool", tf.name, t)
	}
	return unsafeRangeProblem(fmt.Sprintf("Headers field %q", tf.name), tf.typ)
}

// sentHeaders answers the values r carries for each header ep's Headers
// declares, by name, in request order.
func (a *API) sentHeaders(r *http.Request, ep *Endpoint) map[string][]string {
	fields, _ := headerFields(ep.Headers, a.table.ClientHeader)
	given := map[string][]string{}
	for _, f := range fields {
		if vs := r.Header.Values(f.name); len(vs) > 0 {
			given[f.name] = vs
		}
	}
	return given
}

// decodeHeaders parses ep's Headers from r's header, or answers false for a
// header missing when required, given twice, or whose value does not parse.
// A header no field names is ignored. A refusal names no field, since a
// header name is never in errcode's path grammar.
func (a *API) decodeHeaders(r *http.Request, ep *Endpoint) (value any, ok bool) {
	hv := reflect.New(ep.Headers).Elem()
	fields, _ := headerFields(ep.Headers, a.table.ClientHeader)
	for _, f := range fields {
		if textValue(hv, inHeader, &f, r.Header.Values(f.name)) != nil {
			return nil, false
		}
	}
	return hv.Interface(), true
}

// HeaderField describes one field of a Headers type as a header parameter.
type HeaderField struct {
	Schema   map[string]any
	Name     string
	Required bool
}

// HeaderFields answers t's fields as header parameters, or CheckHeaders's
// error for t and clientHeader.
func HeaderFields(t reflect.Type, clientHeader string) ([]HeaderField, error) {
	if err := CheckHeaders(t, clientHeader); err != nil {
		return nil, err
	}
	fields, _ := headerFields(t, clientHeader)
	out := make([]HeaderField, 0, len(fields))
	for i := range fields {
		f := &fields[i]
		out = append(out, HeaderField{Name: f.name, Required: !f.optional, Schema: textSchema(f.typ)})
	}
	return out, nil
}

// textSchema is the JSON Schema of a header value of t, one of
// inBinderSet's types, holding the bounds the decoder checks.
func textSchema(t reflect.Type) map[string]any {
	s := map[string]any{}
	switch {
	case isTextType(t) || t.Kind() == reflect.String:
		s["type"], s["pattern"] = "string", PatternHeader
	case t.Kind() == reflect.Bool:
		s["type"] = "boolean"
	default:
		lo, hi := rangeOf(t)
		s["type"], s["minimum"], s["maximum"] = "integer", lo, hi
	}
	if e, ok := methodOf[enumerated](t); ok {
		s["enum"] = slices.Clone(e.Values())
	}
	if b, ok := methodOf[byteBound](t); ok {
		lo, hi := b.Bytes()
		s["x-max-bytes"] = hi
		if lo > 0 {
			s["x-min-bytes"] = lo
		}
	}
	return s
}
