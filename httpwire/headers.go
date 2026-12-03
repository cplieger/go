package httpwire

import (
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/httpserver/v2"
)

// ownedHeaders are the request headers no Headers field may name, in
// canonical form: the connection-specific ones (RFC 9110 section 7.6.1,
// and net/http/httputil's hop-by-hop list), the body's framing and type,
// the credentials, and the ones the binder reads itself.
var ownedHeaders = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer",
	"Transfer-Encoding", "Upgrade", "Content-Type", "Content-Length", "Host", "Authorization", "Cookie",
	"Idempotency-Key", "If-Match", "If-None-Match", headerWireVersion, headerAccountExpect, textproto.CanonicalMIMEHeaderKey(httpserver.HeaderRequestID),
}

// CheckHeaders answers every reason Derive refuses t as a table row's
// Headers under a table whose ClientHeader is clientHeader, joined with
// errors.Join, or nil.
func CheckHeaders(t reflect.Type, clientHeader string) error {
	if t == nil {
		return errors.New("httpwire: CheckHeaders of a nil type")
	}
	var errs []error
	for _, p := range headerProblems(t, clientHeader, true, map[reflect.Type]bool{}) {
		errs = append(errs, errors.New(p))
	}
	return errors.Join(errs...)
}

// headerProblems is every reason t cannot be a row's Headers: its names,
// and on a table row (types) its value types and their Refusals, seen
// shared with the row's other parts so a type is named once.
func headerProblems(t reflect.Type, clientHeader string, types bool, seen map[reflect.Type]bool) []string {
	_, problems := headerFields(t, clientHeader, types)
	if types {
		problems = append(problems, refusalProblems(t, seen)...)
	}
	return problems
}

// headerFields lists struct t's fields, each named by its header tag in
// canonical form, with every reason one cannot be decoded. On a mount row
// (types false) only the names are checked, since its handler parses the
// values itself.
func headerFields(t reflect.Type, clientHeader string, types bool) (fields []textField, problems []string) {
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
		if p := headerTypeProblem(tf, f.Type); types && p != "" {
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
			"a TextUnmarshaler, a string type with MaxBytes, an integer type with Range, a uint64 or a bool", tf.name, t)
	}
	return ""
}

// sentHeaders answers the values r carries for each header ep's Headers
// declares, by name, in request order.
func (a *API) sentHeaders(r *http.Request, ep *Endpoint) map[string][]string {
	fields, _ := headerFields(ep.Headers, a.table.ClientHeader, true)
	given := map[string][]string{}
	for _, f := range fields {
		if vs := r.Header.Values(f.name); len(vs) > 0 {
			given[f.name] = vs
		}
	}
	return given
}

// decodeHeaders parses ep's Headers from r's header, or answers one entry
// per refused header: missing when required, given twice, or whose value
// does not parse or fails its schema. A header no field names is ignored.
func (a *API) decodeHeaders(r *http.Request, ep *Endpoint) (value any, refused []FieldError) {
	hv := reflect.New(ep.Headers).Elem()
	fields, _ := headerFields(ep.Headers, a.table.ClientHeader, true)
	var c checker
	for _, f := range fields {
		if refused := a.textValue(hv, ep, inHeader, &f, r.Header.Values(f.name)); refused != nil {
			c.addField(refusalAt(f.typ, f.name, refused))
		}
	}
	return hv.Interface(), c.out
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
	fields, _ := headerFields(t, clientHeader, true)
	out := make([]HeaderField, 0, len(fields))
	for i := range fields {
		f := &fields[i]
		out = append(out, HeaderField{Name: f.name, Required: !f.optional, Schema: textSchema(f.typ)})
	}
	return out, nil
}

// textSchema is the JSON Schema of a value of t, one of inBinderSet's
// types, holding the bounds parseText checks.
func textSchema(t reflect.Type) map[string]any {
	s := map[string]any{}
	switch {
	case isTextType(t) || t.Kind() == reflect.String:
		s["type"] = typeNameString
	case t.Kind() == reflect.Bool:
		s["type"] = typeNameBoolean
	case t.Kind() == reflect.Uint64:
		s["type"], s["minimum"] = typeNameInteger, int64(0)
	default:
		lo, hi := rangeOf(t)
		s["type"], s["minimum"], s["maximum"] = typeNameInteger, lo, hi
	}
	if m, ok := methodOf[maxBytes](t); ok {
		s["x-max-bytes"] = m.MaxBytes()
	}
	return s
}
