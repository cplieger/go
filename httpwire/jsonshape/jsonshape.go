// Package jsonshape is the rule by which the default Go 1.27 encoding/json
// selects a struct's members, picks a type's codec on each side and carries
// a map key, written once over any handle a caller names its types by, so a
// reader of values (Fields, over reflect.Type) and a reader of source (over
// go/types) describe one type alike. It imports only the standard library.
package jsonshape

import (
	"cmp"
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// Field is one field of a struct as encoding/json's member selection reads
// it. S is the caller's handle for a type: Fields builds the fields over
// reflect.Type, and a generator reading source builds the same fields from
// go/types, so both select a struct's members by one rule.
type Field[S comparable] struct {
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
	// Codecs is how encoding/json writes and reads the field's type,
	// through one pointer: Classify's answer for it.
	Codecs Codecs
}

// Codec is how encoding/json writes or reads a type on one side.
type Codec uint8

const (
	// CodecKind is a side no method takes, so the type's kind does: a
	// struct by its members, a list by its items and a scalar as itself,
	// where a ",string" option quotes a boolean, number or string.
	CodecKind Codec = iota
	// CodecText is AppendText or MarshalText writing the type, or
	// UnmarshalText reading it, as a JSON string.
	CodecText
	// CodecJSON is MarshalJSONTo or MarshalJSON writing the type, or
	// UnmarshalJSONFrom or UnmarshalJSON reading it, in a form of its own.
	CodecJSON
)

// Side is the way a JSON value crosses encoding/json: SideRead, read into a
// Go value, or SideWrite, written from one.
type Side uint8

const (
	// SideRead is a value encoding/json reads into Go.
	SideRead Side = iota
	// SideWrite is a value encoding/json writes from Go.
	SideWrite
)

// Codecs is a type's codec on each side. WriteNeedsAddress: the writer
// encoding/json prefers for the type is on its pointer receiver alone, so
// it calls that writer only for an addressable value and writes any other
// through another method, even one of the same kind, or by its kind.
type Codecs struct {
	Read, Write       Codec
	WriteNeedsAddress bool
}

// On is c's codec on side.
func (c Codecs) On(side Side) Codec {
	if side == SideWrite {
		return c.Write
	}
	return c.Read
}

// Method names a method through which encoding/json writes or reads a
// type, with the standard signature of its interface.
type Method string

// The methods, each with its interface's signature: json/v2's MarshalerTo
// and UnmarshalerFrom, json's Marshaler and Unmarshaler, encoding's
// TextAppender, TextMarshaler and TextUnmarshaler.
const (
	MethodMarshalJSONTo     Method = "MarshalJSONTo"
	MethodMarshalJSON       Method = "MarshalJSON"
	MethodAppendText        Method = "AppendText"
	MethodMarshalText       Method = "MarshalText"
	MethodUnmarshalJSONFrom Method = "UnmarshalJSONFrom"
	MethodUnmarshalJSON     Method = "UnmarshalJSON"
	MethodUnmarshalText     Method = "UnmarshalText"
)

// jsonMethodCodec is a method and the codec it gives its side.
type jsonMethodCodec struct {
	m Method
	c Codec
}

// jsonWrites and jsonReads are each side's methods in the order the
// default Go 1.27 encoding/json tries them.
var (
	jsonWrites = []jsonMethodCodec{{MethodMarshalJSONTo, CodecJSON}, {MethodMarshalJSON, CodecJSON}, {MethodAppendText, CodecText}, {MethodMarshalText, CodecText}}
	jsonReads  = []jsonMethodCodec{{MethodUnmarshalJSONFrom, CodecJSON}, {MethodUnmarshalJSON, CodecJSON}, {MethodUnmarshalText, CodecText}}
)

// Classify answers the codecs of the type named name in the package
// at pkgPath ("" for an unnamed type) from has, which reports whether the
// type's value has method m (onValue) and whether a pointer to it has m
// (onPointer, true too when onValue). encoding/json reads into an
// addressable value, so a pointer's method reads; a value it writes may
// not be addressable, so only a value's method surely writes. json.Number
// is CodecKind on both sides: its methods write and read a JSON number,
// quoted under a ",string" option.
func Classify(pkgPath, name string, has func(m Method) (onValue, onPointer bool)) Codecs {
	if pkgPath == "encoding/json" && name == "Number" {
		return Codecs{}
	}
	read, _ := pickJSON(jsonReads, has)
	write, pointerOnly := pickJSON(jsonWrites, has)
	return Codecs{Read: read.c, Write: write.c, WriteNeedsAddress: pointerOnly}
}

// pickJSON is the method encoding/json prefers from order for an
// addressable value, and whether it needs that address.
func pickJSON(order []jsonMethodCodec, has func(m Method) (onValue, onPointer bool)) (mc jsonMethodCodec, pointerOnly bool) {
	for _, mc := range order {
		if v, p := has(mc.m); v || p {
			return mc, !v
		}
	}
	return jsonMethodCodec{c: CodecKind}, false
}

// KeyForm is the form a map key crosses the wire in, as PlanKey admits
// it.
type KeyForm uint8

const (
	// KeyRefused is a key the pair does not carry, for the reason
	// PlanKey answers.
	KeyRefused KeyForm = iota
	// KeyLiteral is a string kind's key, named by its string.
	KeyLiteral
	// KeyDecimal is an integer kind's key, named by its canonical decimal:
	// no plus sign, no leading zero, and 0 never "-0".
	KeyDecimal
	// KeyText is a key named by its value's AppendText or MarshalText.
	KeyText
)

// KeyPlan is how a map key type crosses one side: its Form, and Method, the
// text method encoding/json carries a name through there: UnmarshalText
// for a name read where the type has it, AppendText or else MarshalText for
// a KeyText name written, and "" for a name that is its string or its
// decimal as written. A check of a name read runs it through Method.
type KeyPlan struct {
	Method Method
	Form   KeyForm
}

// The reasons PlanKey refuses a key for, each read after "map key
// <type> ".
const (
	keyPointer        = "is a pointer: encoding/json reads each name as a new address; key the map by the value it points to"
	keyInterface      = "is an interface: encoding/json carries no key's dynamic type; key the map by a concrete type"
	keyFloat          = "is a float: encoding/json builds carry it differently and many names read as one key; key the map by a string or an integer"
	keyBool           = "is a bool: httpwire refuses a bool key, which encoding/json carries only through text methods; key the map by a string"
	keyHoldsInterface = "holds an interface: a name may read as a key Go cannot compare; key the map by a type without one"
	keyNoReader       = "is written through AppendText or MarshalText but has no UnmarshalText to read the name back; declare UnmarshalText"
	keyReaderDecimal  = "is written as its decimal but read through UnmarshalText, so a name may read as another key; declare MarshalText on the value or drop UnmarshalText"
	keyNoForm         = "is no string or integer and has no AppendText or MarshalText on its value, so encoding/json writes it in no form; key the map by a string or declare the text methods"
)

// PlanKey answers how a map key crosses side, from its kind, whether
// its equality reaches an interface (holdsInterface: the key is one or
// holds one in a struct field or array item, not behind a pointer), and
// has as for Classify; or KeyRefused and a reason that reads after
// "map key <type> ". It follows the default Go 1.27 build, and refuses a
// key two names may read as one Go key by more than the type's own
// reader, or that the classic build carries another way:
//   - a pointer, interface, float or bool key, by its kind whatever its
//     methods: a pointer key is a new address for each name, an
//     interface key's dynamic type is not carried, a float has many names
//     for one value, and httpwire refuses a bool key, which classic
//     encoding/json carries only through its text methods;
//   - a key holding an interface, whose value Go may not compare;
//   - a string kind's key is its string on both sides, read on SideRead
//     through UnmarshalText when the type has one;
//   - a key whose value has AppendText or MarshalText is that text, read
//     on SideRead through UnmarshalText, which that side requires;
//   - an integer kind's key with no such writer is its decimal, refused on
//     SideRead when UnmarshalText would read it instead;
//   - any other key is refused: encoding/json writes it in no form.
//
// The JSON methods never carry a key.
func PlanKey(kind reflect.Kind, holdsInterface bool, side Side, has func(m Method) (onValue, onPointer bool)) (plan KeyPlan, why string) {
	if why = refusedKeyKind(kind, holdsInterface); why != "" {
		return KeyPlan{}, why
	}
	var read Method
	if rv, rp := has(MethodUnmarshalText); (rv || rp) && side == SideRead {
		read = MethodUnmarshalText
	}
	write := textWriter(has)
	switch {
	case kind == reflect.String:
		return KeyPlan{Form: KeyLiteral, Method: read}, ""
	case write == "":
		return decimalKey(kind, read)
	case side == SideWrite:
		return KeyPlan{Form: KeyText, Method: write}, ""
	case read == "":
		return KeyPlan{}, keyNoReader
	}
	return KeyPlan{Form: KeyText, Method: read}, ""
}

// textWriter is the method encoding/json writes a key's name through, on
// its value: AppendText before MarshalText, or "" for neither.
func textWriter(has func(m Method) (onValue, onPointer bool)) Method {
	if v, _ := has(MethodAppendText); v {
		return MethodAppendText
	}
	if v, _ := has(MethodMarshalText); v {
		return MethodMarshalText
	}
	return ""
}

// decimalKey is the plan of a key with no text writer, read through read:
// an integer kind's decimal, refused when UnmarshalText would read it, and
// no form for any other kind.
func decimalKey(kind reflect.Kind, read Method) (plan KeyPlan, why string) {
	switch {
	case kind < reflect.Int || kind > reflect.Uintptr:
		return KeyPlan{}, keyNoForm
	case read != "":
		return KeyPlan{}, keyReaderDecimal
	}
	return KeyPlan{Form: KeyDecimal}, ""
}

// refusedKeyKind is why PlanKey refuses a key of kind whatever its
// methods, or "": a pointer, interface, float or bool kind, or a key
// holding an interface.
func refusedKeyKind(kind reflect.Kind, holdsInterface bool) string {
	switch kind {
	case reflect.Pointer:
		return keyPointer
	case reflect.Interface:
		return keyInterface
	case reflect.Float32, reflect.Float64:
		return keyFloat
	case reflect.Bool:
		return keyBool
	default:
		// Every other kind is planned by its methods.
	}
	if holdsInterface {
		return keyHoldsInterface
	}
	return ""
}

// Member is a member of a struct as encoding/json reads and writes it.
type Member struct {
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
	// StringOption: the field has a ",string" option; QuotedOn says on which
	// side it quotes the member.
	StringOption bool
	// Pointer: the field's type is a pointer. ViaPointer: an embedded
	// pointer promotes it, and encoding/json skips it when that is nil.
	Pointer, ViaPointer bool
	// quotable: the option applies to the member's kind, a boolean, number
	// or string under at most one pointer; codecs is its type's, through
	// that pointer.
	quotable bool
	codecs   Codecs
}

// QuotedOn reports whether encoding/json writes (SideWrite) or reads
// (SideRead) m inside a JSON string: a quotable member under a ",string"
// option, on a side no method of its type takes.
func (m Member) QuotedOn(side Side) bool {
	return m.quotable && m.codecs.On(side) == CodecKind
}

// MayOmitOnWrite reports whether encoding/json may write a value without m:
// under an omit option, or promoted by an embedded pointer that is nil. A
// nil pointer member is written as null.
func (m Member) MayOmitOnWrite() bool { return m.Omittable || m.ViaPointer }

// Members answers struct t's JSON members by name, as Select selects them,
// and nil when t is no struct.
func Members(t reflect.Type) map[string]Member {
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	members, _ := Select(t, Fields)
	out := make(map[string]Member, len(members))
	for _, m := range members {
		out[m.Name] = m
	}
	return out
}

// Select answers struct root's JSON members in field order, and the names
// it drops as ambiguous, as the default Go 1.27 encoding/json selects them.
// It reads the structs one depth at a time, each once: a field of root is
// at depth 0, and the fields of a struct an unnamed field flattens one
// deeper. An embedded struct with no json name flattens, and so does a
// struct field whose tag has no json name and the embed option; an
// unexported field is skipped unless it embeds a struct. The shallowest field of a name is the
// member, a tagged one over untagged ones at its depth; two at that depth,
// both tagged or both not, drop the name. A struct reached twice at one
// depth gives each of its fields twice there, as two candidates. fields
// lists a struct's fields.
func Select[S comparable](root S, fields func(S) []Field[S]) (members []Member, ambiguous []string) {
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

// jsonStruct is a struct Select reads: its handle, its path from the
// root, and whether an embedded pointer is on that path.
type jsonStruct[S comparable] struct {
	t    S
	path []int
	via  bool
}

// selection is Select's state: the candidates found so far, and the
// structs to read at the next depth, each once, with how often that depth
// reaches it.
type selection[S comparable] struct {
	count map[S]int
	found []Member
	next  []jsonStruct[S]
}

// read adds struct e's fields fs, reached n times at its depth: each field
// a candidate, twice when n > 1, and each struct a field flattens to the
// next depth.
func (s *selection[S]) read(e jsonStruct[S], fs []Field[S], n int) {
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
func (f Field[S]) selectable() bool {
	var none S
	return f.Exported || f.Embedded && f.Struct != none
}

// flattens reports whether f, with no json name and the tag options opts,
// gives its struct's fields: an embedded struct, or a struct field under
// the embed option.
func (f Field[S]) flattens(opts string) bool {
	var none S
	return f.Struct != none && (f.Embedded || hasOption(opts, "embed"))
}

// memberOf is field f as a member under the json tag name and options.
func memberOf[S comparable](f Field[S], name, opts string) Member {
	kind := f.Kind
	if kind == reflect.Pointer {
		kind = f.Elem
	}
	m := Member{
		Name: cmp.Or(name, f.Name), Tagged: name != "", BadName: name != "" && !validJSONName(name),
		StringOption: hasOption(opts, "string"), Pointer: f.Kind == reflect.Pointer, codecs: f.Codecs,
		Omittable: hasOption(opts, "omitzero") || hasOption(opts, "omitempty") && f.Kind != reflect.Struct && (f.Kind != reflect.Array || f.Len == 0),
	}
	m.quotable = m.StringOption && quotableKind(kind)
	return m
}

// dominantMembers keeps each name's one dominant field of found, in field
// order, and lists the names that have none.
func dominantMembers(found []Member) (members []Member, ambiguous []string) {
	byName := map[string][]Member{}
	for _, m := range found {
		byName[m.Name] = append(byName[m.Name], m)
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		cs := byName[name]
		depth := len(slices.MinFunc(cs, func(a, b Member) int { return cmp.Compare(len(a.Path), len(b.Path)) }).Path)
		cs = slices.DeleteFunc(cs, func(m Member) bool { return len(m.Path) > depth })
		tagged := slices.DeleteFunc(slices.Clone(cs), func(m Member) bool { return !m.Tagged })
		switch {
		case len(tagged) == 1:
			members = append(members, tagged[0])
		case len(cs) == 1:
			members = append(members, cs[0])
		default:
			ambiguous = append(ambiguous, name)
		}
	}
	slices.SortFunc(members, func(a, b Member) int { return slices.Compare(a.Path, b.Path) })
	return members, ambiguous
}

// Fields lists struct t's own fields in declaration order, as Select reads
// them; t is a struct type.
func Fields(t reflect.Type) []Field[reflect.Type] {
	out := make([]Field[reflect.Type], 0, t.NumField())
	for f := range t.Fields() {
		jf := Field[reflect.Type]{Name: f.Name, Tag: f.Tag, Exported: f.IsExported(), Embedded: f.Anonymous, Kind: f.Type.Kind()}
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
		jf.Codecs = CodecsOf(target)
		out = append(out, jf)
	}
	return out
}

// jsonMethodTypes is each Method's interface.
var jsonMethodTypes = map[Method]reflect.Type{
	MethodMarshalJSONTo:     reflect.TypeFor[jsonv2.MarshalerTo](),
	MethodMarshalJSON:       reflect.TypeFor[json.Marshaler](),
	MethodAppendText:        reflect.TypeFor[encoding.TextAppender](),
	MethodMarshalText:       reflect.TypeFor[encoding.TextMarshaler](),
	MethodUnmarshalJSONFrom: reflect.TypeFor[jsonv2.UnmarshalerFrom](),
	MethodUnmarshalJSON:     reflect.TypeFor[json.Unmarshaler](),
	MethodUnmarshalText:     reflect.TypeFor[encoding.TextUnmarshaler](),
}

// classified holds CodecsOf's answer for each type it has classified.
var classified sync.Map

// CodecsOf is how encoding/json writes and reads t: Classify's answer from
// t's methods, kept for the process.
func CodecsOf(t reflect.Type) Codecs {
	if v, ok := classified.Load(t); ok {
		if c, ok := v.(Codecs); ok {
			return c
		}
	}
	c := Classify(t.PkgPath(), t.Name(), methodsOf(t))
	classified.Store(t, c)
	return c
}

// PlanKeyOf is PlanKey's answer for a map key of type t on side.
func PlanKeyOf(t reflect.Type, side Side) (plan KeyPlan, why string) {
	return PlanKey(t.Kind(), holdsInterface(t), side, methodsOf(t))
}

// holdsInterface reports whether t's equality reaches an interface: t is
// one, or holds one in a struct field or an array item, not behind a
// pointer, whose equality is its address.
func holdsInterface(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Interface:
		return true
	case reflect.Array:
		return holdsInterface(t.Elem())
	case reflect.Struct:
		for f := range t.Fields() {
			if holdsInterface(f.Type) {
				return true
			}
		}
	default:
		// Any other kind compares as itself.
	}
	return false
}

// PreferredMethod is the first method of side's precedence that t or a
// pointer to it has: the one Classify picks for an addressable t, but for
// json.Number's exception, which carries the number by its kind; "" when t
// has none.
func PreferredMethod(t reflect.Type, side Side) Method {
	order := jsonWrites
	if side == SideRead {
		order = jsonReads
	}
	mc, _ := pickJSON(order, methodsOf(t))
	return mc.m
}

// methodsOf reports whether t's value, and a pointer to it, has a method.
func methodsOf(t reflect.Type) func(m Method) (onValue, onPointer bool) {
	return func(m Method) (onValue, onPointer bool) {
		i := jsonMethodTypes[m]
		onValue = t.Implements(i)
		return onValue, onValue || reflect.PointerTo(t).Implements(i)
	}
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

// hasOption reports whether a struct tag's options opts name want.
func hasOption(opts, want string) bool {
	for o := range strings.SplitSeq(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}
