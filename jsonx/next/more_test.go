package next

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"testing"
	"time"
)

var errNullItem = errors.New("null in a list")

var noNullItems = jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v any) error {
	if dec.PeekKind() != 'n' {
		return errors.ErrUnsupported
	}
	if in, _ := dec.StackIndex(dec.StackDepth()); in != '[' {
		return errors.ErrUnsupported
	}
	switch reflect.TypeOf(v).Elem().Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return errors.ErrUnsupported
	}
	return errNullItem
})

func TestMore(t *testing.T) {
	var d struct {
		Seasons []int  `json:"seasons"`
		P       []*int `json:"p"`
		N       int    `json:"n"`
	}
	for _, in := range []string{`{"seasons":[1,null]}`, `{"p":[null],"n":null,"seasons":null}`, `{"n":"12"}`, `{"N":12}`, `{"n":1.0}`} {
		err := jsonv2.Unmarshal([]byte(in), &d, jsonv2.WithUnmarshalers(noNullItems))
		t.Logf("%-40s %v  own=%v", in, err, errors.Is(err, errNullItem))
	}
	var m map[string]jsontext.Value
	t.Log(jsonv2.Unmarshal([]byte(`{"iss":"a","iss":"b"}`), &m), jsonv2.Unmarshal([]byte(`{"iss":"a","aud":null}`), &m), m["iss"].Kind(), m["aud"].Kind())
	v := jsontext.Value(`{"b":9007199254740993,"a":1.50,"c":"\u2028\u00e9","é":1e2}`)
	err := v.Canonicalize(jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false))
	t.Log(string(v), err)
	t.Log("valid:", jsontext.Value(`{"a":1,"a":2}`).IsValid(), jsontext.Value(`{"a":1,"A":2}`).IsValid(), jsontext.Value(`{} {}`).IsValid())
	var dur struct{ D time.Duration }
	t.Log(jsonv2.Unmarshal([]byte(`{"D":5}`), &dur))
	var arr struct{ A [2]int; B []byte }
	t.Log(jsonv2.Unmarshal([]byte(`{"A":[1]}`), &arr), jsonv2.Unmarshal([]byte(`{"B":[1,2]}`), &arr))
}
