package jsonx

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

type faultCostDoc struct {
	Leaves  map[string]int `json:"leaves"`
	Records map[string]struct {
		N int `json:"n"`
	} `json:"records"`
	Next *faultCostDoc `json:"n"`
	V    int           `json:"v"`
}

type faultCostPair struct {
	Next   *faultCostPair `json:"n"`
	Values map[string]int `json:"n.n"`
}

var faultCostShapes = map[string]func(n int) (any, string){
	"key under leaf values": func(n int) (any, string) {
		return new(faultCostDoc), `{"leaves":{"` + strings.Repeat("a.", n) + `b":"x"}}`
	},
	"key under struct values": func(n int) (any, string) {
		return new(faultCostDoc), `{"records":{"` + strings.Repeat("a.", n) + `b":{"n":"x"}}}`
	},
	"nested members": func(n int) (any, string) {
		return new(faultCostDoc), strings.Repeat(`{"n":`, n) + `{"v":"x"}` + strings.Repeat("}", n)
	},
	"members beside a dotted map": func(n int) (any, string) {
		return new(faultCostPair), `{"n.n":{"` + strings.Repeat("n.", n) + `x":"s"}}`
	},
}

func costFault(tb testing.TB, shape func(int) (any, string), n int) (reflect.Type, error) {
	tb.Helper()
	dst, doc := shape(n)
	err := json.Unmarshal([]byte(doc), dst)
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
		tb.Fatalf("decode at size %d = %v, want an UnmarshalTypeError", n, err)
	}
	return reflect.TypeOf(dst).Elem(), err
}

// TotalAlloc is process-global, so a test using minBytesPerRun stays serial.
func minBytesPerRun(trials int, f func()) uint64 {
	var best uint64
	for k := range trials {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		f()
		runtime.ReadMemStats(&after)
		if d := after.TotalAlloc - before.TotalAlloc; k == 0 || d < best {
			best = d
		}
	}
	return best
}

// TestFaultCostIsLinearInField pins Fault's cost as linear in the length of
// a Field: a Field 16x longer may cost at most 16x the allocations and 32x
// the bytes.
func TestFaultCostIsLinearInField(t *testing.T) {
	const small, large = 100, 1600
	for name, shape := range faultCostShapes {
		t.Run(name, func(t *testing.T) {
			dst, smallErr := costFault(t, shape, small)
			_, largeErr := costFault(t, shape, large)
			lo := minAllocsPerRun(1, 3, func() { _, _ = Fault(smallErr, dst) })
			hi := minAllocsPerRun(1, 3, func() { _, _ = Fault(largeErr, dst) })
			if hi > lo*large/small {
				t.Errorf("Fault allocated %v times at size %d but %v at size %d: more than linear", lo, small, hi, large)
			}
			loBytes := minBytesPerRun(3, func() { _, _ = Fault(smallErr, dst) })
			hiBytes := minBytesPerRun(3, func() { _, _ = Fault(largeErr, dst) })
			if hiBytes > 2*loBytes*large/small {
				t.Errorf("Fault allocated %d bytes at size %d but %d at size %d: more than linear", loBytes, small, hiBytes, large)
			}
			t.Logf("size %d: %v allocations, %d bytes; size %d: %v, %d", small, lo, loBytes, large, hi, hiBytes)
		})
	}
}

// TestFaultWalkDoesNotRecurse walks a Field of 64k tokens from a document two
// objects deep under a 4 MiB stack limit, which a walk recursing per token
// exceeds; the runtime then aborts the test binary.
func TestFaultWalkDoesNotRecurse(t *testing.T) {
	dst, err := costFault(t, faultCostShapes["members beside a dotted map"], 64_000)
	defer debug.SetMaxStack(debug.SetMaxStack(4 << 20))
	if _, ok := Fault(err, dst); !ok {
		t.Fatal("Fault = false")
	}
}

func BenchmarkFaultDottedKey(b *testing.B) {
	for _, name := range []string{"key under leaf values", "key under struct values", "members beside a dotted map"} {
		for _, n := range []int{1_000, 10_000, 64_000} {
			dst, err := costFault(b, faultCostShapes[name], n)
			b.Run(fmt.Sprintf("%s/%d", name, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_, _ = Fault(err, dst)
				}
			})
		}
	}
}
