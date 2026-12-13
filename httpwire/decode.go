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

// sentQuery answers every key r's query string carries, as far as the
// string parses: with its values in request order, or, for a set field of
// t, sorted with repeats dropped.
func sentQuery(r *http.Request, t reflect.Type) map[string][]string {
	vals, _ := url.ParseQuery(r.URL.RawQuery)
	fields, _ := textFields(t)
	for _, f := range fields {
		if given := vals[f.name]; f.list && isSet(f.typ) && len(given) > 0 {
			vals[f.name] = sortedTexts(given)
		}
	}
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

const msgEmptyBody = "the body is empty"

// wireJSON refuses a non-empty body that is not one I-JSON value (RFC
// 7493), the form the fingerprint canonicalizes, or answers nil.
func wireJSON(b []byte, t reflect.Type) *errcode.Field {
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
	w := boundWalk{refusals: map[string]errcode.Code{}, open: open, own: err != nil}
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
	(&setSorter{reaches: map[reflect.Type]bool{}}).sort(ptr.Elem())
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

// boundWalk reads a body's JSON tokens against the Go types it decodes
// into: each member a struct declares, by its exact name, present unless
// optional and null only where Go holds nil off a request's pointer member,
// each union's case, each own decoder's verdict, and the bound and Values
// methods. It notes the Refusal code each path's type names. It reads the
// JSON text, so a TextUnmarshaler's bound is held on the text it parses, and
// it holds no decoded copy of the body.
type boundWalk struct {
	err      error
	refusals map[string]errcode.Code
	members  map[reflect.Type]map[string]jsonMember
	dec      *jsontext.Decoder
	src      []byte // dec's input, which InputOffset indexes
	// fields is every refusal met, each object's in the order of its
	// members' names, as the paths sort; out is fields, one per path.
	fields []errcode.Field
	out    []errcode.Field
	segs   []segment
	open   bool
	// own runs each own JSON decoder the walk meets: encoding/json ran
	// every one it reached, so only its failure, which names no path, or a
	// union case it never decoded needs them run again.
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

func (w *boundWalk) membersOf(t reflect.Type) map[string]jsonMember {
	m, ok := w.members[t]
	if !ok {
		m = jsonMembers(t)
		if w.members == nil {
			w.members = map[reflect.Type]map[string]jsonMember{}
		}
		w.members[t] = m
	}
	return m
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

func (w *boundWalk) value(t reflect.Type, path string) {
	kind := w.peek()
	if kind == 'n' && !nilable(t) && !ownsJSON(t) {
		// encoding/json leaves a zero value for null, skipping every
		// required member below it.
		w.add(path, errcode.FieldRequired)
		w.skip()
		return
	}
	t = deref(t)
	if elem, ok := nullElem(t); ok {
		if kind == 'n' {
			w.skip()
		} else {
			w.value(elem, path)
		}
		return
	}
	if r, ok := methodOf[refuser](t); ok {
		w.refusals[path] = errcode.Code(r.Refusal())
	}
	switch {
	case ownsJSON(t):
		w.ownJSON(t, path)
	case kind == 'n':
		w.skip()
		w.null(t, path)
	case isTextType(t):
		w.text(t, kind, path)
	case !kindFits(t, kind):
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
		reflect.Uint32, reflect.Uint64:
		w.integer(t, path)
	case reflect.Slice, reflect.Array:
		w.list(t, path)
	case reflect.Map:
		w.mapMembers(t, path)
	case reflect.Struct:
		w.object(t, path)
	default:
		w.skip()
	}
}

func ownsJSON(t reflect.Type) bool { return reflect.PointerTo(t).Implements(jsonUnmarshalerType) }

// kindFits reports whether a JSON value of kind is one t reads, as a union
// case's json.RawMessage member need not be.
func kindFits(t reflect.Type, kind jsontext.Kind) bool {
	switch t.Kind() {
	case reflect.String:
		return kind == '"'
	case reflect.Bool:
		return kind == 't' || kind == 'f'
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64:
		return kind == '0'
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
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

// ownJSON runs t's own JSON decoder on the value when w.own, since
// encoding/json reports its refusal without a path; else it skips it.
func (w *boundWalk) ownJSON(t reflect.Type, path string) {
	if !w.own {
		w.skip()
		return
	}
	b := w.readValue()
	u, _ := reflect.TypeAssert[json.Unmarshaler](reflect.New(t))
	if w.err == nil && u.UnmarshalJSON(b) != nil {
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
		w.skip()
		return
	}
	tok := w.read()
	b, bounded := methodOf[byteBound](t)
	e, listed := methodOf[enumerated](t)
	if w.err != nil || !bounded && !listed && !isTextType(t) {
		return
	}
	s := tok.String()
	if bounded {
		if lo, hi := b.Bytes(); len(s) < lo || len(s) > hi {
			w.addRange(path, span(int64(lo), int64(hi), errcode.RangeBytes))
			return
		}
	}
	if listed && !slices.Contains(e.Values(), s) {
		w.add(path, errcode.FieldEnum)
		return
	}
	if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](reflect.New(t)); ok && u.UnmarshalText([]byte(s)) != nil {
		w.add(path, errcode.FieldMalformed)
	}
}

func (w *boundWalk) integer(t reflect.Type, path string) {
	tok := w.read()
	if w.err == nil {
		w.integerText(t, tok.String(), path)
	}
}

// integerText holds num, an integer's JSON text, to t's Range, else to its
// kind's.
func (w *boundWalk) integerText(t reflect.Type, num, path string) {
	if !isIntegerText(num) {
		return
	}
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

// list walks an array's items, its Count refusal ahead of theirs.
func (w *boundWalk) list(t reflect.Type, path string) {
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		w.skip()
		return
	}
	w.read()
	start, n := len(w.fields), 0
	set := isSet(t)
	var members map[string]bool
	if set {
		members = map[string]bool{}
	}
	for ; w.more(); n++ {
		at := path + "[" + strconv.Itoa(n) + "]"
		if !set {
			w.value(t.Elem(), at)
			continue
		}
		raw := w.readValue()
		w.within(raw, func() { w.value(t.Elem(), at) })
		members[jsonMemberText(t.Elem(), raw)] = true
	}
	w.read()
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

// object walks struct t's members by their exact JSON name, an embedded
// struct's as t's own, refusing a member the struct lacks, since
// encoding/json would match it without case, unless the walk is open.
func (w *boundWalk) object(t reflect.Type, path string) {
	members := w.membersOf(t)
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
			if !w.open {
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
	own := w.membersOf(ct)
	for _, m := range stash {
		_, inCase := own[m.name]
		_, known := members[m.name]
		switch {
		case m.name == tag || inCase:
		case known:
			w.add(memberPath(path, m.name), errcode.FieldUnion)
		case !w.open:
			w.add(memberPath(path, m.name), errcode.FieldUnknown)
		}
	}
	outer := w.own
	w.own = true
	for _, name := range slices.Sorted(maps.Keys(own)) {
		f, at := own[name], memberPath(path, name)
		i, found := slices.BinarySearchFunc(stash, name, func(m stashed, n string) int { return cmp.Compare(m.name, n) })
		if !found {
			w.absent(f, at)
			continue
		}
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

// absent refuses f left out unless it is optional; a request's pointer
// member is omit-only.
func (w *boundWalk) absent(f jsonMember, at string) {
	w.register(f, at)
	if !f.omittable && (w.open || !f.pointer) {
		w.add(at, errcode.FieldRequired)
	}
}

// member walks f's value, a ",string" integer read as its number, after
// refusing a null f does not take. A request's pointer member is
// omit-only, since encoding/json reads its null as absent, except a *Null,
// whose null and absence mean the same; a member whose type decodes itself
// is handed its null.
func (w *boundWalk) member(f jsonMember, at string) {
	w.register(f, at)
	kind := w.peek()
	switch {
	case kind == 'n' && f.pointer && !w.open && !isNull(deref(f.t)):
		w.add(at, errcode.FieldMalformed)
		w.skip()
	case kind == 'n' && !nilable(f.t) && !ownsJSON(f.t):
		w.add(at, errcode.FieldRequired)
		w.skip()
	case kind == 'n' || !f.quoted:
		w.value(f.t, at)
	default:
		w.quoted(f, at)
	}
}

// quoted walks a ",string" member's value inside its JSON string, as
// encoding/json reads it: a string's own JSON text, or an integer's
// decimal digits.
func (w *boundWalk) quoted(f jsonMember, at string) {
	ft := deref(f.t)
	isString, isInt := ft.Kind() == reflect.String, isIntegerKind(ft) || isUnsignedKind(ft)
	if !isString && !isInt {
		w.value(f.t, at)
		return
	}
	if w.peek() != '"' {
		w.add(at, errcode.FieldMalformed)
		w.skip()
		return
	}
	s := w.read().String()
	text := []byte(s)
	if isString {
		var inner string
		err := json.Unmarshal(text, &inner)
		if err == nil {
			text, err = jsontext.AppendQuote(nil, inner)
		}
		if err != nil {
			w.add(at, errcode.FieldMalformed)
			return
		}
	} else if !isDecimalInteger(s) {
		w.add(at, errcode.FieldMalformed)
		return
	}
	w.within(text, func() { w.value(f.t, at) })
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
	default:
		return false
	}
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

// mapMembers walks a map's members: each key held to the key type, then
// each value to the element type, refusing an integer key naming the same
// integer as an earlier one ("0" and "-0"), which encoding/json would merge
// into one entry, losing a value.
func (w *boundWalk) mapMembers(t reflect.Type, path string) {
	w.read()
	start, base := len(w.fields), len(w.segs)
	var ints map[string][]string
	for w.more() {
		k := w.read().String()
		at, s := elementPath(path, k), len(w.fields)
		if n, ok := w.mapKey(t.Key(), k, at); ok {
			if ints == nil {
				ints = map[string][]string{}
			}
			ints[n] = append(ints[n], k)
		}
		w.segs = append(w.segs, segment{key: k, start: s, end: len(w.fields)})
		s = len(w.fields)
		w.value(t.Elem(), at)
		w.segs = append(w.segs, segment{key: k, group: 1, start: s, end: len(w.fields)})
	}
	w.read()
	for _, keys := range ints {
		slices.Sort(keys)
		for _, k := range slices.Compact(keys)[1:] {
			s := len(w.fields)
			w.add(elementPath(path, k), errcode.FieldMalformed)
			w.segs = append(w.segs, segment{key: k, sub: 1, start: s, end: len(w.fields)})
		}
	}
	w.inOrder(start, base)
}

// mapKey holds k, a key of a map keyed by kt, to kt: an integer key
// answers its integer, true, once it names one.
func (w *boundWalk) mapKey(kt reflect.Type, k, at string) (string, bool) {
	switch {
	case isIntegerKind(kt) || isUnsignedKind(kt):
	case kt.Kind() == reflect.String:
		if e, ok := methodOf[enumerated](kt); ok && !slices.Contains(e.Values(), k) {
			w.add(at, errcode.FieldEnum)
		}
		return "", false
	default:
		return "", false
	}
	n, ok := new(big.Int).SetString(k, 10)
	lo, hi := kindBounds(kt)
	if !ok || !isDecimalInteger(k) || n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
		w.add(at, errcode.FieldMalformed)
		return "", false
	}
	w.integerText(kt, k, at)
	return n.String(), true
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
	default:
		return true
	}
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
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	default:
		return false
	}
}

// isDecimalInteger reports s in the one spelling a ",string" integer and an
// integer map key take.
func isDecimalInteger(s string) bool {
	d := strings.TrimPrefix(s, "-")
	return d != "" && strings.Trim(d, "0123456789") == "" && (d == "0" || d[0] != '0')
}
