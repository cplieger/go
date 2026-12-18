package httpwire

import (
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync"
)

// setMarked is a list type whose order and repeats carry no meaning: the
// binder sorts its members by their wire text and drops repeats before
// Count and the handler, so a cursor or fingerprint binds the set, and an
// answer writes it the same way, so it holds the uniqueItems its document
// publishes. An event's data is its publisher's to write sorted without
// repeats, since httpwire writes no event.
type setMarked interface{ Set() bool }

// isSet reports whether t is a slice type declaring Set true.
func isSet(t reflect.Type) bool {
	s, ok := methodOf[setMarked](t)
	return ok && t.Kind() == reflect.Slice && s.Set()
}

// setProblem says why slice t's Set cannot make it a set: answering
// false, or over members with no wire text of their own. Its form, a list,
// makes t a slice (boundProblems).
func setProblem(t reflect.Type) string {
	s, ok := methodOf[setMarked](t)
	switch {
	case !ok:
		return ""
	case !s.Set():
		return fmt.Sprintf("type %s has Set answering false; an ordered list declares no Set", t)
	case !isSetMember(t.Elem()):
		return fmt.Sprintf("type %s has Set over %s; a set's members are strings, integers or bools, sorted by their wire text", t, t.Elem())
	}
	return ""
}

// isSetMember reports whether a value of t is written as its own text: a
// string, integer or bool kind that neither side carries through a method
// of its own, whose text could then spell one value several ways, as
// wiregen's rule holds it. A uint8 is left out, since encoding/json writes
// a slice of them as base64.
func isSetMember(t reflect.Type) bool {
	if c := codecsOf(t); c.Read != CodecKind || c.Write != CodecKind {
		return false
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	default:
		return false
	}
}

// memberText is a set member's wire text: a query value as sent, a JSON
// string's text, an integer in decimal or a bool.
func memberText(v reflect.Value) string {
	switch v.Kind() {
	case reflect.String:
		return v.String()
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	case reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	default:
		return strconv.FormatInt(v.Int(), 10)
	}
}

// sortedTexts is texts sorted with repeats dropped, a set's canonical
// query values.
func sortedTexts(texts []string) []string {
	s := slices.Clone(texts)
	slices.Sort(s)
	return slices.Compact(s)
}

// jsonMemberText is the wire text of raw, one JSON value decoding into a
// set member of type t; raw itself when it does not decode, which the walk
// refuses on its own.
func jsonMemberText(t reflect.Type, raw []byte) string {
	v := reflect.New(t)
	if json.Unmarshal(raw, v.Interface()) != nil {
		return string(raw)
	}
	return memberText(v.Elem())
}

// sortSet answers list's members sorted by their wire text, repeats dropped.
func sortSet(list reflect.Value) reflect.Value {
	if list.Len() < 2 {
		return list
	}
	idx := make([]int, list.Len())
	texts := make([]string, list.Len())
	for i := range idx {
		idx[i], texts[i] = i, memberText(list.Index(i))
	}
	slices.SortStableFunc(idx, func(a, b int) int { return cmp.Compare(texts[a], texts[b]) })
	out := reflect.MakeSlice(list.Type(), 0, len(idx))
	for n, i := range idx {
		if n == 0 || texts[i] != texts[idx[n-1]] {
			out = reflect.Append(out, list.Index(i))
		}
	}
	return out
}

// isCanonicalSet reports whether list's members are sorted by their wire
// text with no repeat, the form sortSet answers.
func isCanonicalSet(list reflect.Value) bool {
	for i := 1; i < list.Len(); i++ {
		if memberText(list.Index(i-1)) >= memberText(list.Index(i)) {
			return false
		}
	}
	return true
}

// answerOptions encode an answer as encoding/json does, but write each set
// it holds through writeSet. Null's MarshalJSON would encode V with fresh
// options, so writeNull writes it on the answer's encoder instead.
var answerOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.WithMarshalers(jsonv2.JoinMarshalers(
	jsonv2.MarshalToFunc(writeSet),
	jsonv2.MarshalToFunc(writeNull),
)))

// writeSet writes a sorted copy of a set that is not canonical, leaving the
// handler's value as it answered it. encoding/json/v2 hands it a pointer to
// the value, and errors.ErrUnsupported has it encode the value as usual.
func writeSet(enc *jsontext.Encoder, s setMarked) error {
	v := reflect.ValueOf(s).Elem()
	if !isSet(v.Type()) || !isSetMember(v.Type().Elem()) || isCanonicalSet(v) {
		return errors.ErrUnsupported
	}
	return jsonv2.MarshalEncode(enc, sortSet(v).Interface())
}

// writeNull writes null, or the value n holds once each Null it holds in
// turn is opened, on enc. errors.ErrUnsupported has encoding/json write as
// usual a type that writes as no Null, judged by its type before any of
// its methods runs, and an object member's name, which a key's text form
// writes.
func writeNull(enc *jsontext.Encoder, n nullBox) error {
	if _, ok := nullElem(deref(reflect.TypeOf(n)), SideWrite); !ok {
		return errors.ErrUnsupported
	}
	if kind, length := enc.StackIndex(enc.StackDepth()); kind == '{' && length%2 == 0 {
		return errors.ErrUnsupported
	}
	v, valid, err := innermost(n)
	switch {
	case err != nil:
		return err
	case !valid:
		return enc.WriteToken(jsontext.Null)
	}
	return jsonv2.MarshalEncode(enc, v)
}

// errNullCycle refuses a Null that holds itself again.
var errNullCycle = errors.New("httpwire: a Null holds itself")

// innermost is the value n holds once each Null it holds in turn is
// opened, and false at the first null. Only a pointer can lead back to a
// Null already opened.
func innermost(n nullBox) (v any, valid bool, err error) {
	var met []any
	for {
		v, valid = n.held()
		next := nextNull(v)
		switch {
		case !valid:
			return nil, false, nil
		case next == nil:
			return v, true, nil
		}
		if reflect.ValueOf(v).Kind() == reflect.Pointer {
			if slices.Contains(met, v) {
				return nil, false, errNullCycle
			}
			met = append(met, v)
		}
		n = next
	}
}

// nextNull is v as a Null that writes as one, nil for any other v and for a
// nil pointer, which encoding/json writes as null itself.
func nextNull(v any) nullBox {
	n, ok := v.(nullBox)
	if !ok {
		return nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil
	}
	if _, writes := nullElem(deref(reflect.TypeOf(v)), SideWrite); !writes {
		return nil
	}
	return n
}

// setHolders holds holdsSet's answer for each type it has searched.
var setHolders sync.Map

// holdsSet reports whether a value of t can hold a set the binder sorts: t
// is one, read by its kind, or a type encoding/json reads t's values
// through holds one. It searches the whole graph below t, which a recursive
// type reaches again before its first visit ends, and keeps only that
// complete answer for the process, so a later call reads it. Two first
// calls at once may both search; each stores the same answer.
func holdsSet(t reflect.Type) bool {
	t = deref(t)
	if v, ok := setHolders.Load(t); ok {
		if r, ok := v.(bool); ok {
			return r
		}
	}
	seen := map[reflect.Type]bool{}
	var reach func(t reflect.Type) bool
	reach = func(t reflect.Type) bool {
		t = deref(t)
		if seen[t] {
			return false
		}
		seen[t] = true
		return isSet(t) && codecsOf(t).Read == CodecKind || slices.ContainsFunc(reached(t, SideRead), reach)
	}
	r := reach(t)
	setHolders.Store(t, r)
	return r
}

// sortSets sorts the sets v holds, walking a struct's exported and
// embedded fields (a Null's V among them), a pointer's value and a list's
// or map's items, and skipping a value whose type holds no set.
func sortSets(v reflect.Value) {
	if !holdsSet(v.Type()) {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			sortSets(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() || f.Anonymous {
				sortSets(v.Field(i))
			}
		}
	case reflect.Slice, reflect.Array, reflect.Map:
		sortSetItems(v)
	default:
		// A scalar holds nothing to sort.
	}
}

// sortSetItems sorts list or map v when it is a set, else the sets its
// items hold; a map's values are copied out, sorted and put back.
func sortSetItems(v reflect.Value) {
	switch {
	case isSet(v.Type()):
		if v.CanSet() {
			v.Set(sortSet(v))
		}
	case v.Kind() == reflect.Map:
		for iter := v.MapRange(); iter.Next(); {
			e := reflect.New(v.Type().Elem()).Elem()
			e.Set(iter.Value())
			sortSets(e)
			v.SetMapIndex(iter.Key(), e)
		}
	default:
		for i := range v.Len() {
			sortSets(v.Index(i))
		}
	}
}
