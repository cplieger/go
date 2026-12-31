package httpwire

import (
	"encoding/json"
	"reflect"
	"sync"

	"github.com/cplieger/go/httpwire/jsonshape"
)

const jsonNull = "null"

// Null is a T whose JSON null is a value, the shape of database/sql.Null:
// null decodes as Valid false, and a T as V with Valid true; it encodes the
// same way back. As a request member it is required unless tagged
// omitzero, and may be null; a *Null member may also be left out, and its
// null means the same. The binder
// holds V to T's types, bounds and Values when Valid, and wiregen publishes
// T's schema plus null.
type Null[T any] struct {
	V     T
	Valid bool
}

// MarshalJSON writes null, or V when Valid.
func (n Null[T]) MarshalJSON() ([]byte, error) {
	if !n.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(n.V)
}

// UnmarshalJSON reads null as Valid false, else b into V with Valid true.
func (n *Null[T]) UnmarshalJSON(b []byte) error {
	if string(b) == jsonNull {
		*n = Null[T]{}
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*n = Null[T]{V: v, Valid: true}
	return nil
}

// NullOf is T. By this method a library that reads types and does not import
// this one, as sqlitestore's settings, knows a type whose null is a value.
func (Null[T]) NullOf() reflect.Type { return reflect.TypeFor[T]() }

func (Null[T]) nullType() reflect.Type { return reflect.TypeFor[Null[T]]() }

func (n Null[T]) held() (any, bool) { return n.V, n.Valid }

// nullBox is implemented by every Null, which the binder's walk reads as
// its T or null, and by a type embedding one, which nullElem tells apart.
type nullBox interface {
	nullType() reflect.Type
	NullOf() reflect.Type
	held() (any, bool)
}

// nullElems holds nullElem's answer for each type and side it classified.
var nullElems sync.Map

type nullKey struct {
	t    reflect.Type
	side jsonshape.Side
}

// codecOwner is the type that declares t's preferred method on side, and
// whether every embedding down to it is a value; nil when t has none.
func codecOwner(t reflect.Type, side jsonshape.Side) (owner reflect.Type, value bool) {
	if m := jsonshape.PreferredMethod(t, side); m != "" {
		return declarer(t, string(m))
	}
	return nil, false
}

// nullElem is the T of t where encoding/json carries t on side as a Null:
// t is a Null[T], or the JSON method encoding/json picks for t on side is
// a Null's, reached through embedded values. A type with a form of its own
// on side is none.
func nullElem(t reflect.Type, side jsonshape.Side) (reflect.Type, bool) {
	key := nullKey{t, side}
	if v, ok := nullElems.Load(key); ok {
		elem, _ := v.(reflect.Type)
		return elem, elem != nil
	}
	n, ok := exactNull(t)
	if !ok {
		if owner, value := codecOwner(t, side); value && owner != nil {
			n, ok = exactNull(owner)
		}
	}
	var elem reflect.Type
	if ok {
		elem = n.NullOf()
	}
	nullElems.Store(key, elem)
	return elem, ok
}

// exactNull is t's methods when t is exactly a Null[T]. Only a Null holds
// nullBox's methods as its own; a struct embedding nothing reaches none
// through a nil pointer.
func exactNull(t reflect.Type) (nullBox, bool) {
	if t.Kind() != reflect.Struct {
		return nil, false
	}
	for f := range t.Fields() {
		if f.Anonymous {
			return nil, false
		}
	}
	n, ok := reflect.TypeAssert[nullBox](reflect.Zero(t))
	return n, ok && n.nullType() == t
}
