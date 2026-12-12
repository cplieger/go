package httpwire

import (
	"encoding/json"
	"reflect"
)

// Null is a T whose JSON null is a value, the shape of database/sql.Null:
// null decodes as Valid false, and a T as V with Valid true; it encodes the
// same way back. As a request member it is required and may be null; a
// *Null member may also be left out. The binder holds V to T's types, bounds
// and Values when Valid, and wiregen publishes T's schema plus null.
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
	if string(b) == "null" {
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

func (Null[T]) nullOf() reflect.Type { return reflect.TypeFor[T]() }

func (n Null[T]) held() (any, bool) { return n.V, n.Valid }

// nullBox is every Null, which the binder's walk reads as its T or null.
type nullBox interface {
	nullOf() reflect.Type
	held() (any, bool)
}

// nullElem is the T of a Null type t, false for any other t.
func nullElem(t reflect.Type) (reflect.Type, bool) {
	n, ok := methodOf[nullBox](t)
	if !ok {
		return nil, false
	}
	return n.nullOf(), true
}
