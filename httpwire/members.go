package httpwire

import (
	"cmp"
	"encoding"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"
)

// JSONField is one field of a struct as encoding/json's member selection
// reads it. S is the caller's handle for a type: the binder's is a
// reflect.Type, and a generator reading source builds the same fields
// from go/types, so both select a struct's members by one rule.
type JSONField[S comparable] struct {
	// Struct is the type the field names, as itself or through an unnamed
	// pointer, when that type is a struct, and the zero S for any other
	// field. Two fields naming one type carry equal handles.
	Struct S
	// Name is the field's Go name, and Tag its whole struct tag.
	Name string
	Tag  reflect.StructTag
	// Kind is the field type's kind, Elem the kind a pointer type points
	// to, and Len an array type's length.
	Kind, Elem reflect.Kind
	Len        int
	// Exported and Embedded are the field's own: an embedded field is
	// declared by its type alone.
	Exported, Embedded bool
	// Marshals: the field's type, through one pointer, or a pointer to it
	// has a MarshalJSON or MarshalText method, which writes the value's own
	// form. Unmarshals: a pointer to that type has an UnmarshalJSON or
	// UnmarshalText method, which reads it. A ",string" option does not
	// apply on the side a method takes.
	Marshals, Unmarshals bool
}

// JSONMember is a member of a struct as encoding/json reads and writes it.
type JSONMember struct {
	// Name is the member's JSON name, and Path the field's index at each
	// depth, from the struct's own fields down through the embedded ones
	// promoting it.
	Name string
	Path []int
	// Tagged: a json tag gives the name. BadName: that name has a character
	// outside letters, digits and !#$%&()*+-./:;<=>?@[]^_{|}~ and space:
	// the default Go 1.27 build reads the name up to a reserved character,
	// and classic encoding/json selects the field as if untagged.
	Tagged, BadName bool
	// Omittable: an omitzero option, or omitempty on a kind it can find
	// empty, which a struct never is and an array is only at length zero.
	Omittable bool
	// StringOption: the field has a ",string" option. Quoted: encoding/json
	// writes the member inside a JSON string under it, a boolean, number or
	// string under at most one pointer whose type has no marshaler.
	// ReadQuoted: it reads the member from inside one, the same with no
	// unmarshaler.
	StringOption, Quoted, ReadQuoted bool
	// Pointer: the field's type is a pointer. ViaPointer: an embedded
	// pointer promotes it, and encoding/json skips it when that is nil.
	Pointer, ViaPointer bool
}

// RequestOptional reports whether the binder lets a request leave m out:
// under an omit option that applies (Omittable), or as a pointer, which
// encoding/json leaves nil. Promotion through an embedded pointer adds no
// optionality: a member it promotes is required unless its own field is
// optional.
func (m JSONMember) RequestOptional() bool { return m.Omittable || m.Pointer }

// AnswerOptional reports whether encoding/json may write an answer without
// m: under an omit option, or promoted by an embedded pointer that is nil.
// A nil pointer member is written as null.
func (m JSONMember) AnswerOptional() bool { return m.Omittable || m.ViaPointer }

// JSONMembers answers struct t's JSON members by name, as SelectJSON
// selects them, and nil when t is no struct.
func JSONMembers(t reflect.Type) map[string]JSONMember {
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	members, _ := SelectJSON(t, reflectFields)
	out := make(map[string]JSONMember, len(members))
	for _, m := range members {
		out[m.Name] = m
	}
	return out
}

// SelectJSON answers struct root's JSON members in field order, and the
// names it drops as ambiguous, as the default Go 1.27 encoding/json selects
// them. It reads the structs one depth at a time, each once: a field of
// root is at depth 0, and the fields of a struct an unnamed field flattens
// one deeper. An embedded struct with no json name flattens, and so does a
// struct field whose tag has no json name and the embed option; an
// unexported field is// skipped unless it embeds a struct. The shallowest field of a name is the
// member, a tagged one over untagged ones at its depth; two at that depth,
// both tagged or both not, drop the name. A struct reached twice at one
// depth gives each of its fields twice there, as two candidates. fields
// lists a struct's fields.
func SelectJSON[S comparable](root S, fields func(S) []JSONField[S]) (members []JSONMember, ambiguous []string) {
	var s selection[S]
	visited := map[S]bool{}
	level, count := []jsonStruct[S]{{t: root}}, map[S]int{root: 1}
	for len(level) > 0 {
		s.next, s.count = nil, map[S]int{}
		for _, e := range level {
			if !visited[e.t] {
				visited[e.t] = true
				s.read(e, fields(e.t), count[e.t])
			}
		}
		level, count = s.next, s.count
	}
	return dominantMembers(s.found)
}

// jsonStruct is a struct SelectJSON reads: its handle, its path from the
// root, and whether an embedded pointer is on that path.
type jsonStruct[S comparable] struct {
	t    S
	path []int
	via  bool
}

// selection is SelectJSON's state: the candidates found so far, and the
// structs to read at the next depth, each once, with how often that depth
// reaches it.
type selection[S comparable] struct {
	count map[S]int
	found []JSONMember
	next  []jsonStruct[S]
}

// read adds struct e's fields fs, reached n times at its depth: each field
// a candidate, twice when n > 1, and each struct a field flattens to the
// next depth.
func (s *selection[S]) read(e jsonStruct[S], fs []JSONField[S], n int) {
	for i, f := range fs {
		tag := f.Tag.Get("json")
		if tag == "-" || !f.selectable() {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		path := append(slices.Clip(e.path), i)
		if name == "" && f.flattens(opts) {
			s.count[f.Struct]++
			if s.count[f.Struct] == 1 {
				s.next = append(s.next, jsonStruct[S]{f.Struct, path, e.via || f.Kind == reflect.Pointer})
			}
			continue
		}
		m := memberOf(f, name, opts)
		m.Path, m.ViaPointer = path, e.via
		s.found = append(s.found, m)
		if n > 1 {
			s.found = append(s.found, m)
		}
	}
}

// selectable reports whether encoding/json reads f: an exported field, or
// an embedded struct, whose exported fields it may promote.
func (f JSONField[S]) selectable() bool {
	var none S
	return f.Exported || f.Embedded && f.Struct != none
}

// flattens reports whether f, with no json name and the tag options opts,
// gives its struct's fields: an embedded struct, or a struct field under
// the embed option.
func (f JSONField[S]) flattens(opts string) bool {
	var none S
	return f.Struct != none && (f.Embedded || hasOption(opts, "embed"))
}

// memberOf is field f as a member under the json tag name and options.
func memberOf[S comparable](f JSONField[S], name, opts string) JSONMember {
	kind := f.Kind
	if kind == reflect.Pointer {
		kind = f.Elem
	}
	m := JSONMember{
		Name: cmp.Or(name, f.Name), Tagged: name != "", BadName: name != "" && !validJSONName(name),
		StringOption: hasOption(opts, "string"), Pointer: f.Kind == reflect.Pointer,
		Omittable: hasOption(opts, "omitzero") || hasOption(opts, "omitempty") && f.Kind != reflect.Struct && (f.Kind != reflect.Array || f.Len == 0),
	}
	m.Quoted = m.StringOption && quotableKind(kind) && !f.Marshals
	m.ReadQuoted = m.StringOption && quotableKind(kind) && !f.Unmarshals
	return m
}

// dominantMembers keeps each name's one dominant field of found, in field
// order, and lists the names that have none.
func dominantMembers(found []JSONMember) (members []JSONMember, ambiguous []string) {
	byName := map[string][]JSONMember{}
	for _, m := range found {
		byName[m.Name] = append(byName[m.Name], m)
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		cs := byName[name]
		depth := len(slices.MinFunc(cs, func(a, b JSONMember) int { return cmp.Compare(len(a.Path), len(b.Path)) }).Path)
		cs = slices.DeleteFunc(cs, func(m JSONMember) bool { return len(m.Path) > depth })
		tagged := slices.DeleteFunc(slices.Clone(cs), func(m JSONMember) bool { return !m.Tagged })
		switch {
		case len(tagged) == 1:
			members = append(members, tagged[0])
		case len(cs) == 1:
			members = append(members, cs[0])
		default:
			ambiguous = append(ambiguous, name)
		}
	}
	slices.SortFunc(members, func(a, b JSONMember) int { return slices.Compare(a.Path, b.Path) })
	return members, ambiguous
}

// reflectFields lists struct t's fields for SelectJSON.
func reflectFields(t reflect.Type) []JSONField[reflect.Type] {
	out := make([]JSONField[reflect.Type], 0, t.NumField())
	for f := range t.Fields() {
		jf := JSONField[reflect.Type]{Name: f.Name, Tag: f.Tag, Exported: f.IsExported(), Embedded: f.Anonymous, Kind: f.Type.Kind()}
		target := f.Type
		switch jf.Kind {
		case reflect.Pointer:
			target = f.Type.Elem()
			jf.Elem = target.Kind()
		case reflect.Array:
			jf.Len = f.Type.Len()
		default:
			// No other kind has an element or a length the rule reads.
		}
		// encoding/json flattens a struct or an unnamed pointer to one.
		if target.Kind() == reflect.Struct && (jf.Kind != reflect.Pointer || f.Type.Name() == "") {
			jf.Struct = target
		}
		jf.Marshals, jf.Unmarshals = implementsAny(target, marshalerTypes), implementsAny(target, unmarshalerTypes)
		out = append(out, jf)
	}
	return out
}

// marshalerTypes and unmarshalerTypes are the methods through which
// encoding/json writes and reads a value's own form.
var (
	marshalerTypes   = []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()}
	unmarshalerTypes = []reflect.Type{reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()}
)

// implementsAny reports whether t or a pointer to it implements one of is.
func implementsAny(t reflect.Type, is []reflect.Type) bool {
	return slices.ContainsFunc(is, func(i reflect.Type) bool {
		return t.Implements(i) || reflect.PointerTo(t).Implements(i)
	})
}

// quotableKind reports whether encoding/json's ",string" option applies to
// a value of kind k: a boolean, an integer, a float or a string.
func quotableKind(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.String, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	default:
		return false
	}
}

// validJSONName is encoding/json's v1 isValidTag
// (https://cs.opensource.google/go/go/+/refs/tags/go1.27.5:src/encoding/json/encode.go;l=946).
// Classic v1 ignores a name outside this set and selects the field as if
// untagged, by its Go name or, for an embedded struct, by promoting its
// fields, while the default Go 1.27 build (GOEXPERIMENT=jsonv2) reads the
// name up to a reserved character.
func validJSONName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c) && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			return false
		}
	}
	return true
}
