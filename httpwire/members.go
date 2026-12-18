package httpwire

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
	// Codecs is how encoding/json writes and reads the field's type,
	// through one pointer: ClassifyJSON's answer for it.
	Codecs JSONCodecs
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

// Side is the way a JSON value travels: SideRead, a request the binder
// decodes, or SideWrite, an answer encoding/json writes.
type Side uint8

const (
	// SideRead is a request the binder decodes.
	SideRead Side = iota
	// SideWrite is an answer encoding/json writes.
	SideWrite
)

// JSONCodecs is a type's codec on each side. WriteNeedsAddress: the method
// that writes it is on its pointer receiver alone, which encoding/json
// calls only for an addressable value, writing any other value by the
// next form it has, so a value held where it is not addressable (a map
// value, or a member or array item reached by value) is written two ways.
type JSONCodecs struct {
	Read, Write       Codec
	WriteNeedsAddress bool
}

// On is c's codec on side.
func (c JSONCodecs) On(side Side) Codec {
	if side == SideWrite {
		return c.Write
	}
	return c.Read
}

// JSONMethod names a method through which encoding/json writes or reads a
// type, with the standard signature of its interface.
type JSONMethod string

// The methods, each with its interface's signature: json/v2's MarshalerTo
// and UnmarshalerFrom, json's Marshaler and Unmarshaler, encoding's
// TextAppender, TextMarshaler and TextUnmarshaler.
const (
	MethodMarshalJSONTo     JSONMethod = "MarshalJSONTo"
	MethodMarshalJSON       JSONMethod = "MarshalJSON"
	MethodAppendText        JSONMethod = "AppendText"
	MethodMarshalText       JSONMethod = "MarshalText"
	MethodUnmarshalJSONFrom JSONMethod = "UnmarshalJSONFrom"
	MethodUnmarshalJSON     JSONMethod = "UnmarshalJSON"
	MethodUnmarshalText     JSONMethod = "UnmarshalText"
)

// jsonMethodCodec is a method and the codec it gives its side.
type jsonMethodCodec struct {
	m JSONMethod
	c Codec
}

// jsonWrites and jsonReads are each side's methods in the order the
// default Go 1.27 encoding/json tries them.
var (
	jsonWrites = []jsonMethodCodec{{MethodMarshalJSONTo, CodecJSON}, {MethodMarshalJSON, CodecJSON}, {MethodAppendText, CodecText}, {MethodMarshalText, CodecText}}
	jsonReads  = []jsonMethodCodec{{MethodUnmarshalJSONFrom, CodecJSON}, {MethodUnmarshalJSON, CodecJSON}, {MethodUnmarshalText, CodecText}}
)

// ClassifyJSON answers the codecs of the type named name in the package
// at pkgPath ("" for an unnamed type) from has, which reports whether the
// type's value has method m (onValue) and whether a pointer to it has m
// (onPointer, true too when onValue). encoding/json reads into an
// addressable value, so a pointer's method reads; a value it writes may
// not be addressable, so only a value's method surely writes. json.Number
// is CodecKind on both sides: its methods write and read a JSON number,
// quoted under a ",string" option.
func ClassifyJSON(pkgPath, name string, has func(m JSONMethod) (onValue, onPointer bool)) JSONCodecs {
	if pkgPath == "encoding/json" && name == "Number" {
		return JSONCodecs{}
	}
	pick := func(order []jsonMethodCodec, valueOnly bool) Codec {
		for _, mc := range order {
			if v, p := has(mc.m); v || p && !valueOnly {
				return mc.c
			}
		}
		return CodecKind
	}
	write := pick(jsonWrites, false)
	return JSONCodecs{Read: pick(jsonReads, false), Write: write, WriteNeedsAddress: write != pick(jsonWrites, true)}
}

// KeyForm is the form a map key crosses the wire in, as PlanJSONKey admits
// it.
type KeyForm uint8

const (
	// KeyRefused is a key the pair does not carry, for the reason
	// PlanJSONKey answers.
	KeyRefused KeyForm = iota
	// KeyLiteral is a string kind's key, named by its string.
	KeyLiteral
	// KeyDecimal is an integer kind's key, named by its canonical decimal:
	// no plus sign, no leading zero, and 0 never "-0".
	KeyDecimal
	// KeyText is a key named by its value's AppendText or MarshalText.
	KeyText
)

// KeyPlan is how a map key type crosses one side: its Form, and Reads,
// whether a check of a name runs it through the type's UnmarshalText, the
// reader encoding/json reads the key with: on SideRead alone, since a name
// written is held to its form and its type's Bytes and Values.
type KeyPlan struct {
	Form  KeyForm
	Reads bool
}

// The reasons PlanJSONKey refuses a key for, each read after "map key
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

// PlanJSONKey answers how a map key crosses side, from its kind, whether
// its equality reaches an interface (holdsInterface: the key is one or
// holds one in a struct field or array item, not behind a pointer), and
// has as for ClassifyJSON; or KeyRefused and a reason that reads after
// "map key <type> ". It follows the default Go 1.27 build, and refuses a
// key two names may read as one Go key by more than the type's own
// reader, or that the classic build carries another way:
//   - a pointer, interface, float or bool key, by its kind whatever its
//     methods: a pointer key is a new address for each name, an
//     interface key's dynamic type is not carried, a float has many names
//     for one value, and no build carries a bool key;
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
func PlanJSONKey(kind reflect.Kind, holdsInterface bool, side Side, has func(m JSONMethod) (onValue, onPointer bool)) (plan KeyPlan, why string) {
	if why = refusedKeyKind(kind, holdsInterface); why != "" {
		return KeyPlan{}, why
	}
	rv, rp := has(MethodUnmarshalText)
	reader := rv || rp
	reads := reader && side == SideRead
	appends, _ := has(MethodAppendText)
	marshals, _ := has(MethodMarshalText)
	switch {
	case kind == reflect.String:
		return KeyPlan{Form: KeyLiteral, Reads: reads}, ""
	case (appends || marshals) && !reader && side == SideRead:
		return KeyPlan{}, keyNoReader
	case appends || marshals:
		return KeyPlan{Form: KeyText, Reads: reads}, ""
	case kind < reflect.Int || kind > reflect.Uintptr:
		return KeyPlan{}, keyNoForm
	case reads:
		return KeyPlan{}, keyReaderDecimal
	}
	return KeyPlan{Form: KeyDecimal}, ""
}

// refusedKeyKind is why PlanJSONKey refuses a key of kind whatever its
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
	// StringOption: the field has a ",string" option. Quotable: the option
	// applies to its kind, a boolean, number or string under at most one
	// pointer. Codecs is its type's, through that pointer; QuotedOn says on
	// which side the option quotes it.
	StringOption, Quotable bool
	Codecs                 JSONCodecs
	// Pointer: the field's type is a pointer. ViaPointer: an embedded
	// pointer promotes it, and encoding/json skips it when that is nil.
	Pointer, ViaPointer bool
}

// QuotedOn reports whether encoding/json writes (SideWrite) or reads
// (SideRead) m inside a JSON string: a quotable member under a ",string"
// option, on a side no method of its type takes.
func (m JSONMember) QuotedOn(side Side) bool {
	return m.Quotable && m.Codecs.On(side) == CodecKind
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
// unexported field is
// skipped unless it embeds a struct. The shallowest field of a name is the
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
		StringOption: hasOption(opts, "string"), Pointer: f.Kind == reflect.Pointer, Codecs: f.Codecs,
		Omittable: hasOption(opts, "omitzero") || hasOption(opts, "omitempty") && f.Kind != reflect.Struct && (f.Kind != reflect.Array || f.Len == 0),
	}
	m.Quotable = m.StringOption && quotableKind(kind)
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
		jf.Codecs = codecsOf(target)
		out = append(out, jf)
	}
	return out
}

// jsonMethodTypes is each JSONMethod's interface.
var jsonMethodTypes = map[JSONMethod]reflect.Type{
	MethodMarshalJSONTo:     reflect.TypeFor[jsonv2.MarshalerTo](),
	MethodMarshalJSON:       reflect.TypeFor[json.Marshaler](),
	MethodAppendText:        reflect.TypeFor[encoding.TextAppender](),
	MethodMarshalText:       reflect.TypeFor[encoding.TextMarshaler](),
	MethodUnmarshalJSONFrom: reflect.TypeFor[jsonv2.UnmarshalerFrom](),
	MethodUnmarshalJSON:     reflect.TypeFor[json.Unmarshaler](),
	MethodUnmarshalText:     reflect.TypeFor[encoding.TextUnmarshaler](),
}

// codecs holds codecsOf's answer for each type it has classified.
var codecs sync.Map

// codecsOf is how encoding/json writes and reads t.
func codecsOf(t reflect.Type) JSONCodecs {
	if v, ok := codecs.Load(t); ok {
		if c, ok := v.(JSONCodecs); ok {
			return c
		}
	}
	c := ClassifyJSON(t.PkgPath(), t.Name(), methodsOf(t))
	codecs.Store(t, c)
	return c
}

// keyPlanOf is PlanJSONKey's answer for a map key of type t on side.
func keyPlanOf(t reflect.Type, side Side) (plan KeyPlan, why string) {
	return PlanJSONKey(t.Kind(), holdsInterface(t), side, methodsOf(t))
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

// selectedMethod is the first of jsonWrites or jsonReads, on side, that t
// or a pointer to it has, the method ClassifyJSON picks for an addressable
// t, whose json.Number exception carries the number by its kind; "" when t
// has none.
func selectedMethod(t reflect.Type, side Side) JSONMethod {
	order := jsonWrites
	if side == SideRead {
		order = jsonReads
	}
	has := methodsOf(t)
	for _, mc := range order {
		if v, p := has(mc.m); v || p {
			return mc.m
		}
	}
	return ""
}

// valueWriter is the first of jsonWrites a value of t has, the writer
// encoding/json calls for a t it cannot address; "" when it has none.
func valueWriter(t reflect.Type) JSONMethod {
	has := methodsOf(t)
	for _, mc := range jsonWrites {
		if v, _ := has(mc.m); v {
			return mc.m
		}
	}
	return ""
}

// codecOwner is the type that declares t's selectedMethod on side, and
// whether every embedding down to it is a value; nil when t has none.
func codecOwner(t reflect.Type, side Side) (owner reflect.Type, value bool) {
	if m := selectedMethod(t, side); m != "" {
		return declarer(t, string(m))
	}
	return nil, false
}

// methodsOf reports whether t's value, and a pointer to it, has a method.
func methodsOf(t reflect.Type) func(m JSONMethod) (onValue, onPointer bool) {
	return func(m JSONMethod) (onValue, onPointer bool) {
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
