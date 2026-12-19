package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/jsonshape"
	"github.com/cplieger/go/jsonx/v2"
)

// parseText sets v, of a type inBinderSet admits, from text in its one
// canonical spelling, answering a refusal with no path, or nil.
func parseText(v reflect.Value, text string) *errcode.Field {
	t := v.Type()
	if f := textProblem(t, text); f != nil {
		return f
	}
	if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr()); ok {
		if u.UnmarshalText([]byte(text)) != nil {
			return &errcode.Field{Code: errcode.FieldMalformed}
		}
		return nil
	}
	switch t.Kind() {
	case reflect.String:
		v.SetString(text)
	case reflect.Bool:
		b, ok := parseJSONBool(text)
		if !ok {
			return &errcode.Field{Code: errcode.FieldMalformed}
		}
		v.SetBool(b)
	default:
		return setInt(v, text)
	}
	return nil
}

// textProblem refuses text outside t's Bytes or Values, or not UTF-8.
func textProblem(t reflect.Type, text string) *errcode.Field {
	if b, ok := methodOf[byteBound](t); ok {
		if lo, hi := b.Bytes(); len(text) < lo || len(text) > hi {
			return rangeField(span(int64(lo), int64(hi), errcode.RangeBytes))
		}
	}
	if !utf8.ValidString(text) {
		return &errcode.Field{Code: errcode.FieldMalformed}
	}
	if e, ok := methodOf[enumerated](t); ok && !slices.Contains(e.Values(), text) {
		return &errcode.Field{Code: errcode.FieldEnum}
	}
	return nil
}

func setInt(v reflect.Value, text string) *errcode.Field {
	lo, hi := rangeOf(v.Type())
	n, err := strconv.ParseInt(text, 10, 64)
	if f := numberProblem(err, text, strconv.FormatInt(n, 10), span(lo, hi, errcode.RangeValue)); f != nil {
		return f
	}
	if v.OverflowInt(n) || n < lo || n > hi {
		return rangeField(span(lo, hi, errcode.RangeValue))
	}
	v.SetInt(n)
	return nil
}

// numberProblem judges a decimal parse: past its type is range, with the
// type's bounds r, any other spelling than the canonical one malformed.
func numberProblem(err error, text, canonical string, r *errcode.Range) *errcode.Field {
	switch {
	case errors.Is(err, strconv.ErrRange):
		return rangeField(r)
	case err != nil || text != canonical:
		return &errcode.Field{Code: errcode.FieldMalformed}
	}
	return nil
}

func rangeField(r *errcode.Range) *errcode.Field {
	return &errcode.Field{Code: errcode.FieldRange, Range: r}
}

// span is lo to hi as a range, a bound past a safe integer left out, since
// a JS reader cannot hold it exactly; nil when both are.
func span(lo, hi int64, of errcode.RangeUnit) *errcode.Range {
	r := &errcode.Range{Of: of}
	if lo >= -jsonx.MaxSafeInteger && lo <= jsonx.MaxSafeInteger {
		r.Min = &lo
	}
	if hi >= -jsonx.MaxSafeInteger && hi <= jsonx.MaxSafeInteger {
		r.Max = &hi
	}
	if r.Min == nil && r.Max == nil {
		return nil
	}
	return r
}

// writable is fields without each one whose path the envelope cannot carry:
// out of errcode's grammar, such as a member name the client spelt
// "q-key" or a whole-body refusal's empty path, or over the envelope's
// string bound. The refusal's own code answers whatever is left.
func writable(fields []errcode.Field) []errcode.Field {
	var out []errcode.Field
	for _, f := range fields {
		if f.Valid() && len(f.Path) <= maxEnvelopeString {
			out = append(out, f)
		}
	}
	return out
}

// rangeOf is the Range a signed integer type declares, else its own.
func rangeOf(t reflect.Type) (lo, hi int64) {
	if r, ok := methodOf[ranged](t); ok {
		return r.Range()
	}
	return math.MinInt64, math.MaxInt64
}

// refusalAt is f at path, under the field code t names for its refused
// values, which carries no range.
func refusalAt(t reflect.Type, path string, f *errcode.Field) errcode.Field {
	out := *f
	out.Path = path
	if r, ok := methodOf[refuser](t); ok {
		out.Code, out.Range = errcode.Code(r.Refusal()), nil
	}
	return out
}

// decodePath parses ep's Params from r's path values; any value that does
// not parse names no resource.
func decodePath(r *http.Request, ep *Endpoint) (any, bool) {
	pv := reflect.New(ep.Params).Elem()
	fields, _ := textFields(ep.Params)
	for _, f := range fields {
		if parseText(pv.FieldByIndex(f.index), r.PathValue(f.name)) != nil {
			return nil, false
		}
	}
	return pv.Interface(), true
}

// sentQuery answers every key r's query string carries, with its values in
// request order, or, for a set field of t, sorted with repeats dropped; or,
// for a query url.ParseQuery refuses, no keys and the query as received.
func sentQuery(r *http.Request, t reflect.Type) (vals map[string][]string, unparsed string) {
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, r.URL.RawQuery
	}
	fields, _ := textFields(t)
	for _, f := range fields {
		if given := vals[f.name]; f.list && isSet(f.typ) && len(given) > 0 {
			vals[f.name] = sortedTexts(given)
		}
	}
	return vals, ""
}

// decodeQuery parses ep's Query from r's query string, or answers one
// entry per refused key: a key missing when required, given twice,
// unknown, or whose value does not parse.
func decodeQuery(r *http.Request, ep *Endpoint) (value any, refused []errcode.Field) {
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, []errcode.Field{{Code: errcode.FieldMalformed}}
	}
	qv := reflect.New(ep.Query).Elem()
	fields, _ := textFields(ep.Query)
	var c checker
	for _, f := range fields {
		if f.list {
			c.out = append(c.out, queryList(qv, &f, vals[f.name])...)
			continue
		}
		if refused := textValue(qv, inQuery, &f, vals[f.name]); refused != nil {
			c.addField(refusalAt(f.typ, f.name, refused))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(vals)) {
		if !slices.ContainsFunc(fields, func(f textField) bool { return f.name == k }) {
			c.add(k, errcode.FieldUnknown)
		}
	}
	return qv.Interface(), c.out
}

// textValue sets f in v from the values given for it in a query or the
// header, answering a refusal with no path, or nil.
func textValue(v reflect.Value, in string, f *textField, given []string) *errcode.Field {
	switch {
	case len(given) == 0 && f.optional:
		return nil
	case len(given) == 0:
		return &errcode.Field{Code: errcode.FieldRequired}
	case len(given) > 1:
		return &errcode.Field{Code: errcode.FieldMalformed}
	case in == inHeader && !isHeaderText(given[0]):
		return &errcode.Field{Code: errcode.FieldPattern}
	}
	fv := v.FieldByIndex(f.index)
	if f.cursor {
		fv.SetString(given[0])
		return nil
	}
	if f.pointer {
		fv.Set(reflect.New(f.typ))
		fv = fv.Elem()
	}
	return parseText(fv, given[0])
}

// queryList parses every occurrence of a list field, in order, naming each
// refused element by its index as sent. A set counts its distinct values
// and binds them sorted.
func queryList(qv reflect.Value, f *textField, given []string) []errcode.Field {
	var c checker
	m, _ := methodOf[counted](f.typ)
	lo, hi := m.Count()
	set := isSet(f.typ)
	n := len(given)
	if set {
		n = len(sortedTexts(given))
	}
	switch {
	case len(given) == 0 && f.optional:
		return nil
	case len(given) == 0:
		c.add(f.name, errcode.FieldRequired)
		return c.out
	case n < lo:
		c.addRange(f.name, span(int64(lo), int64(hi), errcode.RangeItems))
		return c.out
	case n > hi:
		// The envelope keeps the first maxFields entries.
		for _, i := range pastCount(given, hi, set) {
			if len(c.out) == maxFields {
				break
			}
			c.addRange(f.name+"["+strconv.Itoa(i)+"]", span(int64(lo), int64(hi), errcode.RangeItems))
		}
		return c.out
	}
	list := reflect.MakeSlice(f.typ, len(given), len(given))
	for i, text := range given {
		ev := list.Index(i)
		at := f.name + "[" + strconv.Itoa(i) + "]"
		if refused := parseText(ev, text); refused != nil {
			c.addField(refusalAt(f.typ.Elem(), at, refused))
		}
	}
	if len(c.out) == 0 {
		if set {
			list = sortSet(list)
		}
		qv.FieldByIndex(f.index).Set(list)
	}
	return c.out
}

// pastCount answers the indices of given past a list's hi values: for a
// set, every occurrence of a value after its first hi distinct ones.
func pastCount(given []string, hi int, set bool) []int {
	var out []int
	first := map[string]int{}
	for i, text := range given {
		k := i
		if set {
			var ok bool
			if k, ok = first[text]; !ok {
				k = len(first)
				first[text] = k
			}
		}
		if k >= hi {
			out = append(out, i)
		}
	}
	return out
}

// oneMediaType parses the one Content-Type r sends, every spelling merged
// into its canonical key after admission; ok is false for none, for two or
// more, and for one that does not parse.
func oneMediaType(r *http.Request) (media string, params map[string]string, ok bool) {
	types := r.Header.Values(headerContentType)
	if len(types) != 1 {
		return "", nil, false
	}
	media, params, err := mime.ParseMediaType(types[0])
	return media, params, err == nil
}

// jsonMediaType refuses a body r does not send as application/json in
// UTF-8, the one encoding RFC 8259 section 8.1 allows between systems.
func jsonMediaType(r *http.Request) *Error {
	media, params, ok := oneMediaType(r)
	if !ok || media != "application/json" {
		return &Error{Code: CodeUnsupportedMediaType, Message: "the body is not sent as application/json"}
	}
	if cs, ok := params["charset"]; ok && !strings.EqualFold(cs, "utf-8") {
		return &Error{Code: CodeUnsupportedMediaType, Message: "the body's charset is not utf-8"}
	}
	return nil
}

// uploadMediaType answers the RequestTypes entry r's Content-Type names,
// parameters aside; media types compare case-insensitively (RFC 9110
// section 8.3.1).
func uploadMediaType(r *http.Request, ep *Endpoint) (string, *Error) {
	if media, _, ok := oneMediaType(r); ok {
		for _, t := range ep.RequestTypes {
			if media == mediaOf(t) {
				return t, nil
			}
		}
	}
	return "", &Error{
		Code: CodeUnsupportedMediaType, Message: "the body is not sent as one of this request's media types",
		remediation: "Send the body with a Content-Type of " + strings.Join(ep.RequestTypes, " or ") + ".",
	}
}

// readBody reads r's body up to limit bytes.
func readBody(r *http.Request, limit int) ([]byte, *Error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	switch {
	case err != nil:
		return nil, &Error{Code: CodeBadBody, Message: "the body could not be read"}
	case len(b) > limit:
		return nil, tooLarge(limit)
	}
	return b, nil
}

const msgEmptyBody = "the body is empty"

// wireJSON refuses a non-empty body that is not one strict JSON value, UTF-8
// text with no unpaired surrogate escape naming no member twice, the bytes
// the fingerprint hashes, or answers nil; a field's path follows t's form
// on side.
func wireJSON(b []byte, t reflect.Type, side jsonshape.Side) *errcode.Field {
	f := strictJSON(b, t, side)
	if f == nil && !jsontext.Value(b).IsValid() {
		f = &errcode.Field{Code: errcode.FieldMalformed}
	}
	return f
}

// decodeBody reads ep's Request from b, one strict JSON value, held to its Go
// types: no unknown field, each required member present, and each type's
// bound methods. The decoder's error reaches a DEBUG line by its type alone,
// since its text names Go types.
func (a *API) decodeBody(ctx context.Context, b []byte, ep *Endpoint) (any, *Error) {
	v, refused, err := decodeAs(ep.Request, b, jsonshape.SideRead)
	if len(refused) > 0 {
		if err != nil {
			a.log().DebugContext(ctx, "httpwire: a request body did not decode", "row", ep.Name, "error_type", errType(err))
		}
		return nil, &Error{Code: CodeInvalidBody, Message: "the body does not match this request", Fields: writable(refused)}
	}
	return v, nil
}

// decodeAs holds b, one JSON value, to t's types on side. On
// jsonshape.SideRead it decodes b into a new t, answering the value or every
// refusal, with encoding/json's own error. On jsonshape.SideWrite it runs no
// reading method of t's types: it holds b to the form encoding/json writes for
// t, admitting members t lacks, a form a type's own method writes to the JSON
// grammar or, for a text form, a JSON string within its Bytes and Values, and
// answers a nil value or every refusal; it decodes a set's members, plain
// strings, numbers and booleans, only to count the distinct ones.
func decodeAs(t reflect.Type, b []byte, side jsonshape.Side) (v any, refused []errcode.Field, err error) {
	var ptr reflect.Value
	if side == jsonshape.SideRead {
		ptr = reflect.New(t)
		err = json.Unmarshal(b, ptr.Interface())
	}
	w := boundWalk{refusals: map[string]errcode.Code{}, side: side, own: err != nil}
	if !w.walk(t, b) {
		// The walk read no value of b; encoding/json's error alone answers,
		// and a body it accepted is refused rather than left unchecked.
		w.out, w.refusals = nil, map[string]errcode.Code{}
		err = cmp.Or(err, w.err)
	}
	if err != nil && len(w.out) == 0 {
		w.out = []errcode.Field{{Path: jsonErrorPath(err, t), Code: errcode.FieldMalformed}}
	}
	if len(w.out) > 0 {
		w.applyRefusals()
		return nil, w.out, err
	}
	if side == jsonshape.SideWrite {
		return nil, nil, nil
	}
	sortSets(ptr.Elem())
	return ptr.Elem().Interface(), nil, nil
}

func isIntegerText(num string) bool {
	return !strings.ContainsAny(num, ".eE")
}

// checker collects one field per failing path, the first rule met, whether
// or not the envelope can carry its path.
type checker struct {
	seen map[string]bool
	out  []errcode.Field
}

func (c *checker) add(path string, code errcode.Code) {
	c.addField(errcode.Field{Path: path, Code: code})
}

func (c *checker) addRange(path string, r *errcode.Range) {
	c.addField(errcode.Field{Path: path, Code: errcode.FieldRange, Range: r})
}

func (c *checker) addField(f errcode.Field) {
	if c.seen[f.Path] {
		return
	}
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	c.seen[f.Path] = true
	c.out = append(c.out, f)
}

func memberPath(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "." + name
}

// elementPath is key as an element of the map at parent, or parent itself
// when key cannot be an element in errcode's grammar.
func elementPath(parent, key string) string {
	if !(errcode.Field{Path: "a[" + key + "]", Code: errcode.FieldMalformed}).Valid() {
		return parent
	}
	return parent + "[" + key + "]"
}

// strictJSON refuses what encoding/json reads leniently: a repeated member
// name (RFC 8259 section 4), which it settles by the last value, and invalid
// UTF-8 or an unpaired surrogate escape (sections 8.1, 8.2), which it reads as
// U+FFFD. It answers nil for any other syntax fault, the decoders' to refuse.
func strictJSON(b []byte, t reflect.Type, side jsonshape.Side) *errcode.Field {
	dec, se := strictFault(b)
	if se == nil {
		return nil
	}
	return &errcode.Field{Path: pointerPath(dec, se.JSONPointer, t, side), Code: errcode.FieldMalformed}
}

// strictFault is strictJSON's fault in b and the decoder that read to it,
// or nil for a b with none.
func strictFault(b []byte) (*jsontext.Decoder, *jsontext.SyntacticError) {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	se, ok := errors.AsType[*jsontext.SyntacticError](readTokens(dec))
	if !ok || readTokens(jsontext.NewDecoder(bytes.NewReader(b),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))) != io.EOF {
		return nil, nil
	}
	return dec, se
}

// readTokens reads dec to its first error, io.EOF after the last value.
func readTokens(dec *jsontext.Decoder) error {
	for {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
	}
}

// pointerPath converts p, a JSON Pointer into dec's open values of a t
// crossing on side, to a field path (typedPath).
func pointerPath(dec *jsontext.Decoder, p jsontext.Pointer, t reflect.Type, side jsonshape.Side) string {
	return typedPath(t, side, slices.Collect(p.Tokens()), func(level int) bool {
		kind, _ := dec.StackIndex(level + 1)
		return kind == '['
	})
}

// jsonErrorPath is where encoding/json's refusal of a t points, as the field
// path jsonx.Fault renders: declared members only, and a map key written
// where errcode's grammar takes it as an element, else the path ends at the
// map, as elementPath does, and at a map whose values hold members. It is
// empty where t holds an interface or a type that decodes itself outside
// jsonx's standard-library set, which jsonx.Fault does not place.
func jsonErrorPath(err error, t reflect.Type) string {
	f, ok := jsonx.Fault(err, t)
	if !ok {
		return ""
	}
	return f.Path(func(key string) (string, bool) { return key, elementPath("a", key) != "a" })
}

// typedPath joins tokens, a path into a value of type t on side, as a field path: a
// token under a struct is a member, under a slice or array an index, and
// under a map an element (elementPath, which ends the path when the key
// cannot be one); under a map of values with no members, the rest is one key.
// Where t does not reach, a token is an index when isList says so, else a
// member. A nil t reaches nowhere.
func typedPath(t reflect.Type, side jsonshape.Side, tokens []string, isList func(level int) bool) string {
	path := ""
	for i := 0; i < len(tokens); i++ {
		t = reachable(t, side)
		switch kind := kindOf(t); {
		case kind == reflect.Map:
			key := tokens[i]
			if !hasMembers(t.Elem()) {
				key, i = strings.Join(tokens[i:], "."), len(tokens)
			}
			next := elementPath(path, key)
			if next == path {
				return path
			}
			path, t = next, t.Elem()
		case kind == reflect.Slice || kind == reflect.Array || t == nil && isList(i):
			path = path + "[" + tokens[i] + "]"
			if t != nil {
				t = t.Elem()
			}
		default:
			path, t = memberPath(path, tokens[i]), memberType(t, tokens[i])
		}
	}
	return path
}

// reachable is t once its pointers and its Nulls on side are opened, or
// nil where a path cannot follow it: nil, a cycle of them, an interface or
// a type with its own JSON form on side.
func reachable(t reflect.Type, side jsonshape.Side) reflect.Type {
	if t == nil {
		return nil
	}
	t, ends := through(t, side)
	if !ends || t.Kind() == reflect.Interface || jsonshape.CodecsOf(t).On(side) == jsonshape.CodecJSON {
		return nil
	}
	return t
}

func kindOf(t reflect.Type) reflect.Kind {
	if t == nil {
		return reflect.Invalid
	}
	return t.Kind()
}

// hasMembers reports whether a value of t holds members or items a path can
// name below it.
func hasMembers(t reflect.Type) bool {
	switch deref(t).Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Interface:
		return true
	default:
		return false
	}
}

// memberType is struct t's member name's type, nil where t names none.
func memberType(t reflect.Type, name string) reflect.Type {
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	m, ok := jsonMembers(t)[name]
	if !ok {
		return nil
	}
	return m.t
}

// boundWalk reads a body's JSON tokens against the Go types of its side: on
// jsonshape.SideRead the types it decodes into, through the methods that read
// them, and on jsonshape.SideWrite the form encoding/json writes for them,
// through the methods that write them. It holds each member a struct declares,
// by its exact name, present unless optional and null only where Go holds nil
// off a request's pointer member, each union's case, each own decoder's
// verdict on jsonshape.SideRead, and the bound and Values methods. It notes
// the Refusal code each path's type names. It reads the JSON text, so a text
// type's bound is held on its text, and it holds no decoded copy of the body.
type boundWalk struct {
	err      error
	refusals map[string]errcode.Code
	dec      *jsontext.Decoder
	src      []byte // dec's input, which InputOffset indexes
	// fields is every refusal met, each object's in the order of its
	// members' names, as the paths sort; out is fields, one per path.
	fields []errcode.Field
	out    []errcode.Field
	segs   []segment
	// side is the side b crosses: jsonshape.SideRead holds a request to the
	// methods that read each type, jsonshape.SideWrite an answer to those that
	// write it.
	side jsonshape.Side
	// own runs a type's own JSON reader where the request's decode did not
	// run it to an answer the walk can use: after the decode failed, since
	// its one refusal places at most one path, and on a union case member
	// the decode never read as the case's type.
	own bool
}

// segment is the refusals walking one member added, at fields[start:end].
// An object's segments sort by group, then key, then sub, the order the
// rules met each path: unknown members before declared ones, and a map's
// keys before its values.
type segment struct {
	key        string
	group, sub int
	start, end int
}

// walkOptions read what encoding/json reads; strictJSON refuses the rest
// before the binder's walk.
var walkOptions = []jsontext.Options{jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)}

var errNotOneValue = errors.New("the body is not one JSON value")

// walk holds b, one JSON value, to t, reporting false when b reads as none.
func (w *boundWalk) walk(t reflect.Type, b []byte) bool {
	w.src, w.dec = b, jsontext.NewDecoder(bytes.NewBuffer(b), walkOptions...)
	w.value(t, "")
	if _, err := w.dec.ReadToken(); w.err == nil && !errors.Is(err, io.EOF) {
		w.err = errNotOneValue
	}
	if w.err != nil {
		return false
	}
	var c checker
	for _, f := range w.fields {
		c.addField(f)
	}
	w.out = c.out
	return true
}

func (w *boundWalk) add(path string, code errcode.Code) {
	w.fields = append(w.fields, errcode.Field{Path: path, Code: code})
}

func (w *boundWalk) addRange(path string, r *errcode.Range) {
	w.fields = append(w.fields, errcode.Field{Path: path, Code: errcode.FieldRange, Range: r})
}

func (w *boundWalk) peek() jsontext.Kind {
	if w.err != nil {
		return 0
	}
	kind := w.dec.PeekKind()
	if kind == 0 {
		w.err = errNotOneValue
	}
	return kind
}

// more reports whether the open object or array holds another member.
func (w *boundWalk) more() bool {
	kind := w.peek()
	return kind != 0 && kind != '}' && kind != ']'
}

func (w *boundWalk) read() jsontext.Token {
	if w.err != nil {
		return jsontext.Token{}
	}
	tok, err := w.dec.ReadToken()
	w.err = err
	return tok
}

func (w *boundWalk) skip() {
	if w.err == nil {
		w.err = w.dec.SkipValue()
	}
}

// readValue answers the next value's text, a slice of w.src.
func (w *boundWalk) readValue() []byte {
	if w.err != nil {
		return nil
	}
	v, err := w.dec.ReadValue()
	if w.err = err; err != nil {
		return nil
	}
	end := int(w.dec.InputOffset())
	return w.src[end-len(v) : end]
}

// within walks src, one JSON value inside w.src, with fn.
func (w *boundWalk) within(src []byte, fn func()) {
	dec, outer := w.dec, w.src
	w.src, w.dec = src, jsontext.NewDecoder(bytes.NewBuffer(src), walkOptions...)
	fn()
	w.dec, w.src = dec, outer
}

// inOrder sorts the segments pushed since base, which hold every refusal
// added since start, and puts those refusals in their order.
func (w *boundWalk) inOrder(start, base int) {
	segs := w.segs[base:]
	w.segs = w.segs[:base]
	if len(w.fields) == start {
		return
	}
	slices.SortStableFunc(segs, func(a, b segment) int {
		return cmp.Or(cmp.Compare(a.group, b.group), cmp.Compare(a.key, b.key), cmp.Compare(a.sub, b.sub))
	})
	sorted := make([]errcode.Field, 0, len(w.fields)-start)
	for _, s := range segs {
		sorted = append(sorted, w.fields[s.start:s.end]...)
	}
	w.fields = append(w.fields[:start], sorted...)
}

// applyRefusals gives each refused path the code its type's Refusal
// names, keeping its range only when that code is range.
func (w *boundWalk) applyRefusals() {
	for i := range w.out {
		if code, ok := w.refusals[w.out[i].Path]; ok {
			w.out[i].Code = code
			if code != errcode.FieldRange {
				w.out[i].Range = nil
			}
		}
	}
}

// codec is t's codec on the walk's side.
func (w *boundWalk) codec(t reflect.Type) jsonshape.Codec { return jsonshape.CodecsOf(t).On(w.side) }

func (w *boundWalk) value(t reflect.Type, path string) {
	kind := w.peek()
	if kind == 'n' && !nilable(t) && w.codec(t) != jsonshape.CodecJSON {
		// encoding/json leaves a zero value for null, skipping every
		// required member below it.
		w.add(path, errcode.FieldRequired)
		w.skip()
		return
	}
	if kind == 'n' && t.Kind() == reflect.Pointer {
		// encoding/json writes a nil pointer as null and reads null into
		// one as nil, holding nothing it points to, so no rule of that
		// type is walked: not its reader, nor a Count's least items. A
		// member's Refusal, registered before (register), still names
		// the code of a refusal met at its path, such as a request's
		// omit-only null.
		w.skip()
		return
	}
	t = deref(t)
	if elem, ok := nullElem(t, w.side); ok {
		if kind == 'n' {
			w.skip()
		} else {
			w.value(elem, path)
		}
		return
	}
	if r, ok := methodOf[refuser](t); ok {
		// t's Refusal names the code of the refusals met at path, but a
		// map key's own (mapMembers).
		w.refusals[path] = errcode.Code(r.Refusal())
	}
	switch c := w.codec(t); {
	case c == jsonshape.CodecJSON:
		w.ownJSON(t, path)
	case kind == 'n':
		w.skip()
		w.null(t, path)
	case c == jsonshape.CodecText:
		w.text(t, kind, path)
	case t == jsonNumberType:
		w.number(kind, path)
	case !kindFits(t, kind, w.side):
		w.add(path, errcode.FieldMalformed)
		w.skip()
	default:
		w.typed(t, kind, path)
	}
}

func (w *boundWalk) typed(t reflect.Type, kind jsontext.Kind, path string) {
	switch t.Kind() {
	case reflect.String:
		w.text(t, kind, path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		w.integer(t, path)
	case reflect.Float32, reflect.Float64:
		w.float(t, path)
	case reflect.Slice, reflect.Array:
		if kind == '"' {
			// kindFits admits a string only for a byte slice (isBytes).
			w.bytes(path)
		} else {
			w.list(t, path)
		}
	case reflect.Map:
		w.mapMembers(t, path)
	case reflect.Struct:
		w.object(t, path)
	default:
		w.skip()
	}
}

// kindFits reports whether a JSON value of kind is one t carries on side,
// as a union case's json.RawMessage member need not be.
func kindFits(t reflect.Type, kind jsontext.Kind, side jsonshape.Side) bool {
	switch t.Kind() {
	case reflect.String:
		return kind == '"'
	case reflect.Bool:
		return kind == 't' || kind == 'f'
	case reflect.Float32, reflect.Float64:
		return kind == '0'
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return kind == '0'
	case reflect.Slice:
		if isBytes(t, side) {
			return kind == '"'
		}
		return kind == '['
	case reflect.Array:
		return kind == '['
	case reflect.Map, reflect.Struct:
		return kind == '{'
	default:
		return true
	}
}

// ownJSON holds a value whose type has its own form. On jsonshape.SideRead it
// runs the type's decoder when w.own. On jsonshape.SideWrite the strict JSON
// check alone holds it: its form is whatever its writer writes.
func (w *boundWalk) ownJSON(t reflect.Type, path string) {
	if w.side == jsonshape.SideWrite || !w.own {
		w.skip()
		return
	}
	b := w.readValue()
	if w.err == nil && json.Unmarshal(b, reflect.New(t).Interface()) != nil {
		w.add(path, errcode.FieldMalformed)
	}
}

// null refuses a null under a Count of at least one item.
func (w *boundWalk) null(t reflect.Type, path string) {
	if c, ok := methodOf[counted](t); ok && t.Kind() == reflect.Slice {
		if lo, _ := c.Count(); lo >= 1 {
			w.add(path, errcode.FieldRequired)
		}
	}
}

func (w *boundWalk) text(t reflect.Type, kind jsontext.Kind, path string) {
	if kind != '"' {
		// encoding/json reads a text type from a JSON string alone.
		w.add(path, errcode.FieldMalformed)
		w.skip()
		return
	}
	tok := w.read()
	// A request's text is read by its type's text reader, as ownJSON reads
	// a JSON form; an answer's is held to its rules alone.
	reads := w.side == jsonshape.SideRead && jsonshape.CodecsOf(t).Read == jsonshape.CodecText
	if w.err == nil && (reads || textRuled(t)) {
		w.textRules(t, tok.String(), path, reads)
	}
}

// textRuled reports whether t declares Bytes or Values, the rules a text
// of t is held to.
func textRuled(t reflect.Type) bool {
	return hasMethod[byteBound](t) || hasMethod[enumerated](t)
}

// textRules holds s, a text of type t, to t's Bytes and Values, then, when
// reads, to the UnmarshalText of a new t, answering the value that method
// read and true; nil and false when no reader ran or s broke a rule.
func (w *boundWalk) textRules(t reflect.Type, s, path string, reads bool) (any, bool) {
	if b, ok := methodOf[byteBound](t); ok {
		if lo, hi := b.Bytes(); len(s) < lo || len(s) > hi {
			w.addRange(path, span(int64(lo), int64(hi), errcode.RangeBytes))
			return nil, false
		}
	}
	if e, ok := methodOf[enumerated](t); ok && !slices.Contains(e.Values(), s) {
		w.add(path, errcode.FieldEnum)
		return nil, false
	}
	if !reads {
		return nil, false
	}
	v := reflect.New(t)
	u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v)
	if !ok {
		return nil, false
	}
	if u.UnmarshalText([]byte(s)) != nil {
		w.add(path, errcode.FieldMalformed)
		return nil, false
	}
	return v.Elem().Interface(), true
}

// bytes holds a byte slice's JSON string to base64 text, the form
// encoding/json writes and reads.
func (w *boundWalk) bytes(path string) {
	tok := w.read()
	if _, err := base64.StdEncoding.DecodeString(tok.String()); w.err == nil && err != nil {
		w.add(path, errcode.FieldMalformed)
	}
}

// integer holds an integer's JSON number to t's range. A fraction, an
// exponent and an unsigned -0 are refused on both sides, as encoding/json
// refuses each, and on jsonshape.SideWrite any other spelling it never writes.
func (w *boundWalk) integer(t reflect.Type, path string) {
	tok := w.read()
	switch {
	case w.err != nil:
	case !isIntegerText(tok.String()), w.side == jsonshape.SideWrite && !isDecimalInteger(tok.String()),
		isUnsignedKind(t) && tok.String() == "-0":
		w.add(path, errcode.FieldMalformed)
	default:
		w.integerText(t, tok.String(), path)
	}
}

// float holds a float's JSON number to t's size, as encoding/json does.
func (w *boundWalk) float(t reflect.Type, path string) {
	tok := w.read()
	if w.err != nil {
		return
	}
	if _, err := strconv.ParseFloat(tok.String(), t.Bits()); err != nil {
		w.add(path, errcode.FieldMalformed)
	}
}

// integerText holds num, an integer's JSON text, to t's Range, else to its
// kind's.
func (w *boundWalk) integerText(t reflect.Type, num, path string) {
	n, ok := new(big.Int).SetString(num, 10)
	lo, hi := kindBounds(t)
	if r, declared := methodOf[ranged](t); declared {
		l, h := r.Range()
		lo, hi = big.NewInt(l), big.NewInt(h)
	}
	if ok && n.Cmp(lo) >= 0 && n.Cmp(hi) <= 0 {
		return
	}
	var r *errcode.Range
	if lo.IsInt64() && hi.IsInt64() {
		r = span(lo.Int64(), hi.Int64(), errcode.RangeValue)
	}
	w.addRange(path, r)
}

// kindBounds is the least and greatest value integer kind t holds.
func kindBounds(t reflect.Type) (lo, hi *big.Int) {
	if t.Kind() >= reflect.Uint && t.Kind() <= reflect.Uintptr {
		return big.NewInt(0), new(big.Int).SetUint64(math.MaxUint64 >> (64 - t.Bits()))
	}
	return big.NewInt(-1 << (t.Bits() - 1)), big.NewInt(1<<(t.Bits()-1) - 1)
}

// list walks a JSON array's items, its Count refusal ahead of theirs, and
// on jsonshape.SideWrite holds an array type to its exact length, which
// encoding/json writes.
func (w *boundWalk) list(t reflect.Type, path string) {
	w.read()
	start, n := len(w.fields), 0
	set := isSet(t)
	var members map[string]bool
	if set {
		members = map[string]bool{}
	}
	for ; w.more(); n++ {
		w.item(t, path, n, members)
	}
	w.read()
	if t.Kind() == reflect.Array && w.side == jsonshape.SideWrite && n != t.Len() {
		w.add(path, errcode.FieldMalformed)
	}
	if set {
		n = len(members)
	}
	if c, ok := methodOf[counted](t); ok && t.Kind() == reflect.Slice {
		if lo, hi := c.Count(); n < lo || n > hi {
			f := errcode.Field{Path: path, Code: errcode.FieldRange, Range: span(int64(lo), int64(hi), errcode.RangeItems)}
			w.fields = slices.Insert(w.fields, start, f)
		}
	}
}

// item walks item n of list t at path, counting a set's member in members (nil
// for a list that is no set). On jsonshape.SideRead an array's item past its
// length goes unchecked, as encoding/json discards it.
func (w *boundWalk) item(t reflect.Type, path string, n int, members map[string]bool) {
	at := path + "[" + strconv.Itoa(n) + "]"
	switch {
	case t.Kind() == reflect.Array && w.side == jsonshape.SideRead && n >= t.Len():
		w.readValue()
	case members == nil:
		w.value(t.Elem(), at)
	default:
		raw := w.readValue()
		w.within(raw, func() { w.value(t.Elem(), at) })
		members[jsonMemberText(t.Elem(), raw)] = true
	}
}

// object walks struct t's members by their exact JSON name, an embedded
// struct's as t's own, refusing a member the struct lacks on
// jsonshape.SideRead, since encoding/json would match it without case.
func (w *boundWalk) object(t reflect.Type, path string) {
	members := jsonMembers(t)
	if u, ok := methodOf[unioned](t); ok {
		w.union(u, members, path)
		return
	}
	w.read()
	start, base := len(w.fields), len(w.segs)
	present := map[string]bool{}
	for w.more() {
		name := w.read().String()
		s, group := len(w.fields), 1
		if f, known := members[name]; known {
			present[name] = true
			w.member(f, memberPath(path, name))
		} else {
			group = 0
			if w.side == jsonshape.SideRead {
				w.add(memberPath(path, name), errcode.FieldUnknown)
			}
			w.skip()
		}
		w.segs = append(w.segs, segment{key: name, group: group, start: s, end: len(w.fields)})
	}
	w.read()
	for name, f := range members {
		if !present[name] {
			s := len(w.fields)
			w.absent(f, memberPath(path, name))
			w.segs = append(w.segs, segment{key: name, group: 1, start: s, end: len(w.fields)})
		}
	}
	w.inOrder(start, base)
}

// stashed is one member of an object read whole: its name and its text.
type stashed struct {
	name string
	text []byte
}

// union holds the object to the case its tag names: the tag a string
// naming a case, and every other member one that case takes, as the case's
// type reads it. It reads the object whole first, since the tag may come
// last.
func (w *boundWalk) union(u unioned, members map[string]jsonMember, path string) {
	var stash []stashed
	w.read()
	for w.more() {
		name := w.read().String()
		stash = append(stash, stashed{name, w.readValue()})
	}
	w.read()
	slices.SortStableFunc(stash, func(a, b stashed) int { return cmp.Compare(a.name, b.name) })
	tag, cases := u.Cases()
	ct, ok := cases[tagValue(stash, tag)]
	if !ok {
		w.add(memberPath(path, tag), errcode.FieldUnion)
		return
	}
	own := jsonMembers(ct)
	for _, m := range stash {
		_, inCase := own[m.name]
		_, known := members[m.name]
		switch {
		case m.name == tag || inCase:
		case known:
			w.add(memberPath(path, m.name), errcode.FieldUnion)
		case w.side == jsonshape.SideRead:
			w.add(memberPath(path, m.name), errcode.FieldUnknown)
		}
	}
	outer := w.own
	for _, name := range slices.Sorted(maps.Keys(own)) {
		f, at := own[name], memberPath(path, name)
		i, found := slices.BinarySearchFunc(stash, name, func(m stashed, n string) int { return cmp.Compare(m.name, n) })
		if !found {
			w.absent(f, at)
			continue
		}
		// The union's decode ran no reader of the case type for a member it
		// does not carry, one it holds as raw JSON for a case type that is
		// not, or a null it took into a pointer, which encoding/json sets nil.
		slot, carried := members[name]
		w.own = outer || !carried || deref(slot.t) == rawMessageType && deref(f.t) != rawMessageType ||
			slot.t.Kind() == reflect.Pointer && jsontext.Value(stash[i].text).Kind() == 'n'
		w.within(stash[i].text, func() { w.member(f, at) })
	}
	w.own = outer
}

// tagValue is the string stash's tag member holds, or "" where it holds
// none, which names no case.
func tagValue(stash []stashed, tag string) string {
	i, found := slices.BinarySearchFunc(stash, tag, func(m stashed, n string) int { return cmp.Compare(m.name, n) })
	if !found || len(stash[i].text) == 0 || stash[i].text[0] != '"' {
		return ""
	}
	s, err := jsontext.AppendUnquote(nil, stash[i].text)
	if err != nil {
		return ""
	}
	return string(s)
}

func (w *boundWalk) register(f jsonMember, at string) {
	if r, ok := methodOf[refuser](deref(f.t)); ok {
		w.refusals[at] = errcode.Code(r.Refusal())
	}
}

// absent refuses f left out unless a request may leave it out, or on
// jsonshape.SideWrite an answer may.
func (w *boundWalk) absent(f jsonMember, at string) {
	w.register(f, at)
	optional := RequestMemberOptional(f.Member)
	if w.side == jsonshape.SideWrite {
		optional = f.MayOmitOnWrite()
	}
	if !optional {
		w.add(at, errcode.FieldRequired)
	}
}

// member walks f's value, a ",string" one inside its string on a side
// that quotes it, after refusing a null f does not take. A request's
// pointer member is omit-only, since encoding/json reads its null as
// absent, except a *Null, whose null and absence mean the same; a member
// whose type has its own form on the side may be null.
func (w *boundWalk) member(f jsonMember, at string) {
	w.register(f, at)
	kind, quoted := w.peek(), f.QuotedOn(w.side)
	switch {
	case kind == 'n' && f.Pointer && w.side == jsonshape.SideRead && !isNull(deref(f.t)):
		w.add(at, errcode.FieldMalformed)
		w.skip()
	case kind == 'n' && !nilable(f.t) && w.codec(f.t) != jsonshape.CodecJSON:
		w.add(at, errcode.FieldRequired)
		w.skip()
	case kind == 'n' || !quoted:
		w.value(f.t, at)
	default:
		w.quoted(f, at)
	}
}

// quoted walks a ",string" member's value inside its JSON string, as
// encoding/json reads it: a string's own JSON string literal, an integer's
// decimal digits, a float's or json.Number's JSON number, or true or false.
func (w *boundWalk) quoted(f jsonMember, at string) {
	if w.peek() != '"' {
		w.add(at, errcode.FieldMalformed)
		w.skip()
		return
	}
	s := w.read().String()
	text := []byte(s)
	var ok bool
	switch ft := deref(f.t); {
	case ft.Kind() == reflect.String && ft != jsonNumberType:
		inner, err := jsontext.AppendUnquote(nil, text)
		if err == nil {
			text, err = jsontext.AppendQuote(nil, inner)
		}
		ok = err == nil
	case isIntegerKind(ft) || isUnsignedKind(ft):
		ok = isDecimalInteger(s)
	case ft.Kind() == reflect.Bool:
		_, ok = parseJSONBool(s)
	default:
		ok = isJSONNumber(s)
	}
	if !ok {
		w.add(at, errcode.FieldMalformed)
		return
	}
	w.within(text, func() { w.value(f.t, at) })
}

// isNull reports whether a request reads t as a Null.
func isNull(t reflect.Type) bool {
	_, ok := nullElem(t, jsonshape.SideRead)
	return ok
}

// nilable reports whether encoding/json reads null into t as nil, not as a
// refused or zero value.
func nilable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	default:
		return false
	}
}

// jsonMember is a JSON member the walk reads, with its field's type.
type jsonMember struct {
	t reflect.Type
	jsonshape.Member
}

// RequestMemberOptional reports whether a request may leave m out: under an
// omit option that applies (Omittable), or as a pointer, which
// encoding/json leaves nil. Promotion through an embedded pointer adds no
// optionality: a member it promotes is required unless its own field is
// optional.
func RequestMemberOptional(m jsonshape.Member) bool { return m.Omittable || m.Pointer }

// mapMembers walks a map's members: each name held to the key type's plan on
// the walk's side (jsonshape.PlanKeyOf), then its value to the element type. A
// key's failure keeps its built-in code: the Refusal the value walk registers
// at its path names the value's failures alone. On jsonshape.SideRead it
// refuses a later name of one key, where the type's reader reads two names as
// one Go key and encoding/json would merge their entries: of the names reading
// as one key it keeps the first in lexical order and refuses the rest in that
// order, whatever order the body sends them in.
func (w *boundWalk) mapMembers(t reflect.Type, path string) {
	w.read()
	start, base := len(w.fields), len(w.segs)
	plan, _ := jsonshape.PlanKeyOf(t.Key(), w.side)
	mapCode, mapRefuses := w.refusals[path]
	var same map[any][]string
	var failed []string // the paths a key failed at
	for w.more() {
		k := w.read().String()
		at, s := elementPath(path, k), len(w.fields)
		if key, ok := w.mapKey(plan, t.Key(), k, at); ok {
			if same == nil {
				same = map[any][]string{}
			}
			same[key] = append(same[key], k)
		}
		if len(w.fields) > s {
			failed = append(failed, at)
		}
		w.segs = append(w.segs, segment{key: k, start: s, end: len(w.fields)})
		s = len(w.fields)
		w.value(t.Elem(), at)
		w.segs = append(w.segs, segment{key: k, group: 1, start: s, end: len(w.fields)})
	}
	w.read()
	failed = append(failed, w.laterNames(path, same)...)
	for _, at := range failed {
		// A name that is no element is reported at the map's own path,
		// whose Refusal is the map's.
		if at == path && mapRefuses {
			w.refusals[at] = mapCode
		} else {
			delete(w.refusals, at)
		}
	}
	w.inOrder(start, base)
}

// laterNames refuses, of the names reading as one key in same, each but
// the first in lexical order, in that order, and answers their paths.
func (w *boundWalk) laterNames(path string, same map[any][]string) []string {
	var out []string
	for _, keys := range same {
		slices.Sort(keys)
		for _, k := range slices.Compact(keys)[1:] {
			at, s := elementPath(path, k), len(w.fields)
			w.add(at, errcode.FieldMalformed)
			out = append(out, at)
			w.segs = append(w.segs, segment{key: k, sub: 1, start: s, end: len(w.fields)})
		}
	}
	return out
}

// mapKey holds k, a name of a key of type kt, to plan, kt's plan on the walk's
// side: a string's or text name to kt's Bytes and Values, then through
// UnmarshalText where the plan reads, on jsonshape.SideRead alone, and a
// decimal to its one spelling within kt's kind and Range. A refused plan
// refuses every name, as Derive refuses the type. Where the plan reads it
// answers the key the reader read, and true, as another name may read as that
// key; a key holding an interface has a refused plan, so each key answered is
// one Go can hash.
func (w *boundWalk) mapKey(plan jsonshape.KeyPlan, kt reflect.Type, k, at string) (any, bool) {
	switch plan.Form {
	case jsonshape.KeyLiteral, jsonshape.KeyText:
		return w.textRules(kt, k, at, plan.Method == jsonshape.MethodUnmarshalText)
	case jsonshape.KeyDecimal:
		n, ok := new(big.Int).SetString(k, 10)
		lo, hi := kindBounds(kt)
		if !ok || !isDecimalInteger(k) || n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
			w.add(at, errcode.FieldMalformed)
			return nil, false
		}
		w.integerText(kt, k, at)
	default:
		w.add(at, errcode.FieldMalformed)
	}
	return nil, false
}

// jsonMembers is struct t's members by name, as jsonshape.Select selects them,
// each with its field's type. The answer is a fact of t, kept for the
// process, so its callers only read it.
func jsonMembers(t reflect.Type) map[string]jsonMember {
	if v, ok := memberSets.Load(t); ok {
		if m, ok := v.(map[string]jsonMember); ok {
			return m
		}
	}
	members, _ := jsonshape.Select(t, jsonshape.Fields)
	out := make(map[string]jsonMember, len(members))
	for _, m := range members {
		out[m.Name] = jsonMember{t.FieldByIndex(m.Path).Type, m}
	}
	memberSets.Store(t, out)
	return out
}

// memberSets holds jsonMembers' answer for each type it has read.
var memberSets sync.Map

// jsonNumberType is json.Number, a string type encoding/json writes as a
// JSON number, and under ",string" as a quoted one.
var jsonNumberType = reflect.TypeFor[json.Number]()

// number walks a json.Number's value, which encoding/json writes as a JSON
// number.
func (w *boundWalk) number(kind jsontext.Kind, path string) {
	if kind != '0' {
		w.add(path, errcode.FieldMalformed)
	}
	w.skip()
}

// decodeProblem names a field of struct t encoding/json cannot carry on side
// as it does on the other: an exported field of t or of a struct it flattens
// with no json name and the embed option on a type that is no struct, which
// the default Go 1.27 build carries as the struct's unknown members (a map or
// a jsontext.Value) or refuses, and on jsonshape.SideRead a member that is,
// or is promoted through, an embedded pointer under an unexported name,
// which decoding cannot allocate. A type with its own form on side is left
// to its method.
func decodeProblem(t reflect.Type, side jsonshape.Side) string {
	if t.Kind() != reflect.Struct || jsonshape.CodecsOf(t).On(side) != jsonshape.CodecKind {
		return ""
	}
	var problem string
	members, _ := jsonshape.Select(t, func(s reflect.Type) []jsonshape.Field[reflect.Type] {
		fs := jsonshape.Fields(s)
		for _, f := range fs {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if problem == "" && f.Exported && f.Struct == nil && name == "" && hasOption(opts, "embed") {
				problem = fmt.Sprintf("type %s has field %s with the embed option on a type that is no struct, which encoding/json versions read differently; drop the option", s, f.Name)
			}
		}
		return fs
	})
	if problem != "" || side == jsonshape.SideWrite {
		return problem
	}
	for _, m := range members {
		if p := unexportedPointerProblem(t, m); p != "" {
			return p
		}
	}
	return ""
}

// unexportedPointerProblem refuses struct t's member m when it is, or is
// promoted through, an embedded pointer under an unexported name, which
// encoding/json cannot allocate to decode into.
func unexportedPointerProblem(t reflect.Type, m jsonshape.Member) string {
	for n := range m.Path {
		f := t.FieldByIndex(m.Path[:n+1])
		if !f.Anonymous || f.IsExported() || f.Type.Kind() != reflect.Pointer {
			continue
		}
		how := "is"
		if n < len(m.Path)-1 {
			how = "is promoted through"
		}
		return fmt.Sprintf("type %s has member %q, which %s the embedded pointer %s to %s under an unexported name, which encoding/json cannot allocate to decode into; embed it under an exported type name, or by value", t, m.Name, how, f.Name, f.Type.Elem())
	}
	return ""
}

// ambiguousProblem names the JSON members struct t drops as ambiguous,
// which a document could require while encoding/json reads none; a type
// that reads its own JSON reads no member.
func ambiguousProblem(t reflect.Type) string {
	if t.Kind() != reflect.Struct || jsonshape.CodecsOf(t).Read != jsonshape.CodecKind {
		return ""
	}
	if _, names := jsonshape.Select(t, jsonshape.Fields); len(names) > 0 {
		return fmt.Sprintf("type %s has JSON members %q that two embedded fields name at one depth, which encoding/json drops; name each once", t, names)
	}
	return ""
}

func isIntegerKind(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return true
	default:
		return false
	}
}

func isUnsignedKind(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	default:
		return false
	}
}

// parseJSONBool reads s, JSON's true or false.
func parseJSONBool(s string) (v, ok bool) {
	switch s {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// isJSONNumber reports whether s is one JSON number and nothing else, which
// starts with a minus or a digit and ends with a digit.
func isJSONNumber(s string) bool {
	return s != "" && (s[0] == '-' || isDigit(s[0])) && isDigit(s[len(s)-1]) && jsontext.Value(s).IsValid()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isDecimalInteger reports s in the one spelling a ",string" integer and an
// integer map key take, the one encoding/json writes: an optional minus,
// then digits with no leading zero, and 0 alone, never "-0".
func isDecimalInteger(s string) bool {
	d := strings.TrimPrefix(s, "-")
	return d != "" && strings.Trim(d, "0123456789") == "" && (d[0] != '0' || s == "0")
}
