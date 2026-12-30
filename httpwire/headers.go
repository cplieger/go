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
	"github.com/cplieger/go/httpwire/jsonshape"
)

// HeaderPassive is the request header a client sends as ?1 on a read it
// starts on its own, such as the change feed's re-read after a changed
// frame or its catch-up, so an app that tracks a person's activity counts
// the read as a poll. Any other value counts as activity. It is the wire's
// own header, like Wire-Version: no row lists it, Derive refuses a Headers
// field or a header scheme naming it, and the binder neither reads nor
// strips it, so the app's Guard reads it from the request.
const HeaderPassive = "Wire-Passive"

// HeaderClientVersion is the request header a client the app ships sends
// its version in, which the client version floor reads on a table whose
// ClientVersion is set (WithClientFloor). It is the wire's own header: no
// row declares it as a field of its own, and Derive refuses a Headers field
// or a header scheme naming it.
const HeaderClientVersion = "Client-Version"

// ownedHeaders are the request headers no Headers field or header scheme
// may name, in canonical form: the connection-specific ones (RFC 9110
// section 7.6.1, and net/http/httputil's hop-by-hop list), the body's
// framing and type, the credentials, the ones the binder reads itself, and
// HeaderPassive, which it leaves to the app.
var ownedHeaders = []string{
	headerConnection, "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer",
	headerTransferEncoding, headerUpgrade, headerContentType, headerContentLength, "Host", headerAuthorization, "Cookie",
	"Idempotency-Key", "If-Match", "If-None-Match", headerWireVersion, headerAccountExpect, textproto.CanonicalMIMEHeaderKey(httpserver.HeaderRequestID),
	HeaderClientVersion, HeaderPassive,
}

// fetchForbidden are the Fetch standard's forbidden request-header names
// (https://fetch.spec.whatwg.org/#forbidden-request-header) not already in
// ownedHeaders, in canonical form: a browser sets each itself or drops it,
// so a browser caller cannot send the value the row reads. The three method
// overrides it refuses by value.
var fetchForbidden = []string{
	"Accept-Charset", "Accept-Encoding", "Access-Control-Request-Headers", "Access-Control-Request-Method",
	"Cookie2", "Date", "Dnt", "Expect", "Origin", "Referer", "Set-Cookie", "Via",
	"X-Http-Method", "X-Http-Method-Override", "X-Method-Override",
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

// CheckHeaders answers every reason Derive refuses the type t as a row's
// Headers, joined with errors.Join, or nil. Derive also refuses a field a
// header scheme of the row's table reads, which only the table can tell.
func CheckHeaders(t reflect.Type) error {
	if t == nil {
		return errors.New("httpwire: CheckHeaders of a nil type")
	}
	var errs []error
	for _, p := range headerProblems(t, map[reflect.Type]bool{}, map[reflect.Type]bool{}) {
		errs = append(errs, &typedError{error: errors.New(p.text), whole: errors.New(p.whole())})
	}
	return errors.Join(distinct(errs)...)
}

func headerProblems(t reflect.Type, parts, seen map[reflect.Type]bool) []problem {
	fields, problems := headerFields(t)
	return append(problemsOf(nil, problems), textPartProblems(t, fields, parts, seen)...)
}

// headerFields lists struct t's fields, each named by its header tag in
// canonical form, with every reason one cannot be decoded.
func headerFields(t reflect.Type) (fields []textField, problems []string) {
	if t.Kind() != reflect.Struct {
		return nil, []string{fmt.Sprintf("Headers %s is not a struct", t)}
	}
	seen := map[string]bool{}
	for f := range t.Fields() {
		tf, problem := headerFieldOf(&f)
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

// headerNameProblem says why no app may declare the header canonical, a row's
// or the guard's, or "".
func headerNameProblem(canonical string) string {
	switch {
	case slices.Contains(ownedHeaders, canonical):
		return "a header httpwire or the platform owns"
	case canonical == "Accept":
		return "a header the generated client sets"
	case fetchForbids(canonical):
		return "a header a browser's Fetch forbids a script to set"
	}
	return ""
}

func headerFieldOf(f *reflect.StructField) (tf *textField, problem string) {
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
	}
	if p := headerNameProblem(canonical); p != "" {
		return nil, fmt.Sprintf("Headers field %q names %s (Go field %s)", canonical, p, f.Name)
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
func sentHeaders(r *http.Request, ep *Endpoint) map[string][]string {
	fields, _ := headerFields(ep.Headers)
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
func decodeHeaders(r *http.Request, ep *Endpoint) (value any, ok bool) {
	hv := reflect.New(ep.Headers).Elem()
	fields, _ := headerFields(ep.Headers)
	for _, f := range fields {
		if textValue(hv, inHeader, &f, r.Header.Values(f.name)) != nil {
			return nil, false
		}
	}
	return hv.Interface(), true
}

// HeaderField describes one field of a Headers type as a header parameter.
type HeaderField struct {
	// Type is the field's Go type, the pointer of an optional one taken off.
	Type     reflect.Type
	Schema   map[string]any
	Name     string
	Required bool
}

// HeaderFields answers t's fields as header parameters, or CheckHeaders's
// error for t.
func HeaderFields(t reflect.Type) ([]HeaderField, error) {
	if err := CheckHeaders(t); err != nil {
		return nil, err
	}
	fields, _ := headerFields(t)
	out := make([]HeaderField, 0, len(fields))
	for i := range fields {
		f := &fields[i]
		out = append(out, HeaderField{Name: f.name, Type: f.typ, Required: !f.optional, Schema: textSchema(f.typ)})
	}
	return out, nil
}

// typeString is the JSON Schema type of text.
const typeString = "string"

// textSchema is the JSON Schema of a header value of t, one of
// inBinderSet's types: the rules parseText checks that a schema can state,
// which leaves out what a type's own UnmarshalText refuses.
func textSchema(t reflect.Type) map[string]any {
	s := map[string]any{}
	switch {
	case isTextType(t) || t.Kind() == reflect.String:
		s["type"], s["pattern"] = typeString, PatternHeader
		if isInstant(t, jsonshape.MethodUnmarshalText) {
			s["format"], s["maxLength"], s["pattern"] = "date-time", MaxInstantBytes, PatternInstant
		}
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
