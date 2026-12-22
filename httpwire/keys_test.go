package httpwire_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	// keyPtrText writes and reads its text through its pointer receiver.
	keyPtrText struct{ N int }
	// keyValText writes its text through its value receiver.
	keyValText struct{ N int }
	// keyBool is a bool with text methods, which its kind refuses first.
	keyBool bool
	// keyIface reads its text into an interface, as a slice Go cannot
	// hash.
	keyIface struct{ V any }
	// keyJSONRanged is an integer with its own JSON form and a Range: a
	// map key ignores the form and takes the Range.
	keyJSONRanged int
	// keyPaired writes its text through AppendText as k and its digits,
	// and reads it back in either letter case.
	keyPaired int
	// keyReadOnly is an integer read through UnmarshalText alone.
	keyReadOnly int
	// keyAppendOnly writes its text through AppendText alone.
	keyAppendOnly int
	// keyBounded is a string key of one to three bytes.
	keyBounded string
	// keyValued is an integer listing Values, which a decimal key does
	// not take.
	keyValued int
	// keyRangedText is a string with a Range, which only a decimal key
	// takes.
	keyRangedText string
	// keyCases, keySet and keyCounted declare rules no key takes.
	keyCases   string
	keySet     string
	keyCounted string
	// keyRefusing names its own code for a refusal of its value.
	keyRefusing int
	// keyIfaceUnion's case reads a map keyed by keyIface from a raw
	// payload, which encoding/json leaves to the walk.
	keyIfaceUnion struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload,omitempty"`
	}
	keyIfaceCase struct {
		Payload map[keyIface]int `json:"payload,omitempty"`
	}
)

func (k *keyPtrText) MarshalText() ([]byte, error) { return []byte("t" + strconv.Itoa(k.N)), nil }

func (k *keyPtrText) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(strings.TrimPrefix(string(b), "t"))
	k.N = n
	return err
}

func (k keyValText) MarshalText() ([]byte, error) { return []byte("v" + strconv.Itoa(k.N)), nil }

func (k *keyValText) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(strings.TrimPrefix(string(b), "v"))
	k.N = n
	return err
}

func (k keyBool) MarshalText() ([]byte, error) { return []byte(strconv.FormatBool(bool(k))), nil }

func (k *keyBool) UnmarshalText(b []byte) error {
	v, err := strconv.ParseBool(string(b))
	*k = keyBool(v)
	return err
}

func (k keyIface) MarshalText() ([]byte, error) { return fmt.Append(nil, k.V), nil }

func (k *keyIface) UnmarshalText(b []byte) error { k.V = []string{string(b)}; return nil }

func (k keyJSONRanged) MarshalJSON() ([]byte, error) { return json.Marshal(int(k)) }

func (k *keyJSONRanged) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, (*int)(k)) }

func (keyJSONRanged) Range() (lo, hi int64) { return 1, 9 }

func (k keyPaired) AppendText(b []byte) ([]byte, error) {
	return append(b, "k"+strconv.Itoa(int(k))...), nil
}

func (k *keyPaired) UnmarshalText(b []byte) error {
	s, ok := strings.CutPrefix(strings.ToLower(string(b)), "k")
	if !ok {
		return errors.New("no k")
	}
	n, err := strconv.Atoi(s)
	*k = keyPaired(n)
	return err
}

func (k *keyReadOnly) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(string(b))
	*k = keyReadOnly(n)
	return err
}

func (k keyAppendOnly) AppendText(b []byte) ([]byte, error) {
	return append(b, "a"+strconv.Itoa(int(k))...), nil
}

func (keyBounded) Bytes() (lo, hi int) { return 1, 3 }

func (keyValued) Values() []string { return []string{"1"} }

func (keyRangedText) Range() (lo, hi int64) { return 1, 9 }

func (keyCases) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

func (keySet) Set() bool { return true }

func (keyCounted) Count() (lo, hi int) { return 1, 2 }

func (keyRefusing) Refusal() string { return "value_refused" }

func (keyIfaceUnion) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"k": reflect.TypeFor[keyIfaceCase]()}
}

// namesKey reports whether one of problems names map key key with want.
func namesKey(problems []string, key, want string) bool {
	return slices.ContainsFunc(problems, func(p string) bool {
		return strings.Contains(p, "map key "+key+",") && strings.Contains(p, want)
	})
}

// codesInOrder lists refusals as path=code, in the order given.
func codesInOrder(fs []errcode.Field) []string {
	var got []string
	for _, f := range fs {
		got = append(got, f.Path+"="+string(f.Code))
	}
	return got
}

// Derive refuses, on both sides, a key encoding/json carries as no one
// name: a pointer, whatever receiver its methods take, an interface, a
// float, a bool even with text methods, and a key whose equality reaches
// an interface, which may hold a value Go cannot hash.
func TestDeriveRefusesAKeyWithNoOneName(t *testing.T) {
	for name, tc := range map[string]struct {
		t         reflect.Type
		key, want string
	}{
		"a pointer with pointer methods": {reflect.TypeFor[map[*keyPtrText]int](), "*httpwire_test.keyPtrText", "is a pointer"},
		"a pointer with a value writer":  {reflect.TypeFor[map[*keyValText]int](), "*httpwire_test.keyValText", "is a pointer"},
		"an interface":                   {reflect.TypeFor[map[any]int](), "interface {}", "is an interface"},
		"a float":                        {reflect.TypeFor[map[float64]int](), "float64", "is a float"},
		"a bool with text methods":       {reflect.TypeFor[map[keyBool]int](), "httpwire_test.keyBool", "is a bool"},
		"a struct holding an interface":  {reflect.TypeFor[map[keyIface]int](), "httpwire_test.keyIface", "holds an interface"},
	} {
		t.Run(name, func(t *testing.T) {
			if ps := httpwire.RequestTypeProblems(tc.t); !namesKey(ps, tc.key, tc.want) {
				t.Errorf("request problems %q, want map key %s %s", ps, tc.key, tc.want)
			}
			if ps := httpwire.AnswerTypeProblems(tc.t); !namesKey(ps, tc.key, tc.want) {
				t.Errorf("answer problems %q, want map key %s %s", ps, tc.key, tc.want)
			}
		})
	}
}

// The binder refuses every key of a type Derive refuses as a key: to
// encoding/json two pointer keys are two entries, whatever their text.
func TestTheBinderRefusesEveryKeyOfARefusedKeyType(t *testing.T) {
	type body struct {
		P map[*keyPtrText]int `json:"p"`
	}
	b := []byte(`{"p":{"t5":1,"t6":2}}`)
	want := []string{"p[t5]=malformed", "p[t6]=malformed"}
	if got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[body](), b)); !slices.Equal(got, want) {
		t.Errorf("request refused %v, want %v", got, want)
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[body](), b)); !slices.Equal(got, want) {
		t.Errorf("answer refused %v, want %v", got, want)
	}
}

// The walk refuses a key whose equality reaches an interface before its
// reader runs, so no key it reads is one Go cannot hash: a union case's
// raw payload is a map encoding/json leaves to the walk.
func TestTheBinderRefusesAKeyGoMayNotHash(t *testing.T) {
	got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[keyIfaceUnion](), []byte(`{"type":"k","payload":{"a":1,"b":2}}`)))
	if want := []string{"payload[a]=malformed", "payload[b]=malformed"}; !slices.Equal(got, want) {
		t.Errorf("refused %v, want %v", got, want)
	}
}

// A decimal key takes its type's Range whatever JSON methods the type
// has, which encoding/json never calls for a key; the type's own form as
// a value is still refused on its own.
func TestADecimalKeyTakesItsRange(t *testing.T) {
	type keyed struct {
		M map[keyJSONRanged]int `json:"m"`
	}
	for side, ps := range map[string][]string{
		"request": httpwire.RequestTypeProblems(reflect.TypeFor[keyed]()),
		"answer":  httpwire.AnswerTypeProblems(reflect.TypeFor[keyed]()),
	} {
		if len(ps) != 0 {
			t.Errorf("%s problems %q, want none", side, ps)
		}
	}
	if got, want := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[keyed](), []byte(`{"m":{"5":1,"10":2}}`))), []string{"m[10]=range"}; !slices.Equal(got, want) {
		t.Errorf("request refused %v, want %v", got, want)
	}
	if got, want := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[keyed](), []byte(`{"m":{"0":1}}`))), []string{"m[0]=range"}; !slices.Equal(got, want) {
		t.Errorf("answer refused %v, want %v", got, want)
	}
	type held struct {
		V keyJSONRanged `json:"v"`
	}
	if ps := httpwire.RequestTypeProblems(reflect.TypeFor[held]()); !slices.ContainsFunc(ps, func(p string) bool { return strings.Contains(p, "its own JSON, so its Range is never checked") }) {
		t.Errorf("problems %q, want the value's own JSON form refused with its Range", ps)
	}
}

// A decimal key and a ",string" integer take one spelling on both sides:
// no plus sign, no leading zero and no "-0", which encoding/json reads as
// 0, so no two names are one key.
func TestADecimalTakesOneSpelling(t *testing.T) {
	type body struct {
		M map[int]int `json:"m,omitempty"`
		N int         `json:"n,string,omitempty"`
	}
	bt := reflect.TypeFor[body]()
	for _, d := range []string{"-0", "01", "+1", "-01"} {
		for name, b := range map[string]string{
			"m[" + d + "]": `{"m":{"` + d + `":1}}`,
			"n":            `{"n":"` + d + `"}`,
		} {
			want := []string{name + "=malformed"}
			if got := refusedCodes(httpwire.CheckBodyAs(bt, []byte(b))); !slices.Equal(got, want) {
				t.Errorf("request %s refused %v, want %v", b, got, want)
			}
			if got := refusedCodes(httpwire.CheckAnswerAs(bt, []byte(b))); !slices.Equal(got, want) {
				t.Errorf("answer %s refused %v, want %v", b, got, want)
			}
		}
	}
	if got := refusedCodes(httpwire.CheckBodyAs(bt, []byte(`{"m":{"0":1,"-5":2},"n":"-5"}`))); len(got) != 0 {
		t.Errorf("canonical decimals refused: %v", got)
	}
}

// Of two names one reader reads as one key, the binder keeps the first in
// lexical order and refuses the rest in that order, whatever order the
// request sends them in, and refuses a name the reader refuses; an answer
// keeps distinct names distinct and reads none, since a name written is
// the key's own text.
func TestTheBinderRefusesTheLaterNamesOfOneKey(t *testing.T) {
	type keyed struct {
		M map[keyPaired]int `json:"m"`
	}
	kt := reflect.TypeFor[keyed]()
	got := codesInOrder(httpwire.CheckBodyAs(kt, []byte(`{"m":{"k2":1,"K1":2,"k1":3,"K2":4}}`)))
	if want := []string{"m[k1]=malformed", "m[k2]=malformed"}; !slices.Equal(got, want) {
		t.Errorf("request refused %v, want %v", got, want)
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(kt, []byte(`{"m":{"k1":1,"K1":2}}`))); len(got) != 0 {
		t.Errorf("answer refused two distinct names: %v", got)
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(kt, []byte(`{"m":{"x":1}}`))); len(got) != 0 {
		t.Errorf("answer refused a name its key's reader would refuse: %v", got)
	}
	if got, want := refusedCodes(httpwire.CheckBodyAs(kt, []byte(`{"m":{"x":1}}`))), []string{"m[x]=malformed"}; !slices.Equal(got, want) {
		t.Errorf("request refused %v, want %v", got, want)
	}
	v, refused := httpwire.DecodeBodyAs(kt, []byte(`{"m":{"k3":1}}`))
	if len(refused) != 0 || !reflect.DeepEqual(v, keyed{M: map[keyPaired]int{3: 1}}) {
		t.Errorf("decoded %v, %v, want the key read through AppendText's reader", v, refusedCodes(refused))
	}
}

// A key's failure keeps its built-in code: the Refusal of the value at
// its path names only the value's failures.
func TestAKeyFailureKeepsItsCode(t *testing.T) {
	type decimal struct {
		M map[int]keyRefusing `json:"m"`
	}
	type paired struct {
		M map[keyPaired]keyRefusing `json:"m"`
	}
	for name, tc := range map[string]struct {
		t    reflect.Type
		body string
		want []string
	}{
		"a decimal key off its spelling": {reflect.TypeFor[decimal](), `{"m":{"01":1}}`, []string{"m[01]=malformed"}},
		"a later name of one key":        {reflect.TypeFor[paired](), `{"m":{"K1":1,"k1":2}}`, []string{"m[k1]=malformed"}},
		"the value's own failure":        {reflect.TypeFor[decimal](), `{"m":{"1":"x"}}`, []string{"m[1]=value_refused"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refusedCodes(httpwire.CheckBodyAs(tc.t, []byte(tc.body))); !slices.Equal(got, tc.want) {
				t.Errorf("refused %v, want %v", got, tc.want)
			}
		})
	}
}

// Derive holds a key to the rules its form takes: a Range on a decimal,
// Bytes and Values on a string or text name, no Count, Set or Cases on
// any key; and on a request, a reader that matches the writer.
func TestDeriveHoldsAKeyToTheRulesItsFormTakes(t *testing.T) {
	for name, tc := range map[string]struct {
		t           reflect.Type
		key, want   string
		requestOnly bool
	}{
		"Values on a decimal":    {reflect.TypeFor[map[keyValued]int](), "httpwire_test.keyValued", "with Values", false},
		"Range on a string":      {reflect.TypeFor[map[keyRangedText]int](), "httpwire_test.keyRangedText", "with Range", false},
		"Cases on a string":      {reflect.TypeFor[map[keyCases]int](), "httpwire_test.keyCases", "with Cases", false},
		"Set on a string":        {reflect.TypeFor[map[keySet]int](), "httpwire_test.keySet", "with Set", false},
		"Count on a string":      {reflect.TypeFor[map[keyCounted]int](), "httpwire_test.keyCounted", "with Count", false},
		"a reader-only integer":  {reflect.TypeFor[map[keyReadOnly]int](), "httpwire_test.keyReadOnly", "read through UnmarshalText", true},
		"a writer-only text key": {reflect.TypeFor[map[keyAppendOnly]int](), "httpwire_test.keyAppendOnly", "no UnmarshalText", true},
	} {
		t.Run(name, func(t *testing.T) {
			if ps := httpwire.RequestTypeProblems(tc.t); !namesKey(ps, tc.key, tc.want) {
				t.Errorf("request problems %q, want map key %s %s", ps, tc.key, tc.want)
			}
			ps := httpwire.AnswerTypeProblems(tc.t)
			if tc.requestOnly && len(ps) != 0 {
				t.Errorf("answer problems %q, want none", ps)
			}
			if !tc.requestOnly && !namesKey(ps, tc.key, tc.want) {
				t.Errorf("answer problems %q, want map key %s %s", ps, tc.key, tc.want)
			}
		})
	}
	for _, kt := range []reflect.Type{reflect.TypeFor[map[keyBounded]int](), reflect.TypeFor[map[keyPaired]int](), reflect.TypeFor[map[uintptr]int]()} {
		if ps := append(httpwire.RequestTypeProblems(kt), httpwire.AnswerTypeProblems(kt)...); len(ps) != 0 {
			t.Errorf("%s: problems %q, want none", kt, ps)
		}
	}
}

// A key is held to its Bytes on both sides, and an answer's key written
// through AppendText alone is its writer's text, which no reader checks.
func TestAKeyIsHeldToItsFormOnEachSide(t *testing.T) {
	bounded := reflect.TypeFor[map[keyBounded]int]()
	want := []string{"[abcd]=range"}
	if got := refusedCodes(httpwire.CheckBodyAs(bounded, []byte(`{"abcd":1}`))); !slices.Equal(got, want) {
		t.Errorf("request refused %v, want %v", got, want)
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(bounded, []byte(`{"abcd":1}`))); !slices.Equal(got, want) {
		t.Errorf("answer refused %v, want %v", got, want)
	}
	b, err := json.Marshal(map[keyAppendOnly]int{3: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[map[keyAppendOnly]int](), b)); len(got) != 0 {
		t.Errorf("the answer Go writes, %s, is refused: %v", b, got)
	}
	if got, want := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[map[uintptr]int](), []byte(`{"7":1,"-1":2}`))), []string{"[-1]=malformed"}; !slices.Equal(got, want) {
		t.Errorf("uintptr answer refused %v, want %v", got, want)
	}
}

// A null map value is a nil pointer's, which holds no rule of its type,
// or a nil slice's, which is held to its Count on both sides.
func TestANullMapValueHoldsOnlyItsOwnType(t *testing.T) {
	type body struct {
		P map[string]*tagSet `json:"p,omitempty"`
		N map[string]tagSet  `json:"n,omitempty"`
	}
	bt := reflect.TypeFor[body]()
	for b, want := range map[string][]string{
		`{"p":{"a":null}}`: nil,
		`{"n":{"a":null}}`: {"n[a]=required"},
	} {
		if got := refusedCodes(httpwire.CheckBodyAs(bt, []byte(b))); !slices.Equal(got, want) {
			t.Errorf("request %s refused %v, want %v", b, got, want)
		}
		if got := refusedCodes(httpwire.CheckAnswerAs(bt, []byte(b))); !slices.Equal(got, want) {
			t.Errorf("answer %s refused %v, want %v", b, got, want)
		}
	}
}

// The answer check refuses a name written twice, which strict JSON
// refuses.
func TestTheAnswerCheckRefusesANameTwice(t *testing.T) {
	type answer struct {
		A int `json:"a"`
	}
	if got := httpwire.CheckAnswerAs(reflect.TypeFor[answer](), []byte(`{"a":1,"a":2}`)); len(got) != 1 || got[0].Code != errcode.FieldMalformed {
		t.Errorf("refused %v, want the repeated name malformed", codesInOrder(got))
	}
}
