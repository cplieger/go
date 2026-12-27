package settings

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/masked"
)

func (s *Section[T]) fresh() (v T) {
	if s.Default != nil {
		v = s.Default()
	}
	return v
}

// decode reads a stored body. What it does not have comes from the default. A
// field that has another type now is empty, and bad names it.
func (s *Section[T]) decode(body string) (v T, bad errcode.FieldErrors, err error) {
	v = s.fresh()
	if body == "" {
		return v, nil, nil
	}
	def, err := json.Marshal(v)
	if err != nil {
		return v, nil, err
	}
	var next T // decoding into the default would bring back deleted entries of its maps
	err = json.Unmarshal(overlay(reflect.TypeFor[T](), def, []byte(body)), &next)
	if e, is := errors.AsType[*json.UnmarshalTypeError](err); is {
		return next, errcode.FieldErrors{{Path: cmp.Or(e.Field, "body"), Code: errcode.FieldMalformed}}, nil
	}
	if err != nil {
		return v, nil, fmt.Errorf("settings: section %q is no valid JSON", s.Name)
	}
	return next, nil, nil
}

// overlay puts what is stored over the default, field by field. Only a struct has
// fields: a list or a map is replaced whole.
func overlay(t reflect.Type, def, stored json.RawMessage) json.RawMessage {
	fields := fieldTypes(t)
	var d, s map[string]json.RawMessage
	if fields == nil || json.Unmarshal(def, &d) != nil || json.Unmarshal(stored, &s) != nil || d == nil || s == nil {
		if isNull(stored) && !canBeNull(t) {
			return def
		}
		return stored
	}
	for name, v := range s {
		ft, is := fields[name]
		if !is {
			continue // the version has no such field any more
		}
		if dv, has := d[name]; has {
			v = overlay(ft, dv, v)
		}
		d[name] = v
	}
	all, err := json.Marshal(d)
	if err != nil {
		return stored
	}
	return all
}

func isNull(b []byte) bool { return string(bytes.TrimSpace(b)) == "null" }

func canBeNull(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	}
	return false
}

var (
	jsonText = reflect.TypeFor[json.Marshaler]()
	text     = reflect.TypeFor[encoding.TextMarshaler]()
)

// fieldTypes are the fields of a struct by their names in JSON, nil for whatever
// is no struct there.
func fieldTypes(t reflect.Type) map[string]reflect.Type {
	fields := structFields(t)
	if fields == nil {
		return nil
	}
	all := make(map[string]reflect.Type, len(fields))
	for name, f := range fields {
		all[name] = f.Type
	}
	return all
}

func structFields(t reflect.Type) map[string]reflect.StructField {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.Implements(jsonText) || t.Implements(text) || reflect.PointerTo(t).Implements(jsonText) || reflect.PointerTo(t).Implements(text) {
		return nil
	}
	all, inner := map[string]reflect.StructField{}, map[string]reflect.StructField{}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		embedded := f.Anonymous && bare(f.Type).Kind() == reflect.Struct
		switch {
		case name == "-" || !f.IsExported() && !embedded:
		case embedded && name == "": // its fields stand beside the others, which win
			maps.Copy(inner, structFields(f.Type))
		default:
			all[cmp.Or(name, f.Name)] = f
		}
	}
	maps.Copy(inner, all)
	return inner
}

// fieldsOf returns the names of the fields, nil where they are only known while
// the app runs. It refuses a type that would keep a secret in the open.
func fieldsOf(v any) ([]string, error) {
	t := reflect.TypeOf(v)
	if t == nil {
		return nil, errors.New("its type is no struct and no map")
	}
	fields := fieldTypes(t)
	if fields == nil {
		if t.Kind() != reflect.Map {
			return nil, errors.New("its type is no struct and no map")
		}
		return nil, nil
	}
	if at := find(t, "", 0, func(f reflect.StructField, name string) bool {
		return bare(f.Type) == reflect.TypeFor[masked.Secret]() || namedLikeASecret(name) && !isNumber(bare(f.Type).Kind())
	}); at != "" {
		return nil, fmt.Errorf("the field %q holds a secret in the open: name it in Secrets instead", at)
	}
	if at := find(t, "", 0, func(f reflect.StructField, _ string) bool {
		_, how, _ := strings.Cut(f.Tag.Get("json"), ",")
		return strings.Contains(how, "omit")
	}); at != "" {
		return nil, fmt.Errorf("the field %q is left out when it is empty, so a chosen \"off\" would read as the default: take omitempty and omitzero away", at)
	}
	return slices.Collect(maps.Keys(fields)), nil
}

// find returns the path of a field, at any depth, for which is says yes.
func find(t reflect.Type, at string, deep int, is func(f reflect.StructField, name string) bool) string {
	const deepest = 8 // a type can hold itself
	t = bare(t)
	fields := structFields(t)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		f := fields[name]
		path := strings.TrimPrefix(at+"."+name, ".")
		if is(f, name) {
			return path
		}
		if deep < deepest {
			if found := find(f.Type, path, deep+1, is); found != "" {
				return found
			}
		}
	}
	return ""
}

// bare is what a pointer, a list or a map is of.
func bare(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	return t
}

// openText returns the path of a value named like a secret in a form that is only
// known while the app runs.
func (s *Section[T]) openText(v T) string {
	if fieldTypes(reflect.TypeFor[T]()) != nil { // looked at when the app started
		return ""
	}
	g, err := generic(v)
	if err != nil {
		return ""
	}
	return openIn(g, "")
}

func openIn(v any, at string) string {
	m, _ := v.(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(m)) {
		path := strings.TrimPrefix(at+"."+name, ".")
		if namedLikeASecret(name) && holdsText(m[name]) {
			return path
		}
		if found := openIn(m[name], path); found != "" {
			return found
		}
	}
	list, _ := v.([]any)
	for i, x := range list {
		if found := openIn(x, fmt.Sprintf("%s[%d]", at, i)); found != "" {
			return found
		}
	}
	return ""
}

func holdsText(v any) bool {
	switch v := v.(type) {
	case nil, bool, json.Number:
		return false
	case string:
		return v != ""
	}
	return true
}

// isNumber says that a kind holds no text: a token's lifetime is no token.
func isNumber(k reflect.Kind) bool {
	return k >= reflect.Bool && k <= reflect.Complex128 && k != reflect.Uint8
}

func namedLikeASecret(name string) bool {
	n := strings.TrimSuffix(strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(name)), "s")
	for _, end := range []string{"password", "passwd", "passphrase", "secret", "token", "apikey", "privatekey", "credential"} {
		if strings.HasSuffix(n, end) {
			return true
		}
	}
	return n == "pas" // "pass", without the last letter
}

// differences are the paths of the fields that differ, in the order of the
// alphabet.
func (s *Section[T]) differences(a, b T) ([]string, error) {
	x, e1 := generic(a)
	y, e2 := generic(b)
	if err := errors.Join(e1, e2); err != nil {
		return nil, err
	}
	var all []string
	differ(reflect.TypeFor[T](), x, y, "", &all)
	slices.Sort(all)
	return all, nil
}

// generic is a value as JSON has it.
func generic(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return anyOf(b)
}

func anyOf(b []byte) (v any, err error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	err = d.Decode(&v)
	return v, err
}

func differ(t reflect.Type, a, b any, at string, all *[]string) {
	x, isX := a.(map[string]any)
	y, isY := b.(map[string]any)
	if isMapOf(t) && (isX || a == nil) && (isY || b == nil) { // no map is one without entries
		isX, isY = true, true
	}
	if !isX || !isY {
		if !reflect.DeepEqual(a, b) {
			*all = append(*all, at)
		}
		return
	}
	fields := fieldTypes(t)
	names := map[string]any{}
	maps.Copy(names, x)
	maps.Copy(names, y)
	for name := range names {
		ft := fields[name]
		if ft == nil {
			ft = inside(t)
		}
		differ(ft, x[name], y[name], below(t, at, name), all)
	}
}

// below is the path of what a struct or a map has under a name.
func below(t reflect.Type, at, name string) string {
	if isMapOf(t) && (at != "" || !isForm(t)) {
		return fmt.Sprintf("%s[%s]", at, name)
	}
	return strings.TrimPrefix(at+"."+name, ".")
}

func isMapOf(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Map
}

// isForm says that the keys of the outermost map are the fields of a form that is
// only known while the app runs.
func isForm(t reflect.Type) bool {
	return t.Kind() == reflect.Map && t.Elem().Kind() == reflect.Interface
}

// Join puts the name of a section before a path inside it: "mail" and "retry.times"
// are "mail.retry.times", "profiles" and "[medium].memory" are
// "profiles[medium].memory".
func Join(section, path string) string {
	if path == "" || strings.HasPrefix(path, "[") {
		return section + path
	}
	return section + "." + path
}

// touches says whether a change of one path concerns another: it is the same, lies
// in it or has it inside.
func touches(changed, path string) bool {
	in := func(a, b string) bool {
		rest, is := strings.CutPrefix(a, b)
		return is && (rest == "" || b == "" || rest[0] == '.' || rest[0] == '[')
	}
	return in(changed, path) || in(path, changed)
}

// inside is the type of the values of a map, or one without fields.
func inside(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Map {
		return t.Elem()
	}
	return reflect.TypeFor[any]()
}

// same says whether a secret was given for the same in two stored bodies. What is
// not there is never the same.
func (s *Section[T]) same(x Secret, a, b string) (bool, error) {
	if slices.Equal(x.For, Always) {
		return true, nil
	}
	var both [2]map[string]any
	for i, body := range []string{a, b} {
		v, _, err := s.decode(body)
		if err != nil {
			return false, err
		}
		g, err := generic(v)
		if err != nil {
			return false, err
		}
		both[i], _ = g.(map[string]any)
	}
	for _, f := range x.For {
		x, one := both[0][f]
		y, two := both[1][f]
		if !one || !two || !reflect.DeepEqual(x, y) {
			return false, nil
		}
	}
	return true, nil
}
