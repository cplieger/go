package jsonx_test

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cplieger/go/core/jsonx"
)

// ExampleParseInt shows the same wire value under two policies: the
// tolerant policy accepts the integral float form, the strict one
// rejects it.
func ExampleParseInt() {
	v, _ := jsonx.ParseInt[int64]([]byte(`"9.0"`), jsonx.TolerantZero())
	fmt.Println(v)

	_, err := jsonx.ParseInt[int64]([]byte(`"9.0"`), jsonx.Strict())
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

	_, err := jsonx.ParseInt[int64]([]byte(`0`), p)
	fmt.Println(err)
	// Output: jsonx: out of range
}

// ExampleClassify shows the escape hatch: a caller that needs a fact no
// Policy can report - which wire form the value arrived in - reads it off
// Facts. ParseInt returns the integer and nothing about the shape it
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

// ExampleUnmarshal reads one answer within limits. A refusal names the place by
// the names of the Go types, and says nothing the document said.
func ExampleUnmarshal() {
	type host struct {
		Ports []int `json:"ports"`
	}
	var answer struct {
		Hosts map[string]host `json:"hosts"`
	}
	err := jsonx.Unmarshal([]byte(`{"hosts":{"private-name":{"ports":[80,"x"]}}}`), &answer, jsonx.Limits{MaxElements: 1000})
	fmt.Println(err)
	if refused, ok := errors.AsType[*jsonx.Error](err); ok {
		fmt.Println(refused.Kind, refused.Offset, refused.Path(nil))
	}
	// Output:
	// jsonx: wrong type at byte 38 in hosts[*].ports[1]: want number, got string
	// wrong_type 38 hosts[*].ports[1]
}
