package jsonx_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/cplieger/go/core/jsonx"
)

// ExampleParseInt64 shows the same wire value under two policies: the
// tolerant policy accepts the integral float form, the strict one
// rejects it.
func ExampleParseInt64() {
	v, _ := jsonx.ParseInt64([]byte(`"9.0"`), jsonx.TolerantZero())
	fmt.Println(v)

	_, err := jsonx.ParseInt64([]byte(`"9.0"`), jsonx.Strict())
	fmt.Println(err)
	// Output:
	// 9
	// jsonx: float form
}

// ExampleTolerantZeroInt decodes a shape-variant upstream record: the odd
// values become 0 instead of failing the record.
func ExampleTolerantZeroInt() {
	type record struct {
		AniListID jsonx.TolerantZeroInt `json:"anilist_id"`
		TvdbID    jsonx.TolerantZeroInt `json:"tvdb_id"`
	}
	var r record
	_ = json.Unmarshal([]byte(`{"anilist_id":"1e3","tvdb_id":"unknown"}`), &r)
	fmt.Println(r.AniListID, r.TvdbID)
	// Output: 1000 0
}

// ExamplePolicy shows composing a custom policy from a shipped one: a
// strict decoder for ids that must be positive, with null rejected.
func ExamplePolicy() {
	p := jsonx.Strict()
	p.Null = jsonx.Reject
	p.EmptyString = jsonx.Reject
	p.MinValue = 1

	_, err := jsonx.ParseInt64([]byte(`0`), p)
	fmt.Println(err)
	// Output: jsonx: out of range
}

// ExampleClassify shows the escape hatch: a caller that needs a fact no
// Policy can report - which wire form the value arrived in - reads it off
// Facts. ParseInt64 returns the integer and nothing about the shape it
// came from.
func ExampleClassify() {
	for _, data := range [][]byte{[]byte(`14`), []byte(`"14"`), []byte(`"unknown"`)} {
		f := jsonx.Classify(data)
		numeric := f.Shape == jsonx.ShapeNumber || f.Shape == jsonx.ShapeNumericString
		fmt.Printf("%-10s quoted=%-5v numeric=%-5v value=%d\n", data, f.WasString(), numeric, f.Value)
	}
	// Output:
	// 14         quoted=false numeric=true  value=14
	// "14"       quoted=true  numeric=true  value=14
	// "unknown"  quoted=true  numeric=false value=0
}

// ExampleFault renders an encoding/json failure for a log line: the map key
// the document sent stays out of the text unless the hook names it.
func ExampleFault() {
	type item struct {
		Tags map[string]int `json:"tags"`
	}
	type doc struct {
		Items []item `json:"items"`
	}
	err := json.Unmarshal([]byte(`{"items":[{"tags":{"private":"x"}}]}`), new(doc))
	f, ok := jsonx.Fault(err, reflect.TypeFor[doc]())
	fmt.Println(ok)
	fmt.Println(f)
	fmt.Println(f.Path(func(key string) (string, bool) { return "len " + fmt.Sprint(len(key)), true }))
	fmt.Println(strings.Contains(f.Error(), "private"))
	// Output:
	// true
	// jsonx: value does not fit its Go type at byte 32 in items[0].tags[*]: want number, got string
	// items[0].tags[len 7]
	// false
}
