package api

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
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
	page, match         []int // where Page and IfMatch sit, nil for none
}

func (rd *reader) input(t reflect.Type) (in *input, err error) {
	in = &input{typ: t}
	if in.path, err = rd.fields(t, "path", nil); err != nil {
		return nil, err
	}
	if in.query, err = rd.fields(t, "query", nil); err != nil {
		return nil, err
	}
	if in.header, err = rd.fields(t, "header", nil); err != nil {
		return nil, err
	}
	if f, ok := t.FieldByName("Body"); ok {
		in.bodyIndex = f.Index
		if in.body, err = rd.of(f.Type); err != nil {
			return nil, err
		}
	}
	return in, nil
}

// read fills a new In from r and names every fault it finds.
func (a *API) read(w http.ResponseWriter, r *http.Request, c *Call) (reflect.Value, error) {
	v := reflect.New(c.in.typ).Elem()
	k := &check{}
	for _, f := range c.in.path {
		k.text(v.FieldByIndex(f.index), f, "path."+f.name, []string{r.PathValue(f.name)})
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		k.add("query", "malformed", nil)
	}
	for name := range query {
		if !slices.ContainsFunc(c.in.query, func(f *field) bool { return f.name == name }) {
			k.add("query."+name, "unknown", nil)
		}
	}
	for _, f := range c.in.query {
		k.text(v.FieldByIndex(f.index), f, "query."+f.name, query[f.name])
	}
	for _, f := range c.in.header {
		k.text(v.FieldByIndex(f.index), f, "header."+f.name, r.Header.Values(f.name))
	}
	var body []byte
	switch {
	case c.in.body == nil && r.ContentLength != 0:
		k.add("", "no_body_taken", nil)
	case c.in.body != nil && len(k.faults) == 0: // a wrong address costs no reading
		if body, err = a.readBody(w, r, cmp.Or(c.MaxBody, a.MaxBody)); err != nil {
			return v, err
		}
		k.body(body, c.in.body)
	}
	if len(k.faults) > 0 {
		return v, &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: k.faults}
	}
	if c.in.body != nil {
		if err := json.Unmarshal(body, v.FieldByIndex(c.in.bodyIndex).Addr().Interface()); err != nil {
			var se *json.SemanticError
			path := ""
			if errors.As(err, &se) {
				path = dotted(se.JSONPointer)
			}
			return v, &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: []Field{{Path: path, Code: "malformed"}}}
		}
	}
	return v, nil
}

func (a *API) readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 ||
		params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return nil, Refuse(WrongType, "")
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
		return nil, Refuse(TooSlow, "")
	}
	if err != nil {
		return nil, Refuse(InvalidRequest, "the body broke off")
	}
	if int64(len(b)) > limit {
		return nil, tooLarge(limit)
	}
	return b, nil
}

func tooLarge(limit int64) *Error {
	e := Refuse(TooLarge, "")
	e.Detail = map[string]any{"max_bytes": limit}
	return e
}

// One answer names at most so many faults, each path cut to so many bytes, so
// a small request never gets a large answer.
const (
	maxFaults = 100
	maxPath   = 200
)

// check collects the faults of one request.
type check struct{ faults []Field }

func (k *check) add(path, code string, s *schema) {
	if len(k.faults) == maxFaults {
		return
	}
	if len(path) > maxPath {
		path = strings.ToValidUTF8(path[:maxPath], "") + "..."
	}
	f := Field{Path: path, Code: code}
	switch {
	case s == nil:
	case code == "out_of_range":
		f.Min, f.Max = s.min, s.max
	case code == "not_allowed":
		f.Allowed = s.enum
	}
	k.faults = append(k.faults, f)
}

// text sets v from the values a path, query or header part was given.
func (k *check) text(v reflect.Value, f *field, path string, given []string) {
	s := f.schema
	if len(given) == 0 {
		if !f.optional {
			k.add(path, "missing", nil)
		}
		return
	}
	if s.kind == "array" {
		k.size(s, len(given), path)
		list := reflect.MakeSlice(v.Type(), len(given), len(given))
		for i, g := range given {
			k.one(list.Index(i), s.items, path+"["+strconv.Itoa(i)+"]", g)
		}
		v.Set(list)
		return
	}
	if len(given) > 1 {
		k.add(path, "repeated", nil)
		return
	}
	k.one(v, s, path, given[0])
}

func (k *check) one(v reflect.Value, s *schema, path, text string) {
	switch s.kind {
	case "string":
		k.str(s, text, path)
		v.SetString(text)
	case "integer":
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			k.add(path, "not_integer", nil)
			return
		}
		if n < *s.min || n > *s.max {
			k.add(path, "out_of_range", s)
			return
		}
		if v.CanUint() {
			v.SetUint(uint64(n))
		} else {
			v.SetInt(n)
		}
	case "boolean":
		if text != "true" && text != "false" {
			k.add(path, "not_boolean", nil)
			return
		}
		v.SetBool(text == "true")
	}
}

func (k *check) str(s *schema, text, path string) {
	if s.enum != nil && !slices.Contains(s.enum, text) {
		k.add(path, "not_allowed", s)
	}
	k.size(s, utf8.RuneCountInString(text), path)
}

func (k *check) size(s *schema, n int, path string) {
	if s.min != nil && int64(n) < *s.min || s.max != nil && int64(n) > *s.max {
		k.add(path, "out_of_range", s)
	}
}

// body walks the JSON once against s. The decoder itself refuses a name
// given twice and anything that is not JSON.
func (k *check) body(b []byte, s *schema) {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	err := k.value(dec, s, "")
	if err == nil {
		if _, err = dec.ReadToken(); err == io.EOF {
			return
		}
		k.add("", "text_after_json", nil)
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

func (k *check) value(dec *jsontext.Decoder, s *schema, path string) error {
	kind := dec.PeekKind()
	if kind == 'n' {
		if !s.nullable {
			k.add(path, "null", nil)
		}
		return dec.SkipValue()
	}
	want := map[string]string{"string": `"`, "integer": "0", "number": "0", "boolean": "tf", "array": "[", "object": "{", "map": "{"}[s.kind]
	if kind != 0 && !strings.ContainsRune(want, rune(kind)) {
		k.add(path, "not_"+strings.Replace(s.kind, "map", "object", 1), nil)
		return dec.SkipValue()
	}
	switch s.kind {
	case "array":
		return k.list(dec, s, path)
	case "object", "map":
		return k.object(dec, s, path)
	}
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	switch s.kind {
	case "string":
		k.str(s, tok.String(), path)
	case "integer":
		k.integer(s, tok.String(), path)
	}
	return nil
}

// integer takes 5, not 5.0 or 5e0: one spelling, the one every client sends.
func (k *check) integer(s *schema, text, path string) {
	n, err := strconv.ParseInt(text, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		n = math.MaxInt64
	case err != nil:
		k.add(path, "not_integer", nil)
		return
	}
	if n < *s.min || n > *s.max {
		k.add(path, "out_of_range", s)
	}
}

func (k *check) list(dec *jsontext.Decoder, s *schema, path string) error {
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	n := 0
	for ; dec.PeekKind() != ']'; n++ {
		if err := k.value(dec, s.items, path+"["+strconv.Itoa(n)+"]"); err != nil {
			return err
		}
	}
	k.size(s, n, path)
	_, err := dec.ReadToken()
	return err
}

func (k *check) object(dec *jsontext.Decoder, s *schema, path string) error {
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	got := map[string]bool{}
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name := tok.String()
		at, in := join(path, name), s.items
		if s.kind == "object" {
			got[name] = true
			i := slices.IndexFunc(s.fields, func(f *field) bool { return f.name == name })
			if i < 0 {
				k.add(at, "unknown", nil)
				if err := dec.SkipValue(); err != nil {
					return err
				}
				continue
			}
			in = s.fields[i].schema
		}
		if err := k.value(dec, in, at); err != nil {
			return err
		}
	}
	for _, f := range s.fields {
		if !f.optional && !got[f.name] {
			k.add(join(path, f.name), "missing", nil)
		}
	}
	_, err := dec.ReadToken()
	return err
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func dotted(p jsontext.Pointer) string {
	var out string
	for t := range p.Tokens() {
		if _, err := strconv.ParseUint(t, 10, 32); err == nil {
			out += "[" + t + "]"
			continue
		}
		out = join(out, t)
	}
	return out
}
