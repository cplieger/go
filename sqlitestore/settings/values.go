package settings

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
)

func (s *Section[T]) fresh() (v T) {
	if s.Default != nil {
		v = s.Default()
	}
	return v
}

// decode reads a stored body. What it does not have comes from the default, and so
// does a field that has another type now: bad names it.
func (s *Section[T]) decode(body string) (v T, bad errcode.FieldErrors, err error) {
	return s.decodeOver(s.fresh(), body)
}

// decodeOver is decode with v in the place of the default.
func (*Section[T]) decodeOver(v T, body string) (_ T, bad errcode.FieldErrors, err error) {
	if body == "" {
		return v, nil, nil
	}
	def, err := json.Marshal(v)
	if err != nil {
		return v, nil, err
	}
	broken := errcode.FieldErrors{{Path: wholeBody, Code: errcode.FieldMalformed}}
	if !json.Valid([]byte(body)) {
		return v, broken, nil
	}
	var next T // decoding into the default would bring back deleted entries of its maps
	if read(overlay(reflect.TypeFor[T](), def, []byte(body), "", &bad), &next) != nil {
		return v, broken, nil
	}
	return next, bad, nil
}

// wholeBody is the path of a section that nobody can read any of.
const wholeBody = "body"

// broken reports a stored body that nobody can read any of. A field can be named "body" too.
func (*Section[T]) broken(body string, bad errcode.FieldErrors) bool {
	var fields map[string]json.RawMessage
	switch {
	case body == "":
		return false
	case fieldTypes(reflect.TypeFor[T]()) == nil: // the value is one, such as a list or a map
		return slices.ContainsFunc(bad, func(f errcode.Field) bool { return f.Path == wholeBody })
	}
	return json.Unmarshal([]byte(body), &fields) != nil || fields == nil
}

// overlay puts what is stored over the default, field by field. Only a struct has
// fields: a list or a map is replaced whole. What does not fit its type any more is
// left out, as little of it as can be, and bad gets its path.
func overlay(t reflect.Type, def, stored json.RawMessage, at string, bad *errcode.FieldErrors) json.RawMessage {
	var s map[string]json.RawMessage
	if fields := fieldTypes(t); fields != nil && json.Unmarshal(stored, &s) == nil && s != nil {
		var d map[string]json.RawMessage
		if json.Unmarshal(def, &d) != nil || d == nil { // the default is a pointer to nothing
			d = map[string]json.RawMessage{}
		}
		maps.DeleteFunc(s, func(name string, _ json.RawMessage) bool { return fields[name] == nil }) // the version has no such field any more
		for _, name := range slices.Sorted(maps.Keys(s)) {
			dv := d[name]
			if dv == nil {
				dv = empty(fields[name])
			}
			d[name] = overlay(fields[name], dv, s[name], below(t, at, name), bad)
		}
		return joined(d, def)
	}
	return whole(t, def, stored, at, bad)
}

// whole takes a stored value that has no fields, or what fits of it.
func whole(t reflect.Type, def, stored json.RawMessage, at string, bad *errcode.FieldErrors) json.RawMessage {
	if isNull(stored) && !canBeNull(t) {
		return def
	}
	if fits(t, stored) {
		return stored
	}
	if left := entries(t, stored, at, bad); left != nil && fits(t, left) {
		return left
	}
	*bad = append(*bad, errcode.Field{Path: cmp.Or(at, wholeBody), Code: errcode.FieldMalformed})
	return def
}

// asStored puts back into next, the body of a changed value, what this version cannot
// read of the stored one: whatever stands where a path of lost is and none of diff.
func asStored(t reflect.Type, next, stored json.RawMessage, at string, lost, diff []string) json.RawMessage {
	here := func(p string) bool { return touches(p, at) }
	if !slices.ContainsFunc(lost, here) {
		return next
	}
	if !slices.ContainsFunc(diff, here) {
		return stored
	}
	var n, s map[string]json.RawMessage // the places in a list can have changed
	if json.Unmarshal(next, &n) != nil || json.Unmarshal(stored, &s) != nil || n == nil {
		return next
	}
	fields := fieldTypes(t)
	for name, old := range s {
		in := fields[name]
		if fields == nil {
			in = inside(t)
		}
		if in == nil { // the version has no such field any more
			continue
		}
		now, there := n[name]
		path := below(t, at, name)
		if !there && !slices.Contains(lost, path) { // it was taken out
			continue
		}
		n[name] = asStored(in, now, old, path, lost, diff)
	}
	return joined(n, next)
}

func fits(t reflect.Type, b []byte) bool { return read(b, reflect.New(t).Interface()) == nil }

// read is json.Unmarshal with names as they are written: that one takes "Host" for "host".
func read(b []byte, v any) error {
	return jsonv2.Unmarshal(b, v, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false))
}

// entries goes through a list or a map of which some entry does not fit. One that
// cannot even be empty goes. It is nil for whatever is neither.
func entries(t reflect.Type, stored json.RawMessage, at string, bad *errcode.FieldErrors) json.RawMessage {
	t = held(t)
	var m map[string]json.RawMessage
	var l []json.RawMessage
	switch {
	case t.Kind() == reflect.Map && json.Unmarshal(stored, &m) == nil:
		for _, name := range slices.Sorted(maps.Keys(m)) {
			m[name] = overlay(t.Elem(), empty(t.Elem()), m[name], below(t, at, name), bad)
		}
		maps.DeleteFunc(m, func(_ string, b json.RawMessage) bool { return !fits(t.Elem(), b) })
		return joined(m, nil)
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && json.Unmarshal(stored, &l) == nil:
		for i := range l {
			l[i] = overlay(t.Elem(), empty(t.Elem()), l[i], fmt.Sprintf("%s[%d]", at, i), bad)
		}
		return joined(slices.DeleteFunc(l, func(b json.RawMessage) bool { return !fits(t.Elem(), b) }), nil)
	}
	return nil
}

func empty(t reflect.Type) json.RawMessage {
	return joined(reflect.Zero(t).Interface(), json.RawMessage("null"))
}

func joined(v any, otherwise json.RawMessage) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return otherwise
	}
	return b
}

// without takes the fields at these paths out of a value.
func without(t reflect.Type, body json.RawMessage, paths []string, at string) json.RawMessage {
	fields := fieldTypes(t)
	var all map[string]json.RawMessage
	if fields == nil || len(paths) == 0 || json.Unmarshal(body, &all) != nil {
		return body
	}
	for name, v := range all {
		p := below(t, at, name)
		switch in := func(lost string) bool { return touches(lost, p) }; {
		case slices.Contains(paths, p):
			delete(all, name)
		case fields[name] != nil && slices.ContainsFunc(paths, in):
			all[name] = without(fields[name], v, paths, p)
		}
	}
	return joined(all, body)
}

func isNull(b []byte) bool { return string(bytes.TrimSpace(b)) == "null" }

func canBeNull(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	}
	return t.Implements(reflect.TypeFor[orNull]())
}

// orNull is a type whose null is a value and no missing one, such as httpwire.Null.
type orNull interface{ NullOf() reflect.Type }

// held is what a pointer or such a type is of.
func held(t reflect.Type) reflect.Type {
	for {
		switch n, is := reflect.TypeAssert[orNull](reflect.Zero(t)); {
		case t.Kind() == reflect.Pointer:
			t = t.Elem()
		case is:
			t = n.NullOf()
		default:
			return t
		}
	}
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
	t = held(t)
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
	if t == nil || t.Implements(reflect.TypeFor[orNull]()) {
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
		return bare(f.Type) == reflect.TypeFor[masked.Secret]() || secretName(name) && !isNumber(bare(f.Type).Kind())
	}); at != "" {
		return nil, fmt.Errorf("the field %q holds a secret in the open: name it in Secrets instead", at)
	}
	if at := find(t, "", 0, func(f reflect.StructField, _ string) bool {
		_, how, _ := strings.Cut(f.Tag.Get("json"), ",")
		return strings.Contains(how, "string")
	}); at != "" {
		return nil, fmt.Errorf("the field %q is stored as a text by an option of its tag: take \"string\" away", at)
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
	for {
		t = held(t)
		switch t.Kind() {
		case reflect.Slice, reflect.Map, reflect.Array:
			t = t.Elem()
		default:
			return t
		}
	}
}

// openText returns the paths of all values named like a secret. The names of fields were
// looked at when the app started; the keys of a map are only known now.
func (*Section[T]) openText(v T) []string {
	g, err := generic(v)
	if err != nil {
		return nil
	}
	return openIn(reflect.TypeFor[T](), g, "")
}

func openIn(t reflect.Type, v any, at string) (all []string) {
	m, _ := v.(map[string]any)
	fields := fieldTypes(t)
	for _, name := range slices.Sorted(maps.Keys(m)) {
		ft := fields[name]
		if ft == nil {
			ft = inside(t)
		}
		// The key of a struct or of another map is the name a person gave to a row,
		// and what the row has is looked at by its own names.
		_, deeper := m[name].(map[string]any)
		row := deeper && ft.Kind() != reflect.Interface
		path := below(t, at, name)
		if secretName(name) && holdsText(m[name]) && !row {
			all = append(all, path)
			continue
		}
		all = append(all, openIn(ft, m[name], path)...)
	}
	list, _ := v.([]any)
	for i, x := range list {
		all = append(all, openIn(inside(t), x, fmt.Sprintf("%s[%d]", at, i))...)
	}
	return all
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

// secretName asks also for one of several: max_tokens is a number and never gets
// here, so "tokens" with a text is a list of them.
func secretName(name string) bool {
	return masked.IsCredentialName(name) || masked.IsCredentialName(strings.TrimSuffix(name, "s"))
}

// differences are the paths of the fields that differ, in the order of the
// alphabet.
func (*Section[T]) differences(a, b T) ([]string, error) {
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
	if isMapOf(t) && !t.Implements(reflect.TypeFor[orNull]()) && (isX || a == nil) && (isY || b == nil) { // no map is one without entries
		isX, isY = true, true
	}
	if !isX || !isY {
		if !equal(t, a, b) {
			*all = append(*all, at)
		}
		return
	}
	fields := fieldTypes(t)
	names := map[string]any{}
	maps.Copy(names, x)
	maps.Copy(names, y)
	for name := range names {
		_, inX := x[name]
		_, inY := y[name]
		if fields == nil && inX != inY { // an entry that is empty is there all the same
			*all = append(*all, below(t, at, name))
			continue
		}
		differ(cmp.Or(fields[name], inside(t)), x[name], y[name], below(t, at, name), all)
	}
}

// equal compares two values that are no maps. No list is one without entries.
func equal(t reflect.Type, a, b any) bool {
	x, isX := a.([]any)
	y, isY := b.([]any)
	form := t.Kind() == reflect.Interface && (isX || isY)
	if t.Kind() != reflect.Slice && !form || !isX && a != nil || !isY && b != nil {
		return reflect.DeepEqual(a, b)
	}
	return slices.EqualFunc(x, y, func(a, b any) bool {
		var changed []string
		differ(inside(t), a, b, "", &changed)
		return len(changed) == 0
	})
}

// below is the path of what a struct or a map has under a name.
func below(t reflect.Type, at, name string) string {
	if isMapOf(t) && (at != "" || !isForm(t)) {
		return fmt.Sprintf("%s[%s]", at, name)
	}
	return strings.TrimPrefix(at+"."+name, ".")
}

func isMapOf(t reflect.Type) bool {
	t = held(t)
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

// sayable is a path as an answer can have it. An entry of a map whose key cannot stand in
// one, such as "/config" or "a].b[c", is answered at its map.
func sayable(t reflect.Type, path string) string {
	for !(errcode.Field{Path: Join("s", path), Code: errcode.FieldMalformed}).Valid() || !has(t, path) {
		i := strings.LastIndex(path, "[")
		if i < 0 {
			break
		}
		path = path[:i]
	}
	return path
}

// has says whether a value of type t can have something at path.
func has(t reflect.Type, path string) bool {
	t = held(t)
	switch {
	case path == "", t.Kind() == reflect.Interface, isForm(t): // the last two are known while the app runs
		return true
	case path[0] == '[':
		_, rest, closed := strings.Cut(path, "]")
		return closed && inside(t) != reflect.TypeFor[any]() && has(inside(t), strings.TrimPrefix(rest, "."))
	}
	name := path
	if i := strings.IndexAny(path, ".["); i >= 0 {
		name = path[:i]
	}
	field := fieldTypes(t)[name]
	return field != nil && has(field, strings.TrimPrefix(path[len(name):], "."))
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

// inside is the type of what a map or a list has, or one without fields.
func inside(t reflect.Type) reflect.Type {
	t = held(t)
	switch t.Kind() {
	case reflect.Map, reflect.Slice, reflect.Array:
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
		v, bad, err := s.decode(body)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(bad, func(f errcode.Field) bool {
			return slices.ContainsFunc(x.For, func(at string) bool { return touches(f.Path, at) })
		}) {
			return false, nil // nobody can tell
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
