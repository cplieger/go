package jsonx

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// plan is how the counting pass treats a container decoded into one type:
// which names repeat, canon mapping two names to one string (nil: exactly
// equal), and where each member or element decodes. A struct folds, since
// json.Unmarshal matches its fields case-insensitively; a map or an interface
// keeps each distinct name, a numeric map key compared by value; anything the
// walk cannot resolve folds, which refuses every case pair and can still miss
// two spellings a TextUnmarshaler key stores as one key.
type plan struct {
	canon func(string) string
	// exact and folded map a struct's member names, as written and folded,
	// to field types; a nil value is a name with no single field.
	exact, folded map[string]reflect.Type
	// dropped holds the exact names json.Unmarshal fills no field for, two
	// fields at one depth with no single tagged one among them. They stay in
	// exact to hide deeper fields and are left out of folded.
	dropped map[string]bool
	// elem is the destination of every member or element of a non-struct.
	elem reflect.Type
	// dots is the most dots one of a struct's exact names holds.
	dots int
	// arrayLen is how many elements a Go array destination fills; json.Unmarshal
	// skips the rest unread.
	arrayLen int
	array    bool
	// vague marks a struct with a field whose json tag plainTag refuses; such
	// a tag can change the field a name fills in ways the plan does not follow.
	vague bool
}

// unresolved is the plan of a destination the walk cannot see into.
var unresolved = &plan{canon: foldKey}

var plans struct {
	m map[reflect.Type]*plan
	sync.RWMutex
}

// planFor returns the cached plan for decoding a container into t.
func planFor(t reflect.Type) *plan {
	if t == nil {
		return unresolved
	}
	plans.RLock()
	p, ok := plans.m[t]
	plans.RUnlock()
	if ok {
		return p
	}
	p = buildPlan(t)
	plans.Lock()
	if plans.m == nil {
		plans.m = make(map[reflect.Type]*plan)
	}
	plans.m[t] = p
	plans.Unlock()
	return p
}

func buildPlan(t reflect.Type) *plan {
	// seen stops a pointer type that points at itself, which no value
	// decodes into.
	seen := map[reflect.Type]bool{}
	for t.Kind() == reflect.Pointer && !decodesItself(t) {
		if seen[t] {
			return unresolved
		}
		seen[t] = true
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
	case reflect.Array:
		return &plan{elem: t.Elem(), canon: foldKey, array: true, arrayLen: t.Len()}
	case reflect.Slice:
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
		// A key is parsed at its type's width, so two spellings of one
		// float32 are one key; NaN is never equal to a key, so each NaN
		// spelling stays its own name.
		bits := k.Bits()
		return func(key string) string {
			if f, err := strconv.ParseFloat(key, bits); err == nil && f == f {
				return strconv.FormatFloat(f+0, 'g', -1, bits) // +0 makes -0 the key 0 is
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
	return implementsAny(t, []reflect.Type{unmarshalerType, unmarshalerFromType, textUnmarshalerType})
}

// structPlan maps a struct's field names, promoted ones included, to their
// types. Names are taken one embedding depth at a time: a name a shallower
// field takes hides every deeper one, as json.Unmarshal's dominance rule
// does, and a name two fields at one depth can take resolves to no field,
// as does one a field of an embedded type the walk cannot see into takes.
func structPlan(t reflect.Type) *plan {
	p := &plan{canon: foldKey, exact: map[string]reflect.Type{}, folded: map[string]reflect.Type{}}
	level := []embed{{t: t}}
	visited := map[reflect.Type]bool{t: true}
	for len(level) > 0 {
		names := map[string]fieldName{}
		var next []embed
		for _, e := range level {
			p.vague = p.vague || unfollowedTags(e.t)
			next = e.addFields(names, next, visited)
		}
		for name, fn := range names {
			if _, hidden := p.exact[name]; !hidden {
				p.take(name, fn)
			}
		}
		level = next
	}
	for name, ft := range p.exact {
		p.dots = max(p.dots, strings.Count(name, "."))
		if !p.dropped[name] {
			addName(p.folded, foldKey(name), ft)
		}
	}
	return p
}

// unfollowedTags reports a struct t with a field json.Unmarshal reads whose
// json tag is not plain.
func unfollowedTags(t reflect.Type) bool {
	for sf := range t.Fields() {
		if readField(&sf) && !plainTag(sf.Tag.Get("json")) {
			return true
		}
	}
	return false
}

// readField reports a field json.Unmarshal reads: one not tagged "-" that is
// exported or embeds a struct. Of an unexported embedded struct a tag names,
// it reads none whose type has a method a decoder or encoder would call, or
// IsZero under omitzero, since Go cannot call it there. Go takes an option by
// its leading identifier, so "omitzero!x" is omitzero.
func readField(sf *reflect.StructField) bool {
	tag := sf.Tag.Get("json")
	switch {
	case tag == "-" || !sf.IsExported() && !embedsStruct(sf):
		return false
	case sf.IsExported():
		return true
	}
	if _, named := tagName(tag); !named {
		return true
	}
	t := pointee(sf.Type)
	_, opts, _ := strings.Cut(tag, ",")
	omitzero := slices.ContainsFunc(strings.Split(opts, ","), func(opt string) bool {
		return opt[:len(opt)-len(strings.TrimLeftFunc(opt, isLetterOrDigit))] == "omitzero"
	})
	return !implementsAny(t, codecTypes) && (!omitzero || !implementsAny(t, []reflect.Type{isZeroerType}))
}

// codecTypes are the methods encoding/json calls on a value instead of
// walking its fields.
var codecTypes = []reflect.Type{
	reflect.TypeFor[json.Marshaler](), reflect.TypeFor[jsonv2.MarshalerTo](), reflect.TypeFor[encoding.TextAppender](),
	reflect.TypeFor[encoding.TextMarshaler](), unmarshalerType, unmarshalerFromType, textUnmarshalerType,
}

var isZeroerType = reflect.TypeFor[interface{ IsZero() bool }]()

// implementsAny reports whether t or *t implements one of ifaces.
func implementsAny(t reflect.Type, ifaces []reflect.Type) bool {
	for _, i := range ifaces {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
}

// plainOptions are the options a plain tag can hold, each at most once.
var plainOptions = []string{"omitempty", "omitzero", "string"}

// plainTag reports a plain json tag: "-", "-,", or a valid UTF-8 name,
// possibly empty, with no , \ ' " or backtick, then at most one each of
// ,omitempty ,omitzero and ,string. Any other tag is not plain, so a
// spelling the grammar does not know costs a path and never names a key.
func plainTag(tag string) bool {
	if tag == "-" || tag == "-," {
		return true
	}
	name, opts, hasOpts := strings.Cut(tag, ",")
	if !utf8.ValidString(name) || strings.ContainsAny(name, "\\'\"`") {
		return false
	}
	if !hasOpts {
		return true
	}
	var seen uint
	for opt := range strings.SplitSeq(opts, ",") {
		i := slices.Index(plainOptions, opt)
		if i < 0 || seen&(1<<i) != 0 {
			return false
		}
		seen |= 1 << i
	}
	return true
}

// embedsStruct reports a field embedding a struct or a pointer to one, which
// json.Unmarshal fills even when its type is unexported.
func embedsStruct(sf *reflect.StructField) bool {
	ft := sf.Type
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	return sf.Anonymous && ft.Kind() == reflect.Struct
}

// fieldName is every field one embedding depth gives a name: the type of the
// first and of the last tagged one, how many there are and how many of them a
// tag names.
type fieldName struct {
	t, taggedT     reflect.Type
	fields, tagged int
}

// take records the fields one depth gives name. Of two or more, json.Unmarshal
// fills the one tagged field, or none when the tags do not single one out.
func (p *plan) take(name string, fn fieldName) {
	switch {
	case fn.fields == 1:
		p.exact[name] = fn.t
		return
	case fn.tagged == 1:
		p.exact[name] = fn.taggedT
		return
	}
	p.exact[name] = nil
	if p.dropped == nil {
		p.dropped = map[string]bool{}
	}
	p.dropped[name] = true
}

// embed is one struct whose fields a struct plan takes at one depth. An
// opaque one json.Unmarshal cannot fill, or one below it: its names resolve
// to no field. A repeat is a type already walked, so only its own names are
// taken, as no field, and nothing below it is walked again.
type embed struct {
	t              reflect.Type
	opaque, repeat bool
}

// addFields adds e's field names at this depth to names and returns next
// with the structs e embeds appended.
func (e embed) addFields(names map[string]fieldName, next []embed, visited map[reflect.Type]bool) []embed {
	for sf := range e.t.Fields() {
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, named := tagName(tag)
		if !named {
			name = sf.Name
		}
		ft := sf.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		// json.Unmarshal fills an embedded struct of an unexported type,
		// under its tag name or through its promoted fields.
		embeds := embedsStruct(&sf)
		if embeds && !named {
			// json.Unmarshal cannot fill an unexported embedded pointer.
			unfillable := !sf.IsExported() && sf.Type.Kind() == reflect.Pointer
			next = e.descend(ft, unfillable, next, visited)
			continue
		}
		if readField(&sf) {
			e.addField(names, name, named, sf.Type)
		}
	}
	return next
}

// addField adds one field to names under name, tagged when its tag gave it.
func (e embed) addField(names map[string]fieldName, name string, tagged bool, ft reflect.Type) {
	if e.opaque {
		ft = nil
	}
	f := fieldName{t: ft}
	if tagged {
		f.tagged = 1
	}
	addField(names, name, f)
}

func addField(names map[string]fieldName, name string, f fieldName) {
	have := names[name]
	if have.fields == 0 {
		have.t = f.t
	}
	have.fields++
	if f.tagged > 0 {
		have.taggedT = f.t
	}
	have.tagged += f.tagged
	names[name] = have
}

// descend appends the struct ft that a field of e embeds, untagged, to next.
func (e embed) descend(ft reflect.Type, unfillable bool, next []embed, visited map[reflect.Type]bool) []embed {
	switch {
	case e.repeat:
		return next
	case visited[ft]:
		return append(next, embed{t: ft, opaque: true, repeat: true})
	}
	visited[ft] = true
	opaque := e.opaque || unfillable || decodesItself(ft)
	return append(next, embed{t: ft, opaque: opaque})
}

func addName(m map[string]reflect.Type, name string, t reflect.Type) {
	if _, taken := m[name]; taken {
		m[name] = nil
		return
	}
	m[name] = t
}

// tagName returns the JSON name a json tag gives its field, and false when
// it gives none, by the rule of the linked encoding/json (v2's
// parseFieldOptions, which json.Unmarshal uses): the tag up to a comma, else
// up to a backslash or quote when the tag opens with an identifier, which it
// then names; invalid UTF-8 becomes U+FFFD.
func tagName(tag string) (string, bool) {
	n := strings.IndexAny(tag, ",\\'\"`")
	switch {
	case n < 0:
		n = len(tag)
	case tag[n] != ',':
		if r, _ := utf8.DecodeRuneInString(tag); r != '_' && !unicode.IsLetter(r) {
			return "", false
		}
		n = len(tag) - len(strings.TrimLeftFunc(tag, isLetterOrDigit))
	}
	if n == 0 {
		return "", false
	}
	return string([]rune(tag[:n])), true
}

func isLetterOrDigit(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// member returns the destination type of the member named key, seen being
// key as this plan compares it. json.Unmarshal tries a struct field's exact
// name before a case-insensitive one.
func (p *plan) member(key, seen string) reflect.Type {
	if p.exact == nil {
		return p.elem
	}
	if t, ok := p.exact[key]; ok {
		return t
	}
	return p.folded[seen]
}

// unknown reports that a struct plan fills no field for the member named
// key, seen being key as this plan compares it.
func (p *plan) unknown(key, seen string) bool {
	if p.exact == nil {
		return false
	}
	if _, ok := p.exact[key]; ok && !p.dropped[key] {
		return false
	}
	_, ok := p.folded[seen]
	return !ok
}
