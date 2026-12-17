package jsonx

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// faultCostDoc holds the two maps a dotted Field can reach: one of values
// with no members, whose key is the rest of the Field, and one of structs,
// where the path ends at the map.
type faultCostDoc struct {
	Leaves  map[string]int `json:"leaves"`
	Records map[string]struct {
		N int `json:"n"`
	} `json:"records"`
}

// faultCostShapes builds an encoding/json fault whose Field holds a map key
// of n dots, the input a document controls.
var faultCostShapes = map[string]func(n int) error{
	"key under struct values": func(n int) error { return dottedFault("records." + strings.Repeat("a.", n) + "n") },
	"key under leaf values":   func(n int) error { return dottedFault("leaves." + strings.Repeat("a.", n) + "b") },
}

func dottedFault(field string) error {
	return &json.UnmarshalTypeError{Field: field, Struct: "faultCostDoc", Type: reflect.TypeFor[int](), Value: "string"}
}

// TestFaultCostIsLinearInDots pins the dotted walk as linear in a key's dots:
// a key 8x longer may cost at most 8x the allocations. Trying every split of
// the key cost its square.
func TestFaultCostIsLinearInDots(t *testing.T) {
	dst := reflect.TypeFor[faultCostDoc]()
	const small, large = 100, 800
	for name, build := range faultCostShapes {
		t.Run(name, func(t *testing.T) {
			smallErr, largeErr := build(small), build(large)
			lo := minAllocsPerRun(1, 3, func() { _, _ = Fault(smallErr, dst) })
			hi := minAllocsPerRun(1, 3, func() { _, _ = Fault(largeErr, dst) })
			if hi > lo*large/small {
				t.Errorf("Fault allocated %v at %d dots but %v at %d dots: more than linear", lo, small, hi, large)
			}
			t.Logf("%v allocations at %d dots, %v at %d", lo, small, hi, large)
		})
	}
}

// BenchmarkFaultDottedKey measures Fault on a map key of 1k, 10k and 64k dots.
func BenchmarkFaultDottedKey(b *testing.B) {
	dst := reflect.TypeFor[faultCostDoc]()
	for name, build := range faultCostShapes {
		for _, n := range []int{1_000, 10_000, 64_000} {
			err := build(n)
			b.Run(fmt.Sprintf("%s/%d", name, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_, _ = Fault(err, dst)
				}
			})
		}
	}
}
