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

// schema is what one Go type is on the wire. It is read once, at start, and
// serves the checks, the description and the page code.
type schema struct {
	kind     string // string, integer, number, boolean, array, object, map, any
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

// Enum is a string type that lists its values.
type Enum interface{ Values() []string }

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
	rawType      = reflect.TypeFor[json.RawMessage]()
	enumType     = reflect.TypeFor[Enum]()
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
	return s.kind == "any" && s.goType != rawType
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
		s.kind, s.format = "string", "date-time"
	case t == rawType:
		s.kind = "any"
	case custom(t):
		return nil, fmt.Errorf("%s reads or writes its own JSON, which nobody can describe or check: use a plain type", t)
	case t == durationType:
		return nil, errors.New("a time.Duration has no form every reader knows: use a whole number and name its unit, such as wait_ms")
	case t.Implements(enumType) && t.Kind() != reflect.String:
		return nil, fmt.Errorf("%s has Values but is no string type", t)
	case t.Implements(enumType):
		s.kind, s.name, s.enum = "string", t.Name(), reflect.Zero(t).Interface().(Enum).Values()
		return s, rd.named(s)
	case t.Implements(textType):
		if !reflect.PointerTo(t).Implements(untextType) {
			return nil, fmt.Errorf("%s writes itself as text but cannot read it back", t)
		}
		s.kind = "string"
	default:
		return s, rd.plain(t, s)
	}
	return s, nil
}

// named refuses a component name that already means something else.
func (rd *reader) named(s *schema) error {
	if was := rd.names[s.name]; was != nil && was != s.goType {
		return fmt.Errorf("two types are called %s: %s and %s", s.name, was, s.goType)
	}
	if slices.Contains(taken, s.name) && s.goType.PkgPath() != ownPath {
		return fmt.Errorf("a type cannot be called %s: the description and the page code use that name", s.name)
	}
	rd.names[s.name] = s.goType
	return nil
}

func (rd *reader) plain(t reflect.Type, s *schema) (err error) {
	switch t.Kind() {
	case reflect.Bool:
		s.kind = "boolean"
	case reflect.String:
		s.kind = "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s.kind = "integer"
		s.min, s.max = bound(-maxSafe), bound(maxSafe)
		if b := t.Bits(); b < 64 {
			s.min, s.max = bound(-1<<(b-1)), bound(1<<(b-1)-1)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s.kind = "integer"
		s.min, s.max = bound(0), bound(maxSafe)
		if b := t.Bits(); b < 64 {
			s.max = bound(1<<b - 1)
		}
	case reflect.Float32:
		return errors.New("a float32 rounds what was checked: use float64")
	case reflect.Float64:
		s.kind = "number"
	case reflect.Interface:
		s.kind = "any" // only answers: a client cannot check it
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			s.kind, s.format = "string", "byte" // base64
			return nil
		}
		s.kind = "array"
		s.items, err = rd.of(t.Elem())
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("%s: a map needs text keys", t)
		}
		if t.Key().Implements(enumType) {
			s.keys = reflect.Zero(t.Key()).Interface().(Enum).Values()
		}
		s.kind = "map"
		s.items, err = rd.of(t.Elem())
	case reflect.Struct:
		s.kind, s.name, s.fields = "object", typeName(t), &[]*field{}
		if s.name != "" {
			if err := rd.named(s); err != nil {
				return err
			}
		}
		*s.fields, err = rd.fields(t, "json", nil)
	default:
		return fmt.Errorf("%s has no fixed form on the wire", t)
	}
	return err
}

// typeName turns List[pkg.Title] into TitleList.
func typeName(t reflect.Type) string {
	parts := strings.FieldsFunc(t.Name(), func(r rune) bool { return r == '[' || r == ']' || r == ',' })
	for i, p := range parts {
		parts[i] = p[strings.LastIndexAny(p, "./")+1:]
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
		f := t.Field(i)
		index := append(slices.Clone(at), i)
		name, opts, _ := strings.Cut(f.Tag.Get(tag), ",")
		if f.Anonymous && name == "" {
			switch f.Type.Kind() {
			case reflect.Struct:
				in, err := rd.fields(f.Type, tag, index)
				if err != nil {
					return nil, err
				}
				out = append(out, in...)
				continue
			case reflect.Pointer:
				return nil, fmt.Errorf("%s embeds %s: embed it by value", t, f.Type)
			}
		}
		if name == "-" || !f.IsExported() || name == "" && tag != "json" {
			continue
		}
		s, err := rd.field(f, name, opts)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t, f.Name, err)
		}
		optional := strings.Contains(opts, "omit") || strings.Contains(opts, "optional")
		out = append(out, &field{name: name, goName: f.Name, owner: t, optional: optional, index: index, schema: s})
	}
	for i, f := range out {
		if slices.ContainsFunc(out[:i], func(o *field) bool { return o.name == f.name }) {
			return nil, fmt.Errorf("%s has the name %s twice", t, f.name)
		}
	}
	return out, nil
}

func (rd *reader) field(f reflect.StructField, name, opts string) (*schema, error) {
	switch {
	case name == "":
		return nil, errors.New("it has no json name")
	case name == "__proto__":
		return nil, errors.New("a page cannot hold the name __proto__")
	case slices.Contains(strings.Split(opts, ","), "string"):
		return nil, errors.New("the option string is not described: use a text type")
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
		case !slices.Contains([]string{"string", "integer", "number", "array", "map"}, c.kind):
			return nil, fmt.Errorf("%s has no meaning for a %s", b.name, c.kind)
		case c.kind == "integer" && (n < *s.min || n > *s.max):
			return nil, fmt.Errorf("%s:%q does not fit into %s", b.name, v, s.goType)
		}
		*b.to = &n
	}
	return &c, nil
}

func bound(n int64) *int64 { return &n }

// member is the field called name, nil when there is none.
func (s *schema) member(name string) *field {
	for _, f := range *s.fields {
		if f.name == name {
			return f
		}
	}
	return nil
}
