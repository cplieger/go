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
)

// parseText sets v, of a type inBinderSet admits, from text in its one
// canonical spelling, answering a refusal with no path, or nil.
func parseText(v reflect.Value, text string) *FieldError {
	t := v.Type()
	if b, ok := methodOf[byteBound](t); ok {
		if lo, hi := b.Bytes(); len(text) < lo || len(text) > hi {
			return rangeError(fmt.Sprintf("%d to %d bytes", lo, hi), span(int64(lo), int64(hi), RangeBytes))
		}
	}
	if !utf8.ValidString(text) {
		return &FieldError{Code: FieldCodeMalformed, Message: "not UTF-8 text"}
	}
	if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr()); ok {
		if u.UnmarshalText([]byte(text)) != nil {
			return &FieldError{Code: FieldCodeMalformed, Message: "not a value this field takes"}
		}
		return nil
	}
	switch t.Kind() {
	case reflect.String:
		v.SetString(text)
	case reflect.Uint64:
		n, err := strconv.ParseUint(text, 10, 64)
		if f := numberProblem(err, text, strconv.FormatUint(n, 10), span(0, math.MaxInt64, RangeValue)); f != nil {
			return f
		}
		v.SetUint(n)
	case reflect.Bool:
		if text != "true" && text != "false" {
			return &FieldError{Code: FieldCodeMalformed, Message: "true or false"}
		}
		v.SetBool(text == "true")
	default:
		return setInt(v, text)
	}
	return nil
}

func setInt(v reflect.Value, text string) *FieldError {
	lo, hi := rangeOf(v.Type())
	n, err := strconv.ParseInt(text, 10, 64)
	if f := numberProblem(err, text, strconv.FormatInt(n, 10), span(lo, hi, RangeValue)); f != nil {
		return f
	}
	if v.OverflowInt(n) || n < lo || n > hi {
		return rangeError(fmt.Sprintf("an integer from %d to %d", lo, hi), span(lo, hi, RangeValue))
	}
	v.SetInt(n)
	return nil
}

// numberProblem judges a decimal parse: past its type is range, with the
// type's bounds r, any other spelling than the canonical one malformed.
func numberProblem(err error, text, canonical string, r *FieldRange) *FieldError {
	switch {
	case errors.Is(err, strconv.ErrRange):
		return rangeError("past the integer type's range", r)
	case err != nil || text != canonical:
		return &FieldError{Code: FieldCodeMalformed, Message: "a decimal integer in its one spelling: no plus sign, leading zero or -0"}
	}
	return nil
}

// rangeOf is the Range a signed integer type declares, else its own.
func rangeOf(t reflect.Type) (lo, hi int64) {
	if r, ok := methodOf[ranged](t); ok {
		return r.Range()
	}
	return math.MinInt64, math.MaxInt64
}

// paramValue is v as CheckParam takes it: the text for a TextUnmarshaler or
// a string, else the parsed number or boolean.
func paramValue(v reflect.Value, text string) any {
	if isTextType(v.Type()) {
		return text
	}
	switch v.Kind() {
	case reflect.Uint64:
		return v.Uint()
	case reflect.Bool:
		return v.Bool()
	case reflect.String:
		return text
	}
	return v.Int()
}

// refusalAt is f at path, under the field code t names for its refused
// values, which carries no range.
func refusalAt(t reflect.Type, path string, f *FieldError) FieldError {
	out := *f
	out.Path = path
	if r, ok := methodOf[refuser](t); ok {
		out.Code, out.Range = r.Refusal(), nil
	}
	return out
}

// decodePath parses ep's Params from r's path values; any value that does
// not parse or fails its schema names no resource.
func (a *API) decodePath(r *http.Request, ep *Endpoint) (any, bool) {
	pv := reflect.New(ep.Params).Elem()
	fields, _ := textFields(ep.Params)
	for _, f := range fields {
		text := r.PathValue(f.name)
		fv := pv.FieldByIndex(f.index)
		if parseText(fv, text) != nil {
			return nil, false
		}
		if a.schema.CheckParam(ep.Name, inPath, f.name, paramValue(fv, text)) != nil {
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
// unknown, or whose value does not parse or fails its schema.
func (a *API) decodeQuery(r *http.Request, ep *Endpoint) (value any, refused []FieldError) {
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, []FieldError{{Path: "", Code: FieldCodeMalformed, Message: "the query string does not parse"}}
	}
	qv := reflect.New(ep.Query).Elem()
	fields, _ := textFields(ep.Query)
	var c checker
	for _, f := range fields {
		if f.list {
			c.out = append(c.out, a.queryList(qv, ep, &f, vals[f.name])...)
			continue
		}
		if refused := a.textValue(qv, ep, inQuery, &f, vals[f.name]); refused != nil {
			c.addField(refusalAt(f.typ, f.name, refused))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(vals)) {
		if !slices.ContainsFunc(fields, func(f textField) bool { return f.name == k }) {
			c.add(k, FieldCodeUnknown, "not a parameter of this request")
		}
	}
	return qv.Interface(), c.out
}

// textValue sets f in v from the values given for it in a query or the
// header, answering a refusal with no path, or nil.
func (a *API) textValue(v reflect.Value, ep *Endpoint, in string, f *textField, given []string) *FieldError {
	switch {
	case len(given) == 0 && f.optional:
		return nil
	case len(given) == 0:
		return &FieldError{Code: FieldCodeRequired, Message: "required"}
	case len(given) > 1:
		return &FieldError{Code: FieldCodeMalformed, Message: "given more than once"}
	case in == inHeader && !isHeaderText(given[0]):
		return &FieldError{Code: FieldCodePattern, Message: "not visible ASCII text and spaces"}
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
	if refused := parseText(fv, given[0]); refused != nil {
		return refused
	}
	return a.schema.CheckParam(ep.Name, in, f.name, paramValue(fv, given[0]))
}

// queryList parses every occurrence of a list field, in order, naming each
// refused element by its index.
func (a *API) queryList(qv reflect.Value, ep *Endpoint, f *textField, given []string) []FieldError {
	var c checker
	m, _ := methodOf[counted](f.typ)
	lo, hi := m.Count()
	switch {
	case len(given) == 0 && f.optional:
		return nil
	case len(given) == 0:
		c.add(f.name, FieldCodeRequired, "required")
		return c.out
	case len(given) < lo:
		c.addRange(f.name, "at least "+strconv.Itoa(lo)+" values", span(int64(lo), int64(hi), RangeItems))
		return c.out
	case len(given) > hi:
		// The envelope keeps the first maxFields entries.
		for i := hi; i < len(given) && len(c.out) < maxFields; i++ {
			c.addRange(f.name+"["+strconv.Itoa(i)+"]", "at most "+strconv.Itoa(hi)+" values", span(int64(lo), int64(hi), RangeItems))
		}
		return c.out
	}
	list := reflect.MakeSlice(f.typ, len(given), len(given))
	for i, text := range given {
		ev := list.Index(i)
		at := f.name + "[" + strconv.Itoa(i) + "]"
		if refused := parseText(ev, text); refused != nil {
			c.addField(refusalAt(f.typ.Elem(), at, refused))
			continue
		}
		c.out = append(c.out, a.schema.checkParamItem(ep.Name, f.name, at, paramValue(ev, text))...)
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

func wireJSON(b []byte) *FieldError {
	if len(b) == 0 {
		return &FieldError{Path: "", Code: FieldCodeRequired, Message: msgEmptyBody}
	}
	f := strictJSON(b)
	if f == nil {
		f = nonCharacter(b)
	}
	if f == nil && !jsontext.Value(b).IsValid() {
		f = &FieldError{Path: "", Code: FieldCodeMalformed, Message: "not one JSON value"}
	}
	return f
}

// decodeBody reads ep's Request from b, one I-JSON value: no unknown
// field, held to the bound methods of its types and to the row's request
// schema. The decoder's own error stays in a DEBUG line, since its text
// names Go types.
func (a *API) decodeBody(ctx context.Context, b []byte, ep *Endpoint) (any, *Error) {
	v := reflect.New(ep.Request)
	err := json.Unmarshal(b, v.Interface())
	w := boundWalk{refusals: map[string]string{}}
	if raw, ok := decodeJSON(b); ok {
		w.value(ep.Request, raw, "")
	}
	for _, e := range a.schema.CheckBody(ep.Name, 0, b) {
		w.addField(e)
	}
	if err != nil && len(w.out) == 0 {
		w.add(jsonErrorPath(err), FieldCodeMalformed, "does not decode as this request's body")
	}
	if len(w.out) > 0 {
		if err != nil {
			a.log().DebugContext(ctx, "httpwire: a request body did not decode", "row", ep.Name, "error_type", errType(err))
		}
		w.applyRefusals()
		return nil, &Error{Code: codeInvalidBody, Message: "the body does not match this request", Fields: w.out}
	}
	return v.Elem().Interface(), nil
}

// strictJSON refuses what encoding/json reads leniently: a repeated member
// name (RFC 8259 section 4), which it settles by the last value, and invalid
// UTF-8 or an unpaired surrogate escape (sections 8.1, 8.2), which it reads as
// U+FFFD. It answers nil for any other syntax fault, the decoders' to refuse.
func strictJSON(b []byte) *FieldError {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	err := readTokens(dec)
	se, ok := errors.AsType[*jsontext.SyntacticError](err)
	if !ok || readTokens(jsontext.NewDecoder(bytes.NewReader(b),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))) != io.EOF {
		return nil
	}
	message := "not UTF-8 text"
	if errors.Is(err, jsontext.ErrDuplicateName) {
		message = "a member named twice"
	}
	return &FieldError{Path: pointerPath(dec, se.JSONPointer), Code: FieldCodeMalformed, Message: message}
}

// nonCharacter refuses a noncharacter in a member name or a string, literal
// or escaped, which an I-JSON message must not hold (RFC 7493 section 2.1).
// b has passed strictJSON.
func nonCharacter(b []byte) *FieldError {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil
		}
		if tok.Kind() == '"' && strings.ContainsFunc(tok.String(), isNonCharacter) {
			return &FieldError{Path: pointerPath(dec, dec.StackPointer()), Code: FieldCodeMalformed, Message: "holds a noncharacter"}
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

// pointerPath converts p, a JSON Pointer into dec's open values, to the
// field-path form: /items/1/key is items[1].key.
func pointerPath(dec *jsontext.Decoder, p jsontext.Pointer) string {
	path, level := "", 1
	for tok := range p.Tokens() {
		if kind, _ := dec.StackIndex(level); kind == '[' {
			path += "[" + tok + "]"
		} else {
			path = memberPath(path, tok)
		}
		level++
	}
	return path
}

// jsonErrorPath is where encoding/json's refusal points, in the field-path
// form: items.1.key is items[1].key.
func jsonErrorPath(err error) string {
	te, ok := errors.AsType[*json.UnmarshalTypeError](err)
	if !ok || te.Field == "" {
		return ""
	}
	var out strings.Builder
	for i, seg := range strings.Split(te.Field, ".") {
		_, isIndex := strconv.Atoi(seg)
		switch {
		case isIndex == nil && i > 0:
			out.WriteString("[" + seg + "]")
		case i > 0:
			out.WriteString("." + seg)
		default:
			out.WriteString(seg)
		}
	}
	return out.String()
}

// boundWalk holds a body's JSON value, decoded with UseNumber, to the Go
// types it decodes into: each member a struct declares, by its exact name as
// the schema has it, each own decoder's verdict, and the bound methods. It
// notes the Refusal code each path's type names. It reads the JSON text, so
// a TextUnmarshaler's bound is held on the text it parses.
type boundWalk struct {
	refusals map[string]string
	checker
}

// applyRefusals gives each refused path the code its type's Refusal
// names, keeping its range only when that code is range.
func (w *boundWalk) applyRefusals() {
	for i := range w.out {
		if code, ok := w.refusals[w.out[i].Path]; ok {
			w.out[i].Code = code
			if code != FieldCodeRange {
				w.out[i].Range = nil
			}
		}
	}
}

func (w *boundWalk) value(t reflect.Type, v any, path string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if r, ok := methodOf[refuser](t); ok {
		w.refusals[path] = r.Refusal()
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
	switch t.Kind() {
	case reflect.String:
		w.text(t, v, path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64:
		w.integer(t, v, path)
	case reflect.Slice, reflect.Array:
		w.list(t, v, path)
	case reflect.Map, reflect.Struct:
		if m, ok := v.(map[string]any); ok {
			w.object(t, m, path)
		}
	}
}

// ownJSON runs t's own JSON decoder on v, which encoding/json reports
// without a path.
func (w *boundWalk) ownJSON(t reflect.Type, v any, path string) {
	b, err := json.Marshal(v)
	u, _ := reflect.TypeAssert[json.Unmarshaler](reflect.New(t))
	if err == nil && u.UnmarshalJSON(b) != nil {
		w.add(path, FieldCodeMalformed, "not a value this field takes")
	}
}

// null refuses a null under a Count of at least one item.
func (w *boundWalk) null(t reflect.Type, path string) {
	if c, ok := methodOf[counted](t); ok && t.Kind() == reflect.Slice {
		if lo, _ := c.Count(); lo >= 1 {
			w.add(path, FieldCodeRequired, "at least "+strconv.Itoa(lo)+" items, never null")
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
			w.addRange(path, fmt.Sprintf("%d to %d bytes of UTF-8", lo, hi), span(int64(lo), int64(hi), RangeBytes))
			return
		}
	}
	if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](reflect.New(t)); ok && u.UnmarshalText([]byte(s)) != nil {
		w.add(path, FieldCodeMalformed, "not a value this field takes")
	}
}

func (w *boundWalk) integer(t reflect.Type, v any, path string) {
	r, declared := methodOf[ranged](t)
	num, isNum := v.(json.Number)
	if !declared || !isNum || !isIntegerText(num) {
		return
	}
	lo, hi := r.Range()
	n, err := strconv.ParseInt(string(num), 10, 64)
	if err != nil || n < lo || n > hi {
		w.addRange(path, fmt.Sprintf("an integer from %d to %d", lo, hi), span(lo, hi, RangeValue))
	}
}

func (w *boundWalk) list(t reflect.Type, v any, path string) {
	items, ok := v.([]any)
	if !ok {
		return
	}
	if c, ok := methodOf[counted](t); ok && t.Kind() == reflect.Slice {
		if lo, hi := c.Count(); len(items) < lo || len(items) > hi {
			w.addRange(path, fmt.Sprintf("%d to %d items", lo, hi), span(int64(lo), int64(hi), RangeItems))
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
// embedded struct's as t's own, refusing a member the struct lacks even
// where the schema admits it, since encoding/json would match it without case.
func (w *boundWalk) object(t reflect.Type, m map[string]any, path string) {
	if t.Kind() == reflect.Map {
		w.mapKeys(t, m, path)
		for _, k := range sortedKeys(m) {
			w.value(t.Elem(), m[k], memberPath(path, k))
		}
		return
	}
	members := jsonMembers(t)
	for _, k := range sortedKeys(m) {
		if _, known := members[k]; !known {
			w.add(memberPath(path, k), FieldCodeUnknown, "unknown field")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		ft, at := members[name].t, memberPath(path, name)
		unquote(m, name, members[name])
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if r, ok := methodOf[refuser](ft); ok {
			w.refusals[at] = r.Refusal()
		}
		if v, present := m[name]; present {
			w.value(ft, v, at)
		}
	}
}

// jsonMember is a struct field as encoding/json reads it: its type, and quoted
// for a ",string" option, whose number travels inside a JSON string.
type jsonMember struct {
	t      reflect.Type
	quoted bool
}

// mapKeys refuses an integer-keyed map's member whose key names the same
// integer as an earlier one ("0" and "-0"), which encoding/json would
// merge into one entry, losing a value.
func (w *boundWalk) mapKeys(t reflect.Type, m map[string]any, path string) {
	switch t.Key().Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
	default:
		return
	}
	seen := map[string]bool{}
	for _, k := range sortedKeys(m) {
		r, ok := new(big.Int).SetString(k, 10)
		if !ok {
			continue
		}
		if seen[r.String()] {
			w.add(memberPath(path, k), FieldCodeMalformed, "names the same integer key as another member")
			continue
		}
		seen[r.String()] = true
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
				found[n] = append(found[n], jsonCandidate{jsonMember{t: f.Type, quoted: hasOption(opts, "string")}, name != ""})
			}
		}
	}
	for _, lt := range level {
		visited[lt] = true
	}
	return found, next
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

// unquote reads a ",string" integer member's text as the number it
// carries, so its Range is checked like any integer's.
func unquote(m map[string]any, name string, f jsonMember) {
	t := f.t
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s, ok := m[name].(string); ok && f.quoted && isIntegerKind(t) && isDecimalInteger(s) {
		m[name] = json.Number(s)
	}
}

func isIntegerKind(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return true
	}
	return false
}

// isDecimalInteger reports s in the one spelling a ",string" integer takes;
// another spelling is the schema's pattern to refuse.
func isDecimalInteger(s string) bool {
	d := strings.TrimPrefix(s, "-")
	return d != "" && strings.Trim(d, "0123456789") == "" && (d == "0" || d[0] != '0')
}
