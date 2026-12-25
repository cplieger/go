package api

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// input is what a handler's In type takes from a request.
type input struct {
	typ                 reflect.Type
	path, query, header []*field
	body                *schema
	bodyIndex           []int
	upload              bool     // Body is an Upload
	types               []string // what an Upload takes, nil for anything
	page, match, after  []int    // where Page, IfMatch and After sit, nil for none
	once, any           []int    // and Once and AnyQuery
	matchFrom           string   // the field that holds the tag, when no read gives it as an ETag
}

// part is one of the places beside the body where values stand. Its tag is
// also the word of OpenAPI for it.
type part struct {
	fields *[]*field
	tag    string
}

func (in *input) parts() []part {
	return []part{{&in.path, "path"}, {&in.query, "query"}, {&in.header, "header"}}
}

func (rd *reader) input(t reflect.Type) (in *input, err error) {
	in = &input{typ: t}
	for _, p := range in.parts() {
		if *p.fields, err = rd.fields(t, p.tag, nil); err != nil {
			return nil, err
		}
		for _, f := range *p.fields {
			if err = f.asText(p.tag == "query"); err != nil {
				return nil, fmt.Errorf("%s.%s: %w", t, f.goName, err)
			}
		}
	}
	f, ok := t.FieldByName("Body")
	if !ok {
		return in, nil
	}
	in.bodyIndex = f.Index
	if f.Type == reflect.TypeFor[Upload]() {
		in.upload = true
		if t := f.Tag.Get("types"); t != "" {
			in.types = strings.Split(t, ",")
		}
		return in, nil
	}
	if in.body, err = rd.of(f.Type); err == nil && in.body.loose(map[*[]*field]bool{}) {
		err = fmt.Errorf("%s.Body takes a value of any type, and a large number would change in it: name the type, or use json.RawMessage", t)
	}
	return in, err
}

// asText makes f a field that comes as text, in an address or a header. Only a
// query can carry a list.
func (f *field) asText(inQuery bool) error {
	s := f.schema
	if s.kind == kindArray && inQuery {
		if s.nullable {
			return errors.New("a list in an address is nil when it was left out, so take it without the pointer")
		}
		s = s.items
	}
	if !slices.Contains([]string{kindString, kindInteger, kindNumber, kindBoolean}, s.kind) || s.format == "byte" {
		return fmt.Errorf("an address or a header cannot carry a %s", f.schema.goType)
	}
	if f.schema.nullable { // nil is "left out": an address has no null
		plain := *f.schema
		plain.nullable = false
		f.schema = &plain
	}
	return nil
}

// read fills a new In from the request and names every fault it finds.
func (a *API) read(x *exchange) (reflect.Value, error) {
	c, r := x.call, x.r
	v := reflect.New(c.in.typ).Elem()
	k := &check{}
	k.address(v, r, c.in)
	switch {
	case c.in.body == nil && !c.in.upload && r.ContentLength != 0:
		k.add(nil, "no_body_taken", nil)
	case c.in.upload && r.ContentLength == 0:
		k.add(nil, "missing", nil)
	case c.in.body != nil && len(k.faults) == 0: // a wrong address costs no reading
		var err error
		if x.body, err = a.readBody(x.w, r, cmp.Or(c.MaxBody, a.MaxBody)); err != nil {
			return v, err
		}
		k.body(x.body, c.in.body)
	}
	if len(k.faults) > 0 {
		return v, &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: k.faults}
	}
	if c.in.upload {
		up, err := a.upload(x)
		if err != nil {
			return v, err
		}
		v.FieldByIndex(c.in.bodyIndex).Set(reflect.ValueOf(up))
	}
	if c.in.body != nil {
		if err := decode(x.body, v.FieldByIndex(c.in.bodyIndex)); err != nil {
			return v, err
		}
	}
	return v, a.fill(r, c, v)
}

// decode fills v from a body that was checked. What comes as text can still be
// wrong, such as a time.
func decode(body []byte, v reflect.Value) error {
	err := json.Unmarshal(body, v.Addr().Interface())
	if err == nil {
		return nil
	}
	path := ""
	if se, ok := errors.AsType[*json.SemanticError](err); ok {
		path = dotted(se.JSONPointer).String()
	}
	return Faulty(path, "malformed")
}

// upload hands the body to the handler, held to the call's size and types.
func (a *API) upload(x *exchange) (Upload, error) {
	limit := cmp.Or(x.call.MaxBody, a.MaxBody)
	media, _, err := mime.ParseMediaType(x.r.Header.Get("Content-Type"))
	if err != nil || len(x.r.Header.Values("Content-Type")) != 1 || x.call.in.types != nil && !slices.Contains(x.call.in.types, media) {
		return Upload{}, wrongType(cmp.Or(strings.Join(x.call.in.types, ", "), "any"))
	}
	if x.r.ContentLength > limit {
		return Upload{}, tooLarge(limit)
	}
	x.up = &upload{x: x, left: limit, limit: limit}
	up := Upload{Reader: x.up, Type: media, Size: x.r.ContentLength}
	if !slices.Contains(recognised, media) {
		return up, nil
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(x.up, head)
	if x.up.failed != nil {
		return Upload{}, x.up.failed
	}
	if http.DetectContentType(head[:n]) != media {
		return Upload{}, Faulty("", "other_type", media)
	}
	up.Reader = io.MultiReader(bytes.NewReader(head[:n]), x.up)
	return up, nil
}

// recognised are the types whose content is looked at, so that nothing else
// is stored and shown under their name.
var recognised = []string{"image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf"}

func wrongType(accepted string) *Error { return refuseWith(codeWrongType, "accepted", accepted) }

func (a *API) readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != mediaJSON || len(r.Header.Values("Content-Type")) != 1 ||
		params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return nil, wrongType(mediaJSON)
	}
	if r.ContentLength > limit {
		return nil, tooLarge(limit)
	}
	// The server has no limit of its own, because streams and held calls last.
	ctl := http.NewResponseController(w)
	_ = ctl.SetReadDeadline(time.Now().Add(a.BodyTime))
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	_ = ctl.SetReadDeadline(time.Time{})
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, Refuse(codeTooSlow, "")
	}
	if err != nil {
		return nil, Refuse(InvalidRequest, "The body broke off.")
	}
	if int64(len(b)) > limit {
		return nil, tooLarge(limit)
	}
	return b, nil
}

func tooLarge(limit int64) *Error { return refuseWith(codeTooLarge, "max_bytes", limit) }

// where is a place in a request. It becomes text only when a fault is named,
// so checking a long list costs nothing per entry.
type where struct {
	up    *where
	name  string
	index int // of a list's entry, when name is ""
}

func at(names ...string) (w *where) {
	for _, n := range names {
		w = &where{up: w, name: n}
	}
	return w
}

// String is the path, cut soon after maxPath: a request can be thousands of
// levels deep.
func (w *where) String() string {
	var way []*where
	for ; w != nil; w = w.up {
		way = append(way, w)
	}
	var b strings.Builder
	for i := len(way) - 1; i >= 0 && b.Len() <= maxPath; i-- {
		switch w := way[i]; {
		case w.name == "":
			b.WriteString("[" + strconv.Itoa(w.index) + "]")
		case b.Len() == 0:
			b.WriteString(w.name)
		default:
			b.WriteString("." + w.name)
		}
	}
	return b.String()
}

// One answer names at most so many faults, each path cut to so many bytes, so
// a small request never gets a large answer.
const (
	maxFaults = 100
	maxPath   = 200
)

// check collects the faults of one request.
type check struct{ faults []Field }

func (k *check) add(w *where, code string, s *schema) {
	if len(k.faults) == maxFaults {
		return
	}
	path := w.String()
	if len(path) > maxPath {
		path = strings.ToValidUTF8(path[:maxPath], "") + "..."
	}
	f := Field{Path: path, Code: code}
	switch {
	case s == nil:
	case code == "out_of_range":
		f.Min, f.Max = s.min, s.max
	case code == "not_allowed":
		if f.Allowed = s.enum; f.Allowed == nil {
			f.Allowed = s.keys
		}
	}
	k.faults = append(k.faults, f)
}

// address reads what stands beside the body.
func (k *check) address(v reflect.Value, r *http.Request, in *input) {
	for _, f := range in.path {
		k.text(v.FieldByIndex(f.index), f, at("path", f.name), []string{r.PathValue(f.name)})
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		k.add(at("query"), "malformed", nil)
	}
	if in.any != nil {
		v.FieldByIndex(in.any).Set(reflect.ValueOf(AnyQuery(query)))
	}
	for name := range query {
		if in.any == nil && !slices.ContainsFunc(in.query, func(f *field) bool { return f.name == name }) && (name != "after" || in.after == nil) {
			k.add(at("query", name), "unknown", nil)
		}
	}
	for _, f := range in.query {
		k.text(v.FieldByIndex(f.index), f, at("query", f.name), query[f.name])
	}
	for _, f := range in.header {
		k.text(v.FieldByIndex(f.index), f, at("header", f.name), r.Header.Values(f.name))
	}
}

// text sets v from the values a path, query or header part was given.
func (k *check) text(v reflect.Value, f *field, w *where, given []string) {
	s := f.schema
	if len(given) == 0 {
		if !f.optional {
			k.add(w, "missing", nil)
		}
		return
	}
	if s.kind == kindArray {
		k.size(s, len(given), w)
		list := reflect.MakeSlice(v.Type(), len(given), len(given))
		for i, g := range given {
			k.one(list.Index(i), s.items, &where{up: w, index: i}, g)
		}
		v.Set(list)
		return
	}
	if len(given) > 1 {
		k.add(w, "repeated", nil)
		return
	}
	k.one(v, s, w, given[0])
}

// one sets v from one text. Every value has one spelling, so one thing has
// one address.
func (k *check) one(v reflect.Value, s *schema, w *where, text string) {
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		v = v.Elem()
	}
	switch s.kind {
	case kindString:
		k.oneString(v, s, w, text)
	case kindInteger:
		n, err := strconv.ParseInt(text, 10, 64)
		switch {
		case err != nil || strconv.FormatInt(n, 10) != text:
			k.add(w, "not_integer", nil)
		case n < *s.min || n > *s.max:
			k.add(w, "out_of_range", s)
		case v.CanUint():
			v.SetUint(uint64(n)) //nolint:gosec // G115: the min of such a type is 0 or more
		default:
			v.SetInt(n)
		}
	case kindNumber:
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			k.add(w, "not_number", nil)
			return
		}
		k.number(s, n, w)
		v.SetFloat(n)
	case kindBoolean:
		yes, known := map[string]bool{"true": true, "false": false}[text]
		if !known {
			k.add(w, "not_boolean", nil)
			return
		}
		v.SetBool(yes)
	}
}

func (k *check) oneString(v reflect.Value, s *schema, w *where, text string) {
	if !utf8.ValidString(text) {
		k.add(w, "malformed", nil)
		return
	}
	if s.goType == timeType {
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			k.add(w, "not_time", nil)
			return
		}
		v.Set(reflect.ValueOf(t))
		return
	}
	had := len(k.faults)
	k.str(s, text, w)
	if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr()); !ok {
		v.SetString(text)
	} else if len(k.faults) == had && (u.UnmarshalText([]byte(text)) != nil || !spelled(v, text)) {
		k.add(w, "malformed", nil)
	}
}

// spelled reports whether v writes itself as text: one thing, one address.
func spelled(v reflect.Value, text string) bool {
	b, err := sure[encoding.TextMarshaler](v.Interface()).MarshalText()
	return err == nil && string(b) == text
}

func (k *check) number(s *schema, n float64, w *where) {
	if s.min != nil && n < float64(*s.min) || s.max != nil && n > float64(*s.max) {
		k.add(w, "out_of_range", s)
	}
}

func (k *check) str(s *schema, text string, w *where) {
	if s.enum != nil && !slices.Contains(s.enum, text) {
		k.add(w, "not_allowed", s)
	}
	k.size(s, utf8.RuneCountInString(text), w)
}

func (k *check) size(s *schema, n int, w *where) {
	if s.min != nil && int64(n) < *s.min || s.max != nil && int64(n) > *s.max {
		k.add(w, "out_of_range", s)
	}
}

// body walks the JSON once against s. The decoder itself refuses a name
// given twice and anything that is not JSON.
func (k *check) body(b []byte, s *schema) {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	err := k.value(dec, s, nil)
	if err == nil {
		if _, err = dec.ReadToken(); err == io.EOF {
			return
		}
		k.add(nil, "text_after_json", nil)
		return
	}
	var syn *jsontext.SyntacticError
	switch {
	case errors.Is(err, jsontext.ErrDuplicateName) && errors.As(err, &syn):
		k.add(dotted(syn.JSONPointer), "repeated", nil)
	default:
		k.add(dotted(dec.StackPointer()), "malformed", nil)
	}
}

// opens are the letters the JSON of a kind begins with, 0 for every number.
var opens = map[string]string{kindString: `"`, kindInteger: "0", kindNumber: "0", kindBoolean: "tf", kindArray: "[", kindObject: "{", kindMap: "{"}

func (k *check) value(dec *jsontext.Decoder, s *schema, w *where) error {
	kind := dec.PeekKind()
	if s.kind == kindAny {
		return dec.SkipValue()
	}
	if kind == 'n' {
		if !s.nullable {
			k.add(w, "null", nil)
		}
		return dec.SkipValue()
	}
	if kind != 0 && !strings.ContainsRune(opens[s.kind], rune(kind)) {
		k.add(w, "not_"+strings.Replace(s.kind, kindMap, kindObject, 1), nil)
		return dec.SkipValue()
	}
	switch s.kind {
	case kindArray:
		return k.list(dec, s, w)
	case kindObject, kindMap:
		return k.object(dec, s, w)
	}
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	switch s.kind {
	case kindString:
		k.str(s, tok.String(), w)
	case kindInteger:
		k.integer(s, tok.String(), w)
	case kindNumber:
		n, err := tok.Float()
		if err != nil { // too large for anybody
			k.add(w, "not_number", nil)
			return nil
		}
		k.number(s, n, w)
	}
	return nil
}

// integer takes 5, not 5.0 or 5e0: one spelling, the one every client sends.
func (k *check) integer(s *schema, text string, w *where) {
	n, err := strconv.ParseInt(text, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		n = math.MaxInt64
	case err != nil:
		k.add(w, "not_integer", nil)
		return
	}
	if n < *s.min || n > *s.max {
		k.add(w, "out_of_range", s)
	}
}

func (k *check) list(dec *jsontext.Decoder, s *schema, w *where) error {
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	n := 0
	for ; dec.PeekKind() != ']'; n++ {
		if err := k.value(dec, s.items, &where{up: w, index: n}); err != nil {
			return err
		}
	}
	k.size(s, n, w)
	_, err := dec.ReadToken()
	return err
}

func (k *check) object(dec *jsontext.Decoder, s *schema, w *where) error {
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	got, n := map[string]bool{}, 0
	for ; dec.PeekKind() != '}'; n++ {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name := tok.String()
		here := &where{up: w, name: name}
		if in := k.under(s, name, here); in != nil {
			err = k.value(dec, in, here)
		} else {
			err = dec.SkipValue()
		}
		if err != nil {
			return err
		}
		if s.kind == kindObject {
			got[name] = true
		}
	}
	if s.kind == kindMap {
		k.size(s, n, w)
	} else {
		k.missing(s, got, w)
	}
	_, err := dec.ReadToken()
	return err
}

// under is what stands under name in s, nil when nobody knows the name.
func (k *check) under(s *schema, name string, here *where) *schema {
	if s.kind == kindMap {
		if s.keys != nil && !slices.Contains(s.keys, name) {
			k.add(here, "not_allowed", s)
		}
		return s.items
	}
	if f := s.member(name); f != nil {
		return f.schema
	}
	k.add(here, "unknown", nil)
	return nil
}

func (k *check) missing(s *schema, got map[string]bool, w *where) {
	for _, f := range *s.fields {
		if !f.optional && !got[f.name] {
			k.add(&where{up: w, name: f.name}, "missing", nil)
		}
	}
}

func dotted(p jsontext.Pointer) (w *where) {
	for t := range p.Tokens() {
		if n, err := strconv.ParseUint(t, 10, 31); err == nil {
			w = &where{up: w, index: int(n)}
			continue
		}
		w = &where{up: w, name: t}
	}
	return w
}
