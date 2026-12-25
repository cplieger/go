package api

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxSafe = 1<<53 - 1 // the largest integer every JSON reader keeps exactly

// The kinds of a schema, by the words of OpenAPI where it has one.
const (
	kindString  = "string"
	kindInteger = "integer"
	kindNumber  = "number"
	kindBoolean = "boolean"
	kindArray   = "array"
	kindObject  = "object"
	kindMap     = "map" // an object whose names are data
	kindAny     = "any"
)

// schema is what one Go type is on the wire. It is read once, at start, and
// serves the checks, the description and the page code.
type schema struct {
	kind     string // kindString and so on
	name     string // component name of a named struct or enum
	goType   reflect.Type
	format   string
	nullable bool
	min, max *int64 // value of a number, characters of a string, entries of a list or map
	enum     []string
	keys     []string  // the words a map's names must be, nil for any
	items    *schema   // of a list or a map
	fields   *[]*field // shared by all copies, so a type may hold itself
}

type field struct {
	name, goName string
	owner        reflect.Type // the struct that declares it, for its comment
	optional     bool
	index        []int
	schema       *schema
}

// mark stands behind the name of a field that may be left out.
func (f *field) mark() string { return map[bool]string{true: "?"}[f.optional] }

// worded is a string type that lists its values.
type worded interface{ Values() []string }

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
	rawType      = reflect.TypeFor[json.RawMessage]()
	enumType     = reflect.TypeFor[worded]()
	textType     = reflect.TypeFor[encoding.TextMarshaler]()
	untextType   = reflect.TypeFor[encoding.TextUnmarshaler]()
	ownJSON      = []reflect.Type{
		reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[jsonv2.MarshalerTo](), reflect.TypeFor[jsonv2.UnmarshalerFrom](),
	}
)

func custom(t reflect.Type) bool {
	return slices.ContainsFunc(ownJSON, func(own reflect.Type) bool { return t.Implements(own) || reflect.PointerTo(t).Implements(own) })
}

// loose reports an interface somewhere in s.
func (s *schema) loose(seen map[*[]*field]bool) bool {
	switch {
	case s.items != nil:
		return s.items.loose(seen)
	case s.fields != nil && !seen[s.fields]:
		seen[s.fields] = true
		return slices.ContainsFunc(*s.fields, func(f *field) bool { return f.schema.loose(seen) })
	}
	return s.kind == kindAny && s.goType != rawType
}

// taken are the names the page code and the description use themselves.
var taken = []string{
	"Error", "Field", "Refusal", "Result", "Shape", "CallFacts", "Options", "WatchOptions", "Calls", "Streams", "Addresses",
	"Array", "Record", "Promise", "Blob", "Response", "Map", "Set", "Date", "Object", "String", "Number", "Boolean", "Symbol",
}

var ownPath = reflect.TypeFor[Field]().PkgPath()

type reader struct {
	seen  map[reflect.Type]*schema
	names map[string]reflect.Type
}

func newReader() *reader {
	return &reader{seen: map[reflect.Type]*schema{}, names: map[string]reflect.Type{}}
}

func (rd *reader) of(t reflect.Type) (*schema, error) {
	if s := rd.seen[t]; s != nil {
		return s, nil
	}
	if t.Kind() == reflect.Pointer {
		if t.Elem().Kind() == reflect.Pointer {
			return nil, fmt.Errorf("%s points to a pointer: one null is enough", t)
		}
		in, err := rd.of(t.Elem())
		if err != nil {
			return nil, err
		}
		c := *in
		c.nullable = true
		return &c, nil
	}
	s := &schema{goType: t}
	if t.Name() != "" && t.PkgPath() != "" {
		rd.seen[t] = s
	}
	switch {
	case t == timeType:
		s.kind, s.format = kindString, "date-time"
	case t == rawType:
		s.kind = kindAny
	case ownForm(t) != nil:
		return nil, ownForm(t)
	case t.Implements(enumType):
		s.kind, s.name, s.enum = kindString, typeName(t), valuesOf(t)
		return s, rd.named(s)
	case t.Implements(textType):
		s.kind = kindString
	default:
		return s, rd.plain(t, s)
	}
	return s, nil
}

// ownForm refuses a type that goes over the wire in a way nobody can describe
// or check.
func ownForm(t reflect.Type) error {
	writes, reads := t.Implements(textType), reflect.PointerTo(t).Implements(untextType)
	switch {
	case custom(t):
		return fmt.Errorf("%s reads or writes its own JSON, which nobody can describe or check: use a plain type", t)
	case t == durationType:
		return errors.New("a time.Duration has no form every reader knows: use a whole number and name its unit, such as wait_ms")
	case !writes && (reads || reflect.PointerTo(t).Implements(textType)):
		return fmt.Errorf("%s needs MarshalText with a receiver that is no pointer, beside UnmarshalText", t)
	case writes && !reads && !t.Implements(enumType):
		return fmt.Errorf("%s writes itself as text but cannot read it back", t)
	case t.Implements(enumType) && t.Kind() != reflect.String:
		return fmt.Errorf("%s has Values but is no string type", t)
	}
	return nil
}

// sure is v as the T it is by the way it was made.
func sure[T any](v any) T {
	if t, ok := v.(T); ok {
		return t
	}
	panic(fmt.Sprintf("%T is no %s", v, reflect.TypeFor[T]()))
}

// valuesOf are the words of t, which implements worded.
func valuesOf(t reflect.Type) []string { return sure[worded](reflect.Zero(t).Interface()).Values() }

// named refuses a component name that already means something else.
func (rd *reader) named(s *schema) error {
	if s.name == "" {
		return nil
	}
	if was := rd.names[s.name]; was != nil && was != s.goType {
		return fmt.Errorf("two types are called %s: %s and %s", s.name, was, s.goType)
	}
	if slices.Contains(taken, s.name) && s.goType.PkgPath() != ownPath {
		return fmt.Errorf("a type cannot be called %s: the description and the page code use that name", s.name)
	}
	rd.names[s.name] = s.goType
	return nil
}

func (rd *reader) plain(t reflect.Type, s *schema) (err error) { //nolint:gocyclo // one flat switch over the kinds of Go
	switch t.Kind() {
	case reflect.Bool:
		s.kind = kindBoolean
	case reflect.String:
		s.kind = kindString
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s.kind = kindInteger
		s.min, s.max = new(int64(-maxSafe)), new(int64(maxSafe))
		if b := t.Bits(); b < 64 {
			s.min, s.max = new(int64(-1<<(b-1))), new(int64(1<<(b-1)-1))
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s.kind = kindInteger
		s.min, s.max = new(int64(0)), new(int64(maxSafe))
		if b := t.Bits(); b < 64 {
			s.max = new(int64(1<<b - 1))
		}
	case reflect.Float32:
		return errors.New("a float32 rounds what was checked: use float64")
	case reflect.Float64:
		s.kind = kindNumber
	case reflect.Interface:
		s.kind = kindAny // only answers: a client cannot check it
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			s.kind, s.format = kindString, "byte" // base64
			return nil
		}
		s.kind = kindArray
		s.items, err = rd.of(t.Elem())
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("%s: a map needs text keys", t)
		}
		if t.Key().Implements(enumType) {
			s.keys = valuesOf(t.Key())
		}
		s.kind = kindMap
		s.items, err = rd.of(t.Elem())
	case reflect.Struct:
		s.kind, s.name, s.fields = kindObject, typeName(t), &[]*field{}
		if clash := rd.named(s); clash != nil {
			return clash
		}
		*s.fields, err = rd.fields(t, "json", nil)
	default:
		return fmt.Errorf("%s has no fixed form on the wire", t)
	}
	return err
}

// typeName turns List[pkg.Title] into TitleList and Many[int] into IntMany. It
// begins with a capital, also where the Go type is the app's private one.
func typeName(t reflect.Type) string {
	parts := strings.FieldsFunc(t.Name(), func(r rune) bool { return r == '[' || r == ']' || r == ',' })
	for i, p := range parts {
		p = p[strings.LastIndexAny(p, "./")+1:]
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	slices.Reverse(parts)
	return strings.Join(parts, "")
}

// fields reads the members of t that carry tag, embedded structs flattened.
func (rd *reader) fields(t reflect.Type, tag string, at []int) ([]*field, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("%s is no struct", t)
	}
	var out []*field
	for i := range t.NumField() {
		in, err := rd.fieldsAt(t, i, tag, append(slices.Clone(at), i))
		if err != nil {
			return nil, err
		}
		out = append(out, in...)
	}
	for i, f := range out {
		if slices.ContainsFunc(out[:i], func(o *field) bool { return o.name == f.name }) {
			return nil, fmt.Errorf("%s has the name %s twice", t, f.name)
		}
	}
	return out, nil
}

// fieldsAt is what member i of t gives: itself, the fields of an embedded
// struct, or nothing when it does not carry tag.
func (rd *reader) fieldsAt(t reflect.Type, i int, tag string, index []int) ([]*field, error) {
	f := t.Field(i)
	name, opts, _ := strings.Cut(f.Tag.Get(tag), ",")
	embedded := f.Anonymous && name == ""
	switch {
	case embedded && f.Type.Kind() == reflect.Struct:
		return rd.fields(f.Type, tag, index)
	case embedded && f.Type.Kind() == reflect.Pointer:
		return nil, fmt.Errorf("%s embeds %s: embed it by value", t, f.Type)
	case name == "-" || !f.IsExported() || name == "" && tag != "json":
		return nil, nil
	}
	s, err := rd.field(f, name, opts)
	if err != nil {
		return nil, fmt.Errorf("%s.%s: %w", t, f.Name, err)
	}
	optional := strings.Contains(opts, "omit") || strings.Contains(opts, "optional")
	return []*field{{name: name, goName: f.Name, owner: t, optional: optional, index: index, schema: s}}, nil
}

func (rd *reader) field(f reflect.StructField, name, opts string) (*schema, error) {
	switch {
	case name == "":
		return nil, errors.New("it has no json name")
	case name == "__proto__":
		return nil, errors.New("a page cannot hold the name __proto__")
	case strings.ContainsAny(name, "'\"\\` \t"):
		return nil, fmt.Errorf("the name %s holds a quote or a blank", name)
	}
	for opt := range strings.SplitSeq(opts, ",") {
		if !slices.Contains([]string{"", "omitempty", "omitzero", "optional"}, opt) {
			return nil, fmt.Errorf("the option %s changes the form in a way nobody describes", opt)
		}
	}
	s, err := rd.of(f.Type)
	if err != nil {
		return nil, err
	}
	return narrowed(s, f.Tag)
}

// narrowed applies a field's min and max tags to a copy of s.
func narrowed(s *schema, tag reflect.StructTag) (*schema, error) {
	c := *s
	for _, b := range []struct {
		name string
		to   **int64
	}{{"min", &c.min}, {"max", &c.max}} {
		v, ok := tag.Lookup(b.name)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		switch {
		case err != nil:
			return nil, fmt.Errorf("%s:%q is no whole number", b.name, v)
		case !slices.Contains([]string{kindString, kindInteger, kindNumber, kindArray, kindMap}, c.kind):
			return nil, fmt.Errorf("%s has no meaning for a %s", b.name, c.kind)
		case c.enum != nil || c.format != "":
			return nil, fmt.Errorf("%s has no meaning for %s", b.name, s.goType)
		case c.kind == kindInteger && (n < *s.min || n > *s.max):
			return nil, fmt.Errorf("%s:%q does not fit into %s", b.name, v, s.goType)
		}
		*b.to = &n
	}
	return &c, nil
}

// member is the field called name, nil when there is none.
func (s *schema) member(name string) *field {
	for _, f := range *s.fields {
		if f.name == name {
			return f
		}
	}
	return nil
}
