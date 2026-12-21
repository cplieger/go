package wiregen

import (
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// These derive every null and absence rule from what encoding/json writes and
// reads for a field, or from a union case's Required, which overrides both;
// the TS types, decoders, arbitraries and OpenAPI schemas all read them.

// optional reports whether an answer may leave the key out: encoding/json
// can, as jsonshape's MayOmitOnWrite reads the member (an omit option, or a
// nil embedded pointer promoting it), unless the union case's Required
// makes it present (CaseRequired). The TS member is `key?:`;
// emitOptionalField decides how its decoder reads it.
func (f *fieldInfo) optional() bool { return !f.CaseRequired && f.member().MayOmitOnWrite() }

// optionalIn reports whether a request may leave the key out, as
// httpwire.RequestMemberOptional reads the member: an omit option, or a
// pointer encoding/json leaves nil. Promotion through an embedded pointer
// adds no optionality, as the binder reads it.
func (f *fieldInfo) optionalIn() bool {
	return !f.CaseRequired && httpwire.RequestMemberOptional(f.member())
}

// mayOmit reports whether the form in names may leave f's key out: a
// request's rule (optionalIn) when in is set, else an answer's (optional).
func (f *fieldInfo) mayOmit(in *inputs) bool {
	if in != nil {
		return f.optionalIn()
	}
	return f.optional()
}

// mayBeNull reports whether f may be null in the form in names, as a member
// or, with elem, as a collection element: in a request by nullIn or nullElem
// unless f refuses null, in an answer when f is nullable and, as a member,
// required.
func (f *fieldInfo) mayBeNull(in *inputs, elem bool) bool {
	switch {
	case in != nil && elem:
		return f.nullElem() && !f.refusesNull()
	case in != nil:
		return f.nullIn() && !f.refusesNull()
	case elem:
		return f.nullable()
	}
	return f.nullable() && !f.optional()
}

// leastItems is the least number of items f's Count allows, 0 with none.
func (f *fieldInfo) leastItems() int {
	if f.Bounds == nil || !f.Bounds.hasCount {
		return 0
	}
	return f.Bounds.minItems
}

// member is f's presence as jsonshape reads a JSON member.
func (f *fieldInfo) member() jsonshape.Member {
	return jsonshape.Member{Omittable: f.Omittable, Pointer: f.Ptrs > 0, ViaPointer: f.ViaEmbedPtr}
}

// nullOut reports whether encoding/json can write null for the key: a nil
// pointer or collection no omit option drops, anything nil under a non-nil
// outer pointer, which the option does not look through, or raw bytes that
// hold null.
func (f *fieldInfo) nullOut() bool {
	switch {
	case f.CaseRequired:
		return false
	case f.RawNull:
		return true
	case f.Kind == kindRaw:
		return false
	case f.Null:
		return f.Ptrs > 0 || !f.Omittable
	case f.Ptrs > 1:
		return true
	case f.Ptrs == 1:
		return !f.Omittable || f.nilValue()
	}
	return f.nilValue() && !f.Omittable
}

// nullIn reports whether a request member may be null: an httpwire.Null,
// or a value encoding/json decodes to a nil collection. httpwire's binder
// refuses null on any other pointer member, which is omit-only.
func (f *fieldInfo) nullIn() bool {
	return !f.CaseRequired && f.Kind != kindRaw && (f.Null || f.Ptrs == 0 && f.nilValue())
}

// nullElem reports whether a collection element may be null, which
// encoding/json decodes to a nil pointer or collection.
func (f *fieldInfo) nullElem() bool {
	return f.Kind != kindRaw && (f.Ptrs > 0 || f.Null || f.nilValue())
}

// rawNull reports whether raw JSON f may hold null in the form in names, as
// a member or, with elem, a collection element: everywhere but a request's
// pointer member, whose null httpwire's binder refuses, as encoding/json
// reads it as absent.
func (f *fieldInfo) rawNull(in *inputs, elem bool) bool { return in == nil || elem || f.Ptrs == 0 }

// nilValue reports whether the value under the pointers can be nil.
func (f *fieldInfo) nilValue() bool {
	return f.Kind == kindSlice || f.Kind == kindMap || f.Kind == kindBytes
}

// nullable reports whether f has a pointer level or an httpwire.Null that
// can hold null. A required one keeps null and an optional one reads it as
// absent; a nil collection with no pointer is not nullable and reads as empty.
func (f *fieldInfo) nullable() bool {
	return (f.Ptrs > 0 || f.Null) && f.Kind != kindRaw && !f.CaseRequired
}

// memberTS is f's TS type as a required member or a collection element.
func (f *fieldInfo) memberTS() string {
	if f.nullable() && !f.optional() {
		return f.TSType + " | null"
	}
	return f.TSType
}

// refusesNull reports whether f's decoder refuses null: f is CaseRequired
// and not a json.RawMessage, which keeps null as data, or
// its Count bound refuses null, which would decode to an empty collection
// below the bound, while a pointer level instead takes it as nil.
func (f *fieldInfo) refusesNull() bool {
	return (f.CaseRequired && f.Kind != kindRaw) || (f.Ptrs == 0 && f.Bounds.refusesNull())
}
