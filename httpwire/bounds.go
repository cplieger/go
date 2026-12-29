package httpwire

import (
	"reflect"

	"github.com/cplieger/go/core/jsonx"
)

// IntBound is the inclusive range of one wire integer.
type IntBound struct {
	Min, Max int64
}

// Bounds answers the range of every integer member of a library wire type
// by its JSON member name: List's offset and total, Envelope's
// retry_after_ms, Upstream's status and EnvelopeRange's min and max. ok is
// false for any other type.
func Bounds(t reflect.Type) (map[string]IntBound, bool) {
	safe := IntBound{Min: -jsonx.MaxSafeInteger, Max: jsonx.MaxSafeInteger}
	switch {
	case t == nil:
		return nil, false
	case isListAnswer(t):
		return map[string]IntBound{"offset": {0, maxTotal}, "total": {0, maxTotal}}, true
	case t == reflect.TypeFor[Envelope]():
		return map[string]IntBound{"retry_after_ms": {0, jsonx.MaxSafeInteger}}, true
	case t == reflect.TypeFor[Upstream]():
		return map[string]IntBound{"status": {100, 599}}, true
	case t == reflect.TypeFor[EnvelopeRange]():
		return map[string]IntBound{"min": safe, "max": safe}, true
	}
	return nil, false
}

func isListAnswer(t reflect.Type) bool {
	p, ok := methodOf[pageAnswer](t)
	return ok && p.listType() == t
}
