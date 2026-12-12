package httpwire_test

import (
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// TestBounds holds each library wire integer to the range its doc comment
// states: List (page.go, 0 to 999,999,999,999,999), Envelope's
// retry_after_ms (envelope.go, a JS safe integer), Upstream's status
// (errors.go, 100 to 599) and EnvelopeRange's bounds (the safe integers).
func TestBounds(t *testing.T) {
	const safe = 1<<53 - 1
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want map[string]httpwire.IntBound
	}{
		"List": {reflect.TypeFor[httpwire.List[job]](), map[string]httpwire.IntBound{
			"offset": {Min: 0, Max: 999_999_999_999_999}, "total": {Min: 0, Max: 999_999_999_999_999},
		}},
		"another List": {reflect.TypeFor[httpwire.List[string]](), map[string]httpwire.IntBound{
			"offset": {Min: 0, Max: 999_999_999_999_999}, "total": {Min: 0, Max: 999_999_999_999_999},
		}},
		"Envelope":      {reflect.TypeFor[httpwire.Envelope](), map[string]httpwire.IntBound{"retry_after_ms": {Min: 0, Max: safe}}},
		"Upstream":      {reflect.TypeFor[httpwire.Upstream](), map[string]httpwire.IntBound{"status": {Min: 100, Max: 599}}},
		"EnvelopeRange": {reflect.TypeFor[httpwire.EnvelopeRange](), map[string]httpwire.IntBound{"min": {Min: -safe, Max: safe}, "max": {Min: -safe, Max: safe}}},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := httpwire.Bounds(tc.typ)
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Bounds = %v, %v; want %v, true", got, ok, tc.want)
			}
		})
	}
	for name, typ := range map[string]reflect.Type{
		"an app type":         reflect.TypeFor[job](),
		"a pointer to a List": reflect.TypeFor[*httpwire.List[job]](),
		"an EnvelopeField":    reflect.TypeFor[httpwire.EnvelopeField](),
		"nil":                 nil,
	} {
		t.Run(name, func(t *testing.T) {
			if got, ok := httpwire.Bounds(typ); ok || got != nil {
				t.Errorf("Bounds = %v, %v; want nil, false", got, ok)
			}
		})
	}
}
