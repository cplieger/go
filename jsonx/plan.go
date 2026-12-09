package jsonx

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// plan is how the counting pass treats a container whose destination is one
// type: which names repeat, and where each member or element is decoded.
//
// Two names repeat when canon maps them to one string, nil meaning exactly
// equal. An object decoded into a struct folds its names, because
// json.Unmarshal matches struct fields case-insensitively, so two names that
// fold together are one field and nothing downstream can tell which
// occurrence won. A map or an interface keeps every distinct name as its own
// key, a numeric map key compared by value. Every destination the walk cannot
// resolve folds.
type plan struct {
	canon func(string) string
	// exact and folded map a struct's member names, as written and folded,
	// to field types; a nil value is a name with no single field.
	exact, folded map[string]reflect.Type
	// elem is the destination of every member or element of a non-struct.
	elem   reflect.Type
	fields bool
}

// unresolved is the plan of a destination the walk cannot see into.
var unresolved = &plan{canon: foldKey}

var plans sync.Map // reflect.Type to *plan

// planFor returns the cached plan for decoding a container into t.
func planFor(t reflect.Type) *plan {
	if t == nil {
		return unresolved
	}
	if p, ok := plans.Load(t); ok {
		return p.(*plan)
	}
	p, _ := plans.LoadOrStore(t, buildPlan(t))
	return p.(*plan)
}

func buildPlan(t reflect.Type) *plan {
	for t.Kind() == reflect.Pointer && !decodesItself(t) {
		t = t.Elem()
	}
	if decodesItself(t) {
		return unresolved
	}
	switch t.Kind() {
	case reflect.Struct:
		return structPlan(t)
	case reflect.Map:
		return &plan{elem: t.Elem(), canon: mapKey(t.Key())}
	case reflect.Interface:
		if t.NumMethod() == 0 {
			return &plan{elem: t}
		}
		return unresolved
	case reflect.Slice, reflect.Array:
		return &plan{elem: t.Elem(), canon: foldKey}
	default:
		return unresolved
	}
}

// mapKey returns how a map compares names as its keys. A key type that
// unmarshals its own text can map two names to one key, so it folds.
func mapKey(k reflect.Type) func(string) string {
	if decodesItself(k) {
		return foldKey
	}
	switch k.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(key string) string {
			if n, err := strconv.ParseInt(key, 10, 64); err == nil {
				return strconv.FormatInt(n, 10)
			}
			return key
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return func(key string) string {
			if n, err := strconv.ParseUint(key, 10, 64); err == nil {
				return strconv.FormatUint(n, 10)
			}
			return key
		}
	case reflect.Float32, reflect.Float64:
		return func(key string) string {
			if f, err := strconv.ParseFloat(key, 64); err == nil {
				return strconv.FormatFloat(f+0, 'g', -1, 64) // +0 makes -0 the key 0 is
			}
			return key
		}
	default:
		return nil
	}
}

var (
	unmarshalerType     = reflect.TypeFor[json.Unmarshaler]()
	unmarshalerFromType = reflect.TypeFor[jsonv2.UnmarshalerFrom]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// decodesItself reports a type whose own method decodes it, through a
// pointer or not, so its handling of names is its own.
func decodesItself(t reflect.Type) bool {
	for _, i := range []reflect.Type{unmarshalerType, unmarshalerFromType, textUnmarshalerType} {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
}

// structPlan maps a struct's direct fields by their JSON names. A promoted
// field's name is not mapped: a name only it could take resolves to nothing,
// and once any field is embedded no folded match resolves, since the field
// json.Unmarshal picks then depends on its dominance rules.
func structPlan(t reflect.Type) *plan {
	p := &plan{canon: foldKey, exact: map[string]reflect.Type{}, folded: map[string]reflect.Type{}, fields: true}
	for i := range t.NumField() {
		sf := t.Field(i)
		if sf.Anonymous {
			p.folded = nil
			continue
		}
		tag := sf.Tag.Get("json")
		if !sf.IsExported() || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = sf.Name
		} else if !plainTagName(name) {
			return &plan{canon: foldKey, fields: true}
		}
		addName(p.exact, name, sf.Type)
		if p.folded != nil {
			addName(p.folded, foldKey(name), sf.Type)
		}
	}
	return p
}

func addName(m map[string]reflect.Type, name string, t reflect.Type) {
	if _, taken := m[name]; taken {
		m[name] = nil
		return
	}
	m[name] = t
}

// plainTagName reports a tag name every encoding/json version takes as
// written: letters, digits and the punctuation its tag check allows.
func plainTagName(name string) bool {
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r) {
			return false
		}
	}
	return true
}

// member returns the destination type of the member named key, seen being
// key as this plan compares it. json.Unmarshal tries a struct field's exact
// name before a case-insensitive one.
func (p *plan) member(key, seen string) reflect.Type {
	if !p.fields {
		return p.elem
	}
	if t, ok := p.exact[key]; ok {
		return t
	}
	return p.folded[seen]
}
