package api

import (
	"encoding"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

const maxSafe = 1<<53 - 1 // the largest integer every JSON reader keeps exactly

// schema is what one Go type is on the wire. It is read once, at start, and
// serves both the checks and the description.
type schema struct {
	kind     string // string, integer, number, boolean, array, object, map
	name     string // component name of a named struct or enum
	goType   reflect.Type
	format   string
	nullable bool
	min, max *int64 // value of an integer, characters of a string, items of a list
	enum     []string
	items    *schema
	fields   []*field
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
	timeType = reflect.TypeFor[time.Time]()
	enumType = reflect.TypeFor[Enum]()
	textType = reflect.TypeFor[encoding.TextMarshaler]()
)

type reader struct{ seen map[reflect.Type]*schema }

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
	case t.Implements(enumType):
		s.kind, s.name, s.enum = "string", t.Name(), reflect.Zero(t).Interface().(Enum).Values()
	case t.Implements(textType):
		s.kind = "string"
	default:
		return s, rd.plain(t, s)
	}
	return s, nil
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
	case reflect.Float32, reflect.Float64:
		s.kind = "number"
	case reflect.Interface:
		s.kind = "any" // only answers: a client cannot check it
	case reflect.Slice:
		s.kind = "array"
		s.items, err = rd.of(t.Elem())
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("%s: a map needs text keys", t)
		}
		s.kind = "map"
		s.items, err = rd.of(t.Elem())
	case reflect.Struct:
		s.kind, s.name = "object", typeName(t)
		s.fields, err = rd.fields(t, "json", nil)
	default:
		return fmt.Errorf("%s has no fixed form on the wire", t)
	}
	return err
}

// typeName turns List[pkg.Title] into TitleList.
func typeName(t reflect.Type) string {
	base, arg, generic := strings.Cut(t.Name(), "[")
	if !generic {
		return base
	}
	arg = strings.TrimSuffix(arg, "]")
	return arg[strings.LastIndexByte(arg, '.')+1:] + base
}

// fields reads the members of t that carry tag, embedded structs flattened.
func (rd *reader) fields(t reflect.Type, tag string, at []int) ([]*field, error) {
	var out []*field
	for i := range t.NumField() {
		f := t.Field(i)
		index := append(append([]int{}, at...), i)
		name, opts, _ := strings.Cut(f.Tag.Get(tag), ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			in, err := rd.fields(f.Type, tag, index)
			if err != nil {
				return nil, err
			}
			out = append(out, in...)
			continue
		}
		if name == "-" || !f.IsExported() || name == "" && tag != "json" {
			continue
		}
		if name == "" {
			return nil, fmt.Errorf("%s.%s has no json name", t, f.Name)
		}
		if name == "__proto__" {
			return nil, fmt.Errorf("%s.%s: a page cannot hold the name __proto__", t, f.Name)
		}
		s, err := rd.of(f.Type)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t, f.Name, err)
		}
		if s, err = narrowed(s, f.Tag); err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t, f.Name, err)
		}
		optional := strings.Contains(opts, "omit") || strings.Contains(opts, "optional")
		out = append(out, &field{name: name, goName: f.Name, owner: t, optional: optional, index: index, schema: s})
	}
	return out, nil
}

// narrowed applies a field's min and max tags to a copy of s.
func narrowed(s *schema, tag reflect.StructTag) (*schema, error) {
	c := *s
	for _, b := range []struct {
		name string
		to   **int64
	}{{"min", &c.min}, {"max", &c.max}} {
		if v, ok := tag.Lookup(b.name); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s:%q is no whole number", b.name, v)
			}
			*b.to = &n
		}
	}
	return &c, nil
}

func bound(n int64) *int64 { return &n }
