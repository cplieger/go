package httpwire_test

import (
	"encoding/json"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	rawBulk struct {
		Doc json.RawMessage `json:"doc"`
	}
	typedBulk struct {
		Items []string `json:"items"`
	}
)

// The binder's walk reads the body as a token stream: beyond what
// encoding/json allocates for the value itself, a large body's decode
// allocates within a small multiple of its size, under a member that
// decodes itself and under a typed array alike (owner ruling 11 Dec 12:30,
// seadex-scout 11272: a boxed copy of the body cost about 90 times it).
func TestBodyWalkAllocation(t *testing.T) {
	const size = 4 << 20
	items := strings.Repeat(`"abcdefgh",`, size/11)
	items = "[" + items[:len(items)-1] + "]"
	cases := []struct {
		name string
		t    reflect.Type
		body string
	}{
		{"a large array under a json.RawMessage member", reflect.TypeFor[rawBulk](), `{"doc":` + items + `}`},
		{"a large typed array", reflect.TypeFor[typedBulk](), `{"items":` + items + `}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := []byte(c.body)
			value := allocated(func() {
				if err := json.Unmarshal(body, reflect.New(c.t).Interface()); err != nil {
					t.Fatal(err)
				}
			})
			var refused []errcode.Field
			decode := allocated(func() { refused = httpwire.CheckBodyAs(c.t, body) })
			if len(refused) != 0 {
				t.Fatalf("refused %v, want none", refused)
			}
			if got, budget := decode-min(decode, value), uint64(4*len(body)); got > budget {
				t.Errorf("allocated %d bytes beyond the value's %d for a %d-byte body, want at most %d", got, value, len(body), budget)
			}
		})
	}
}

// allocated is the bytes f allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}
