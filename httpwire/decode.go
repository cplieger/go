package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"encoding"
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
	"unicode/utf8"

	"github.com/cplieger/go/errcode"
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
		if text != "true" && text != "false" {
			return &errcode.Field{Code: errcode.FieldMalformed}
		}
		v.SetBool(text == "true")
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
	if lo >= -maxSafeInteger && lo <= maxSafeInteger {
		r.Min = &lo
	}
	if hi >= -maxSafeInteger && hi <= maxSafeInteger {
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

// sentQuery answers every key r's query string carries, with its values
// in request order, as far as the string parses.
func sentQuery(r *http.Request) map[string][]string {
	vals, _ := url.ParseQuery(r.URL.RawQuery)
	return vals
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
// refused element by its index.
func queryList(qv reflect.Value, f *textField, given []string) []errcode.Field {
	var c checker
	m, _ := methodOf[counted](f.typ)
	lo, hi := m.Count()
	switch {
	case len(given) == 0 && f.optional:
		return nil
	case len(given) == 0:
		c.add(f.name, errcode.FieldRequired)
		return c.out
	case len(given) < lo:
		c.addRange(f.name, span(int64(lo), int64(hi), errcode.RangeItems))
		return c.out
	case len(given) > hi:
		// The envelope keeps the first maxFields entries.
		for i := hi; i < len(given) && len(c.out) < maxFields; i++ {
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
		qv.FieldByIndex(f.index).Set(list)
	}
	return c.out
}

// jsonMediaType refuses a body r does not send as application/json in
// UTF-8, the one encoding RFC 8259 section 8.1 allows between systems.
func jsonMediaType(r *http.Request) *Error {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		return &Error{Code: codeMediaType, Message: "the body is not sent as application/json"}
	}
	if cs, ok := params["charset"]; ok && !strings.EqualFold(cs, "utf-8") {
		return &Error{Code: codeMediaType, Message: "the body's charset is not utf-8"}
	}
	return nil
}

// uploadMediaType answers the RequestTypes entry r's Content-Type names,
// parameters aside; media types compare case-insensitively (RFC 9110
// section 8.3.1).
func uploadMediaType(r *http.Request, ep *Endpoint) (string, *Error) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err == nil && len(r.Header.Values("Content-Type")) == 1 {
		for _, t := range ep.RequestTypes {
			if media == mediaOf(t) {
				return t, nil
			}
		}
	}
	return "", &Error{
		Code: codeMediaType, Message: "the body is not sent as one of this request's media types",
		remediation: "Send the body with a Content-Type of " + strings.Join(ep.RequestTypes, " or ") + ".",
	}
}

// readBody reads r's body up to limit bytes.
func readBody(r *http.Request, limit int) ([]byte, *Error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	switch {
	case err != nil:
		return nil, &Error{Code: codeBadBody, Message: "the body could not be read"}
	case len(b) > limit:
		return nil, tooLarge(limit)
	}
	return b, nil
}

// wireJSON refuses a body that is not one I-JSON value (RFC 7493), the
// form the fingerprint canonicalizes, or answers nil.
const msgEmptyBody = "the body is empty"

func wireJSON(b []byte, t reflect.Type) *errcode.Field {
	if len(b) == 0 {
		return &errcode.Field{Code: errcode.FieldRequired}
	}
	f := strictJSON(b, t)
	if f == nil {
		f = nonCharacter(b, t)
	}
	if f == nil && !jsontext.Value(b).IsValid() {
		f = &errcode.Field{Code: errcode.FieldMalformed}
	}
	return f
}

// decodeBody reads ep's Request from b, one I-JSON value, held to its Go
// types: no unknown field, each required member present, and each type's
// bound methods. The decoder's own error stays in a DEBUG line, since its
// text names Go types.
func (a *API) decodeBody(ctx context.Context, b []byte, ep *Endpoint) (any, *Error) {
	v, refused, err := decodeAs(ep.Request, b, false)
	if len(refused) > 0 {
		if err != nil {
			a.log().DebugContext(ctx, "httpwire: a request body did not decode", "row", ep.Name, "error_type", errType(err))
		}
		return nil, &Error{Code: codeInvalidBody, Message: "the body does not match this request", Fields: writable(refused)}
	}
	return v, nil
}

// decodeAs decodes b, one JSON value, into a new t and holds it to t's
// types, answering the value or every refusal, with encoding/json's own
// error. An open walk admits members t lacks and leaves a pointer member
// optional only under an omit option, as an answer is read.
func decodeAs(t reflect.Type, b []byte, open bool) (v any, refused []errcode.Field, err error) {
	ptr := reflect.New(t)
	err = json.Unmarshal(b, ptr.Interface())
	w := boundWalk{refusals: map[string]errcode.Code{}, open: open}
	if raw, ok := decodeJSON(b); ok {
		w.value(t, raw, "")
	}
	if err != nil && len(w.out) == 0 {
		w.add(jsonErrorPath(err, t), errcode.FieldMalformed)
	}
	if len(w.out) > 0 {
		w.applyRefusals()
		return nil, w.out, err
	}
	return ptr.Elem().Interface(), nil, nil
}

// decodeJSON reads b as exactly one JSON value, numbers kept as their text.
func decodeJSON(b []byte) (v any, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return v, true
}

func sortedKeys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

func isIntegerText(num json.Number) bool {
	return !strings.ContainsAny(string(num), ".eE")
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
func strictJSON(b []byte, t reflect.Type) *errcode.Field {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	err := readTokens(dec)
	se, ok := errors.AsType[*jsontext.SyntacticError](err)
	if !ok || readTokens(jsontext.NewDecoder(bytes.NewReader(b),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))) != io.EOF {
		return nil
	}
	return &errcode.Field{Path: pointerPath(dec, se.JSONPointer, t), Code: errcode.FieldMalformed}
}

// nonCharacter refuses a noncharacter in a member name or a string, literal
// or escaped, which an I-JSON message must not hold (RFC 7493 section 2.1).
// b has passed strictJSON.
func nonCharacter(b []byte, t reflect.Type) *errcode.Field {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil
		}
		if tok.Kind() == '"' && strings.ContainsFunc(tok.String(), isNonCharacter) {
			return &errcode.Field{Path: pointerPath(dec, dec.StackPointer(), t), Code: errcode.FieldMalformed}
		}
	}
}

// isNonCharacter reports U+FDD0 to U+FDEF and the last two code points of
// every plane (Unicode section 23.7).
func isNonCharacter(r rune) bool {
	return r >= 0xFDD0 && r <= 0xFDEF || r&0xFFFE == 0xFFFE
}

// readTokens reads dec to its first error, io.EOF after the last value.
func readTokens(dec *jsontext.Decoder) error {
	for {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
	}
}

// pointerPath converts p, a JSON Pointer into dec's open values of a t, to
// a field path (typedPath).
func pointerPath(dec *jsontext.Decoder, p jsontext.Pointer, t reflect.Type) string {
	return typedPath(t, slices.Collect(p.Tokens()), func(level int) bool {
		kind, _ := dec.StackIndex(level + 1)
		return kind == '['
	})
}

// jsonErrorPath is where encoding/json's refusal of a t points, as a field
// path (typedPath); its Field joins the tokens with ".", a digit token past
// the first an index where t does not say.
func jsonErrorPath(err error, t reflect.Type) string {
	te, ok := errors.AsType[*json.UnmarshalTypeError](err)
	if !ok || te.Field == "" {
		return ""
	}
	tokens := strings.Split(te.Field, ".")
	return typedPath(t, tokens, func(level int) bool {
		_, notIndex := strconv.Atoi(tokens[level])
		return notIndex == nil && level > 0
	})
}

// typedPath joins tokens, a path into a value of type t, as a field path: a
// token under a struct is a member, under a slice or array an index, and
// under a map an element (elementPath, which ends the path when the key
// cannot be one); under a map of values with no members, the rest is one key.
// Where t does not reach, a token is an index when isList says so, else a
// member. A nil t reaches nowhere.
func typedPath(t reflect.Type, tokens []string, isList func(level int) bool) string {
	path := ""
	for i := 0; i < len(tokens); i++ {
		t = reachable(t)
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

// reachable is t with its pointers removed, or nil where a path cannot
// follow it: nil, an interface or a type decoding its own JSON.
func reachable(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	t = deref(t)
	if elem, ok := nullElem(t); ok {
		return reachable(elem)
	}
	if t.Kind() == reflect.Interface || reflect.PointerTo(t).Implements(jsonUnmarshalerType) {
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
	}
	return false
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

// boundWalk holds a body's JSON value, decoded with UseNumber, to the Go
// types it decodes into: each member a struct declares, by its exact name,
// present unless optional and null only where Go holds nil off a request's
// pointer member, each union's
// case, each own decoder's verdict, and the bound and Values methods. It
// notes the Refusal code each path's type names. It reads the JSON text, so
// a TextUnmarshaler's bound is held on the text it parses.
type boundWalk struct {
	refusals map[string]errcode.Code
	checker
	open bool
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

func (w *boundWalk) value(t reflect.Type, v any, path string) {
	if v == nil && !nilable(t) && !reflect.PointerTo(t).Implements(jsonUnmarshalerType) {
		// encoding/json leaves a zero value for null, skipping every
		// required member below it.
		w.add(path, errcode.FieldRequired)
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if w.nullValue(t, v, path) {
		return
	}
	if r, ok := methodOf[refuser](t); ok {
		w.refusals[path] = errcode.Code(r.Refusal())
	}
	switch {
	case reflect.PointerTo(t).Implements(jsonUnmarshalerType):
		w.ownJSON(t, v, path)
		return
	case v == nil:
		w.null(t, path)
		return
	case isTextType(t):
		w.text(t, v, path)
		return
	}
	if want := jsonKindProblem(t, v); want != "" {
		w.add(path, errcode.FieldMalformed)
		return
	}
	switch t.Kind() {
	case reflect.String:
		w.text(t, v, path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64:
		w.integer(t, v, path)
	case reflect.Slice, reflect.Array:
		w.list(t, v, path)
	case reflect.Map, reflect.Struct:
		m, _ := v.(map[string]any) // jsonKindProblem checked it
		w.object(t, m, path)
	}
}

// nullValue walks v, a Null's JSON value, as its T, reporting false when t
// is no Null.
func (w *boundWalk) nullValue(t reflect.Type, v any, path string) bool {
	elem, ok := nullElem(t)
	if ok && v != nil {
		w.value(elem, v, path)
	}
	return ok
}

// jsonKindProblem names the JSON kind t reads when v is another, as a
// union case's json.RawMessage member lets through; else "".
func jsonKindProblem(t reflect.Type, v any) string {
	var ok bool
	var want string
	switch t.Kind() {
	case reflect.String:
		_, ok = v.(string)
		want = "a string"
	case reflect.Bool:
		_, ok = v.(bool)
		want = "true or false"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64:
		_, ok = v.(json.Number)
		want = "a number"
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			_, ok = v.(string)
			want = "a base64 string"
		} else {
			_, ok = v.([]any)
			want = "an array"
		}
	case reflect.Map, reflect.Struct:
		_, ok = v.(map[string]any)
		want = "an object"
	default:
		return ""
	}
	if ok {
		return ""
	}
	return want
}

// ownJSON runs t's own JSON decoder on v, which encoding/json reports
// without a path.
func (w *boundWalk) ownJSON(t reflect.Type, v any, path string) {
	b, err := json.Marshal(v)
	u, _ := reflect.TypeAssert[json.Unmarshaler](reflect.New(t))
	if err == nil && u.UnmarshalJSON(b) != nil {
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

func (w *boundWalk) text(t reflect.Type, v any, path string) {
	s, ok := v.(string)
	if !ok {
		return
	}
	if b, ok := methodOf[byteBound](t); ok {
		if lo, hi := b.Bytes(); len(s) < lo || len(s) > hi {
			w.addRange(path, span(int64(lo), int64(hi), errcode.RangeBytes))
			return
		}
	}
	if e, ok := methodOf[enumerated](t); ok && !slices.Contains(e.Values(), s) {
		w.add(path, errcode.FieldEnum)
		return
	}
	if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](reflect.New(t)); ok && u.UnmarshalText([]byte(s)) != nil {
		w.add(path, errcode.FieldMalformed)
	}
}

// integer holds an integer to its type's Range, else to its kind's.
func (w *boundWalk) integer(t reflect.Type, v any, path string) {
	num, isNum := v.(json.Number)
	if !isNum || !isIntegerText(num) {
		return
	}
	n, ok := new(big.Int).SetString(string(num), 10)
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

func (w *boundWalk) list(t reflect.Type, v any, path string) {
	items, ok := v.([]any)
	if !ok {
		return
	}
	if c, ok := methodOf[counted](t); ok && t.Kind() == reflect.Slice {
		if lo, hi := c.Count(); len(items) < lo || len(items) > hi {
			w.addRange(path, span(int64(lo), int64(hi), errcode.RangeItems))
		}
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return
	}
	for i, item := range items {
		w.value(t.Elem(), item, path+"["+strconv.Itoa(i)+"]")
	}
}

// object walks a map's members, or struct t's by their exact JSON name, an
// embedded struct's as t's own, refusing a member the struct lacks, since
// encoding/json would match it without case, unless the walk is open.
func (w *boundWalk) object(t reflect.Type, m map[string]any, path string) {
	if t.Kind() == reflect.Map {
		w.mapKeys(t, m, path)
		for _, k := range sortedKeys(m) {
			w.value(t.Elem(), m[k], elementPath(path, k))
		}
		return
	}
	members := jsonMembers(t)
	if u, ok := methodOf[unioned](t); ok {
		w.union(u, members, m, path)
		return
	}
	for _, k := range sortedKeys(m) {
		if _, known := members[k]; !known && !w.open {
			w.add(memberPath(path, k), errcode.FieldUnknown)
		}
	}
	w.members(members, m, path)
}

// union holds m to the case its tag names: the tag a string naming a case,
// and every other member one that case takes, as the case's type reads it.
func (w *boundWalk) union(u unioned, members map[string]jsonMember, m map[string]any, path string) {
	tag, cases := u.Cases()
	at := memberPath(path, tag)
	v, isString := m[tag].(string)
	if !isString {
		w.add(at, errcode.FieldUnion)
		return
	}
	ct, ok := cases[v]
	if !ok {
		w.add(at, errcode.FieldUnion)
		return
	}
	own := jsonMembers(ct)
	for _, k := range sortedKeys(m) {
		_, inCase := own[k]
		_, known := members[k]
		switch {
		case k == tag || inCase:
		case known:
			w.add(memberPath(path, k), errcode.FieldUnion)
		case !w.open:
			w.add(memberPath(path, k), errcode.FieldUnknown)
		}
	}
	w.members(own, m, path)
}

// members walks each of members in m: absent only when optional, null only
// where Go holds nil.
func (w *boundWalk) members(members map[string]jsonMember, m map[string]any, path string) {
	for _, name := range slices.Sorted(maps.Keys(members)) {
		f, at := members[name], memberPath(path, name)
		ft := deref(f.t)
		if r, ok := methodOf[refuser](ft); ok {
			w.refusals[at] = errcode.Code(r.Refusal())
		}
		if v, ok := w.member(f, m, name, at); ok {
			w.value(f.t, v, at)
		}
	}
}

// member answers m's value for f, a ",string" integer read as its number,
// or false after refusing it absent or null where f takes neither. A
// request's pointer member is omit-only, since encoding/json reads its null
// as absent, except a *Null, whose null and absence mean the same; a member
// whose type decodes itself is handed its null.
func (w *boundWalk) member(f jsonMember, m map[string]any, name, at string) (any, bool) {
	v, present := m[name]
	switch {
	case !present:
		if !f.omittable && (w.open || !f.pointer) {
			w.add(at, errcode.FieldRequired)
		}
		return nil, false
	case v == nil && f.pointer && !w.open && !isNull(deref(f.t)):
		w.add(at, errcode.FieldMalformed)
		return nil, false
	case v == nil && !nilable(f.t) && !reflect.PointerTo(f.t).Implements(jsonUnmarshalerType):
		w.add(at, errcode.FieldRequired)
		return nil, false
	case v == nil || !f.quoted:
		return v, true
	}
	return w.quoted(f, v, at)
}

// quoted answers a ",string" member's value inside its JSON string, as
// encoding/json reads it: a string's own JSON text, or an integer's
// decimal digits.
func (w *boundWalk) quoted(f jsonMember, v any, at string) (any, bool) {
	s, ok := v.(string)
	switch kind := deref(f.t).Kind(); {
	case kind == reflect.String:
		var inner string
		if !ok || json.Unmarshal([]byte(s), &inner) != nil {
			w.add(at, errcode.FieldMalformed)
			return nil, false
		}
		return inner, true
	case isIntegerKind(deref(f.t)) || isUnsignedKind(deref(f.t)):
		if !ok || !isDecimalInteger(s) {
			w.add(at, errcode.FieldMalformed)
			return nil, false
		}
		return json.Number(s), true
	}
	return v, true
}

func isNull(t reflect.Type) bool {
	_, ok := nullElem(t)
	return ok
}

// nilable reports whether encoding/json reads null into t as nil, not as a
// refused or zero value.
func nilable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	}
	return false
}

// jsonMember is a struct field as encoding/json reads it: its type, quoted
// for a ",string" option, whose number travels inside a JSON string,
// omittable under omitzero, or omitempty on a kind it empties, and pointer
// for a pointer field, which a request may leave out.
type jsonMember struct {
	t         reflect.Type
	quoted    bool
	omittable bool
	pointer   bool
}

// mapKeys refuses an integer-keyed map's member whose key names the same
// integer as an earlier one ("0" and "-0"), which encoding/json would
// merge into one entry, losing a value.
func (w *boundWalk) mapKeys(t reflect.Type, m map[string]any, path string) {
	switch t.Key().Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
	case reflect.String:
		w.enumKeys(t, m, path)
		return
	default:
		return
	}
	seen := map[string]bool{}
	lo, hi := kindBounds(t.Key())
	for _, k := range sortedKeys(m) {
		r, ok := new(big.Int).SetString(k, 10)
		if !ok || !isDecimalInteger(k) || r.Cmp(lo) < 0 || r.Cmp(hi) > 0 {
			w.add(elementPath(path, k), errcode.FieldMalformed)
			continue
		}
		w.integer(t.Key(), json.Number(k), elementPath(path, k))
		if seen[r.String()] {
			w.add(elementPath(path, k), errcode.FieldMalformed)
			continue
		}
		seen[r.String()] = true
	}
}

// enumKeys refuses a key of m off its string key type's Values.
func (w *boundWalk) enumKeys(t reflect.Type, m map[string]any, path string) {
	e, ok := methodOf[enumerated](t.Key())
	if !ok {
		return
	}
	for _, k := range sortedKeys(m) {
		if !slices.Contains(e.Values(), k) {
			w.add(elementPath(path, k), errcode.FieldEnum)
		}
	}
}

// jsonMembers is struct t's fields by JSON name, as encoding/json reads
// them: the shallowest field of a name wins, a tagged one over untagged
// ones at its depth, and a name two fields share at its shallowest depth is
// no member at all.
func jsonMembers(t reflect.Type) map[string]jsonMember {
	out, _ := jsonFields(t)
	return out
}

// jsonCandidate is a field naming a JSON member at one embedding depth.
type jsonCandidate struct {
	m      jsonMember
	tagged bool
}

// jsonFields is jsonMembers' members and the names it drops as ambiguous.
func jsonFields(t reflect.Type) (out map[string]jsonMember, ambiguous []string) {
	out = map[string]jsonMember{}
	decided, visited := map[string]bool{}, map[reflect.Type]bool{}
	for level := []reflect.Type{t}; len(level) > 0; {
		found, next := levelFields(level, visited)
		for _, n := range slices.Sorted(maps.Keys(found)) {
			if decided[n] {
				continue
			}
			decided[n] = true
			if m, ok := dominant(found[n]); ok {
				out[n] = m
			} else {
				ambiguous = append(ambiguous, n)
			}
		}
		level = next
	}
	return out, ambiguous
}

// levelFields is the members one embedding depth's structs name, and the
// structs they embed untagged, the next depth; a struct an earlier depth
// read is read again at none.
func levelFields(level []reflect.Type, visited map[reflect.Type]bool) (map[string][]jsonCandidate, []reflect.Type) {
	found := map[string][]jsonCandidate{}
	var next []reflect.Type
	for _, lt := range level {
		if visited[lt] {
			continue
		}
		for f := range lt.Fields() {
			tag := f.Tag.Get("json")
			name, opts, _ := strings.Cut(tag, ",")
			ft := f.Type
			if f.Anonymous && name == "" && ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			switch {
			case tag == "-":
			case f.Anonymous && name == "" && ft.Kind() == reflect.Struct:
				next = append(next, ft)
			case f.IsExported():
				n := cmp.Or(name, f.Name)
				found[n] = append(found[n], jsonCandidate{memberOf(f.Type, opts), name != ""})
			}
		}
	}
	for _, lt := range level {
		visited[lt] = true
	}
	return found, next
}

// memberOf is a field of type t under the json tag options opts.
func memberOf(t reflect.Type, opts string) jsonMember {
	return jsonMember{
		t: t, quoted: hasOption(opts, "string"), pointer: t.Kind() == reflect.Pointer,
		omittable: hasOption(opts, "omitzero") || hasOption(opts, "omitempty") && emptiable(t),
	}
}

// dominant is the one tagged candidate, else the only one; false when
// encoding/json drops the name.
func dominant(cs []jsonCandidate) (jsonMember, bool) {
	tagged := slices.DeleteFunc(slices.Clone(cs), func(c jsonCandidate) bool { return !c.tagged })
	switch {
	case len(tagged) == 1:
		return tagged[0].m, true
	case len(cs) == 1:
		return cs[0].m, true
	}
	return jsonMember{}, false
}

// ambiguousProblem names the JSON members struct t drops as ambiguous,
// which a document could require while encoding/json reads none.
func ambiguousProblem(t reflect.Type) string {
	if t.Kind() != reflect.Struct {
		return ""
	}
	if _, names := jsonFields(t); len(names) > 0 {
		return fmt.Sprintf("type %s has JSON members %q that two embedded fields name at one depth, which encoding/json drops; name each once", t, names)
	}
	return ""
}

// emptiable reports whether omitempty leaves out t's empty value: never a
// struct's, and an array's only at length zero.
func emptiable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Struct:
		return false
	case reflect.Array:
		return t.Len() == 0
	}
	return true
}

func isIntegerKind(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return true
	}
	return false
}

func isUnsignedKind(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

// isDecimalInteger reports s in the one spelling a ",string" integer and an
// integer map key take.
func isDecimalInteger(s string) bool {
	d := strings.TrimPrefix(s, "-")
	return d != "" && strings.Trim(d, "0123456789") == "" && (d == "0" || d[0] != '0')
}
