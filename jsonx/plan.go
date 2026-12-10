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
	// elem is the destination of every member or element of a non-struct.
	elem reflect.Type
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
	for _, i := range []reflect.Type{unmarshalerType, unmarshalerFromType, textUnmarshalerType} {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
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
		names := map[string]reflect.Type{}
		var next []embed
		for _, e := range level {
			next = e.addFields(names, next, visited)
		}
		for name, ft := range names {
			if _, hidden := p.exact[name]; !hidden {
				p.exact[name] = ft
			}
		}
		level = next
	}
	for name, ft := range p.exact {
		addName(p.folded, foldKey(name), ft)
	}
	return p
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
func (e embed) addFields(names map[string]reflect.Type, next []embed, visited map[reflect.Type]bool) []embed {
	for sf := range e.t.Fields() {
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		ft := sf.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		// json.Unmarshal fills an embedded struct of an unexported type,
		// under its tag name or through its promoted fields.
		embedsStruct := sf.Anonymous && ft.Kind() == reflect.Struct
		if embedsStruct && name == "" {
			// json.Unmarshal cannot fill an unexported embedded pointer.
			unfillable := !sf.IsExported() && sf.Type.Kind() == reflect.Pointer
			next = e.descend(ft, unfillable, next, visited)
			continue
		}
		if sf.IsExported() || embedsStruct {
			e.addField(names, name, sf.Name, sf.Type)
		}
	}
	return next
}

// addField adds one field's name to names: its tag name, else its Go name.
func (e embed) addField(names map[string]reflect.Type, tagName, goName string, ft reflect.Type) {
	if e.opaque {
		ft = nil
	}
	switch {
	case tagName == "":
		addName(names, goName, ft)
	case plainTagName(tagName):
		addName(names, tagName, ft)
	default:
		// Which name an encoding/json version gives this field is its own,
		// so neither resolves.
		addName(names, tagName, nil)
		addName(names, goName, nil)
	}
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
	if p.exact == nil {
		return p.elem
	}
	if t, ok := p.exact[key]; ok {
		return t
	}
	return p.folded[seen]
}
