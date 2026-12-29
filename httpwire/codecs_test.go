package httpwire_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	// appender writes its text through AppendText alone and reads by its
	// kind.
	appender int
	// streamed writes its own form through MarshalJSONTo alone, which a
	// ",string" option leaves to it, and reads by its kind.
	streamed int
	// fromStream reads its own form through UnmarshalJSONFrom alone.
	fromStream int
	// readsInt reads its text through UnmarshalText alone, so ",string"
	// writes it quoted and hands the reader the string's content.
	readsInt int
	// pointerText writes its text through a pointer-receiver MarshalText
	// alone, which encoding/json calls only for an addressable value.
	pointerText int
	// written is an answer of every one-sided form.
	written struct {
		Digits digits    `json:"digits,string"`
		Reads  readsInt  `json:"reads,string"`
		App    appender  `json:"app"`
		To     streamed  `json:"to,string"`
		Num    float64   `json:"num"`
		Arr    [2]int    `json:"arr"`
		Raw    []byte    `json:"raw"`
		Text   readsText `json:"text,string"`
	}
	// read is a request of the forms only a reader takes.
	read struct {
		From  fromStream `json:"from"`
		Reads readsInt   `json:"reads,string"`
		To    streamed   `json:"to,string"`
	}
	// twoWriters has a pointer MarshalJSONTo beside a value MarshalJSON.
	twoWriters      int
	holdsTwoWriters struct {
		V twoWriters `json:"v"`
	}
	holdsTwoWritersPointer struct {
		V *twoWriters  `json:"v"`
		L []twoWriters `json:"l"`
	}
	holdsTwoWritersMap struct {
		M map[string]twoWriters `json:"m"`
	}
	holdsPointerText struct {
		V pointerText `json:"v"`
	}
	holdsPointerTextPointer struct {
		V *pointerText  `json:"v"`
		L []pointerText `json:"l"`
	}
	holdsPointerTextMap struct {
		M map[string]pointerText `json:"m"`
	}
	// holdsPointerTextNull holds one inside a Null, whose V encoding/json
	// writes by value.
	holdsPointerTextNull struct {
		V httpwire.Null[pointerText] `json:"v"`
	}
	// dropped carries a refused type only in fields encoding/json skips:
	// a "-" field and a member of a type with its own form.
	dropped struct {
		Skipped noValues   `json:"-"`
		Own     ownsValues `json:"own"`
		N       int        `json:"n"`
	}
	ownsValues struct {
		Bad noValues `json:"bad"`
	}
	// quotedCaseUnion's case quotes a member its own type does not, so the
	// two read and write it in other forms.
	quotedCaseUnion struct {
		Kind   string `json:"kind"`
		Digits digits `json:"digits,omitempty"`
	}
	quotedCase struct {
		Digits digits `json:"digits,string"`
	}
)

func (a appender) AppendText(b []byte) ([]byte, error) {
	return append(b, "app"+strconv.Itoa(int(a))...), nil
}

func (s streamed) MarshalJSONTo(e *jsontext.Encoder) error {
	return e.WriteToken(jsontext.String("s" + strconv.Itoa(int(s))))
}

func (f *fromStream) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	v, err := d.ReadValue()
	if err == nil && v.Kind() != '"' {
		err = errors.New("not a string")
	}
	*f = 1
	return err
}

func (r *readsInt) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(string(b))
	*r = readsInt(n)
	return err
}

func (*pointerText) MarshalText() ([]byte, error) { return []byte("p"), nil }

func (*ownsValues) UnmarshalJSON([]byte) error { return nil }

func (ownsValues) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (quotedCaseUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"q": reflect.TypeFor[quotedCase]()}
}

// refusedCodes lists refusals as path=code, sorted.
func refusedCodes(fs []errcode.Field) []string {
	var got []string
	for _, f := range fs {
		got = append(got, f.Path+"="+string(f.Code))
	}
	slices.Sort(got)
	return got
}

// An answer is held to the form encoding/json writes, through the method
// that writes each type, not the one that reads it: what Go writes passes,
// and each spelling it never writes is refused. A form a writer alone
// defines, the stream's, is held to the JSON grammar only.
func TestAnAnswerIsHeldToTheFormEncodingJSONWrites(t *testing.T) {
	b, err := json.Marshal(written{Digits: 42, Reads: 7, App: 1, To: 4, Num: 1.5, Arr: [2]int{1, 2}, Raw: []byte("hi"), Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[written](), b)); len(got) != 0 {
		t.Fatalf("the answer Go writes, %s, is refused: %v", b, got)
	}
	base := map[string]string{"digits": `"42"`, "reads": `"7"`, "app": `"app1"`, "to": `"s4"`, "num": `1.5`, "arr": `[1,2]`, "raw": `"aGk="`, "text": `"\"a\""`}
	for name, tc := range map[string]struct{ member, value string }{
		"digits bare":            {"digits", `42`},
		"a reader-only int bare": {"reads", `7`},
		"an appender by kind":    {"app", `1`},
		"a float as text":        {"num", `"1.5"`},
		"a short array":          {"arr", `[1]`},
		"bad base64":             {"raw", `"!!"`},
		"an unquoted string":     {"text", `"a"`},
	} {
		t.Run(name, func(t *testing.T) {
			var parts []string
			for k, v := range base {
				if k == tc.member {
					v = tc.value
				}
				parts = append(parts, strconv.Quote(k)+":"+v)
			}
			body := "{" + strings.Join(parts, ",") + "}"
			got := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[written](), []byte(body)))
			if want := []string{tc.member + "=malformed"}; !slices.Equal(got, want) {
				t.Errorf("refused %v, want %v", got, want)
			}
		})
	}
}

// A request is read through the method that reads each type: its own
// reader's form, a reader-only text under ",string" from the string's
// content, and a writer-only stream by its kind, quoted.
func TestARequestIsReadThroughTheMethodsThatReadIt(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"each reader's form":   {`{"from":"x","reads":"7","to":"4"}`, nil},
		"the stream refuses":   {`{"from":1,"reads":"7","to":"4"}`, []string{"from=malformed"}},
		"a bare reader-only":   {`{"from":"x","reads":7,"to":"4"}`, []string{"reads=malformed"}},
		"the writer's form in": {`{"from":"x","reads":"7","to":"s4"}`, []string{"to=malformed"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[read](), []byte(tc.body))); !slices.Equal(got, tc.want) {
				t.Errorf("refused %v, want %v", got, tc.want)
			}
		})
	}
}

func (twoWriters) MarshalJSON() ([]byte, error) { return []byte(`1`), nil }

func (*twoWriters) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteToken(jsontext.Int(2))
}

// Derive refuses an answer type holding, where encoding/json may not
// address it, a value whose marshal method is on the pointer receiver
// alone, beside another writer of the value or none, and takes it behind a
// pointer or in a slice.
func TestDeriveRefusesAnAnswerEncodingJSONWritesTwoWays(t *testing.T) {
	for name, tc := range map[string]struct {
		typ     reflect.Type
		refused bool
	}{
		"a member by value":                       {reflect.TypeFor[holdsPointerText](), true},
		"a map value":                             {reflect.TypeFor[holdsPointerTextMap](), true},
		"a Null's value":                          {reflect.TypeFor[holdsPointerTextNull](), true},
		"the answer itself":                       {reflect.TypeFor[pointerText](), true},
		"a pointer and a list":                    {reflect.TypeFor[holdsPointerTextPointer](), false},
		"a member written by two JSON writers":    {reflect.TypeFor[holdsTwoWriters](), true},
		"a map value written by two JSON writers": {reflect.TypeFor[holdsTwoWritersMap](), true},
		"a Null's value written by two JSON writers": {reflect.TypeFor[struct {
			V httpwire.Null[twoWriters] `json:"v"`
		}](), true},
		"an array item written by two JSON writers": {reflect.TypeFor[struct {
			A [1]twoWriters `json:"a"`
		}](), true},
		"an answer written by two JSON writers": {reflect.TypeFor[twoWriters](), true},
		"a member's JSON writer promoted from a Null": {reflect.TypeFor[struct {
			V streamNull `json:"v"`
		}](), true},
		"an answer's JSON writer promoted from a Null": {reflect.TypeFor[streamNull](), true},
		"two JSON writers behind a pointer and a list": {reflect.TypeFor[holdsTwoWritersPointer](), false},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "job.get").Response = tc.typ
			_, err := httpwire.Derive(described(tb), guardCodes)
			if tc.refused && (err == nil || !strings.Contains(err.Error(), "needs an address")) || !tc.refused && err != nil {
				t.Errorf("Derive = %v, want refused %v", err, tc.refused)
			}
		})
	}
	for _, detail := range []reflect.Type{reflect.TypeFor[holdsPointerText](), reflect.TypeFor[holdsTwoWriters]()} {
		if _, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"held_twice": {Status: 409, Remediation: "Retry.", Detail: detail}}); err == nil || !strings.Contains(err.Error(), "needs an address") {
			t.Errorf("NewCatalog = %v, want the detail %v refused", err, detail)
		}
	}
}

// streamNull has a pointer MarshalJSONTo beside the value MarshalJSON it
// promotes from the Null it embeds by value.
type streamNull struct {
	httpwire.Null[[]string]
}

func (*streamNull) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteToken(jsontext.String("s"))
}

// Derive checks only the types encoding/json carries: a "-" field and a
// member of a type with its own form are never read, so their types'
// rules are not the row's.
func TestDeriveChecksOnlyTheTypesEncodingJSONCarries(t *testing.T) {
	if ps := httpwire.RequestTypeProblems(reflect.TypeFor[dropped]()); len(ps) != 0 {
		t.Errorf("RequestTypeProblems = %q, want none", ps)
	}
}

// Derive refuses a union whose case quotes a member its own type does
// not: the two would read and write it in other forms.
func TestDeriveRefusesACaseQuotingAMemberDifferently(t *testing.T) {
	ps := httpwire.RequestTypeProblems(reflect.TypeFor[quotedCaseUnion]())
	if !slices.ContainsFunc(ps, func(p string) bool { return strings.Contains(p, ",string option differs") }) {
		t.Errorf("RequestTypeProblems = %q, want the case's quoting refused", ps)
	}
}

// A detail's tagged unexported pointer embed, which decoding cannot
// allocate, is checked as written: the answer check decodes no answer
// into its Go type.
func TestTheAnswerCheckDecodesNoAnswerType(t *testing.T) {
	if got := httpwire.CheckAnswerAs(reflect.TypeFor[taggedPrivatePointer](), []byte(`{"inner":{"a":1}}`)); len(got) != 0 {
		t.Errorf("refused %v, want none", got)
	}
}

type (
	// nullRefusing reads and writes its own form and refuses a null.
	nullRefusing struct{ V int }
	// textKey is a map key encoding/json writes through MarshalText.
	textKey     int
	holdsNilPtr struct {
		P *nullRefusing           `json:"p"`
		M map[textKey]int         `json:"m"`
		N httpwire.Null[noValues] `json:"n"`
	}
)

func (n nullRefusing) MarshalJSON() ([]byte, error) { return json.Marshal(n.V) }

func (n *nullRefusing) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return errors.New("null")
	}
	return json.Unmarshal(b, &n.V)
}

func (k textKey) MarshalText() ([]byte, error) { return []byte("k" + strconv.Itoa(int(k))), nil }

// A nil pointer is written null whatever its type reads, and a text key
// as its text: the answer check takes both as encoding/json writes them.
func TestTheAnswerCheckTakesANilPointerAndATextKey(t *testing.T) {
	b, err := json.Marshal(struct {
		P *nullRefusing   `json:"p"`
		M map[textKey]int `json:"m"`
	}{M: map[textKey]int{1: 2}})
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		P *nullRefusing   `json:"p"`
		M map[textKey]int `json:"m"`
	}
	if got := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[answer](), b)); len(got) != 0 {
		t.Errorf("the answer Go writes, %s, is refused: %v", b, got)
	}
}

// Derive holds a Null's T to its rules, as the binder carries T inside it.
func TestDeriveChecksANullsType(t *testing.T) {
	ps := httpwire.RequestTypeProblems(reflect.TypeFor[holdsNilPtr]())
	if !slices.ContainsFunc(ps, func(p string) bool { return strings.Contains(p, "noValues has Values listing no value") }) {
		t.Errorf("RequestTypeProblems = %q, want the Null's T refused", ps)
	}
}

type (
	// holdsNilSets holds a set of at least one tag behind pointers, which
	// encoding/json writes and reads as null when nil.
	holdsNilSets struct {
		P *tagSet   `json:"p"`
		L []*tagSet `json:"l"`
	}
	// readKey is a map key written as k and its digits through MarshalText
	// and read back through UnmarshalText, which reads "k1" and "K1" as one
	// key and refuses a text without the k.
	readKey int
	// listedKey is a string map key read through UnmarshalText, whose
	// Values still list its texts.
	listedKey   string
	keyedByText struct {
		R map[readKey]int   `json:"r"`
		L map[listedKey]int `json:"l"`
	}
	// holdsNullSet holds a set inside a Null.
	holdsNullSet struct {
		S httpwire.Null[tagSet] `json:"s"`
	}
)

func (k readKey) MarshalText() ([]byte, error) { return []byte("k" + strconv.Itoa(int(k))), nil }

func (k *readKey) UnmarshalText(b []byte) error {
	s, ok := strings.CutPrefix(strings.ToLower(string(b)), "k")
	if !ok {
		return errors.New("no k")
	}
	n, err := strconv.Atoi(s)
	*k = readKey(n)
	return err
}

func (listedKey) Values() []string { return []string{"a", "b"} }

func (k *listedKey) UnmarshalText(b []byte) error { *k = listedKey(b); return nil }

// A nil pointer is null, and no rule of the type it points to applies: a
// set of at least one item may be a nil pointer.
func TestANilPointerHoldsNoCount(t *testing.T) {
	if got := refusedCodes(httpwire.CheckAnswerAs(reflect.TypeFor[holdsNilSets](), []byte(`{"p":null,"l":[null]}`))); len(got) != 0 {
		t.Errorf("the answer check refuses nil pointers to a counted set: %v", got)
	}
	if got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[holdsNilSets](), []byte(`{"l":[null]}`))); len(got) != 0 {
		t.Errorf("the binder refuses a nil pointer to a counted set: %v", got)
	}
}

// A map key encoding/json reads through UnmarshalText is held to its type
// as any text of it is: its Values, its reader, and the key the reader
// makes, which two texts may share.
func TestAKeyReadThroughUnmarshalTextIsHeldToItsType(t *testing.T) {
	got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[keyedByText](), []byte(`{"r":{"K1":1,"k1":2,"x":3},"l":{"a":1,"c":2}}`)))
	want := []string{"l[#2]=enum", "r[#3]=malformed", "r[k1]=malformed"}
	if !slices.Equal(got, want) {
		t.Errorf("refused %v, want %v", got, want)
	}
}

// The binder sorts a set inside a Null, as it sorts any set it decodes.
func TestTheBinderSortsASetInsideANull(t *testing.T) {
	v, refused := httpwire.DecodeBodyAs(reflect.TypeFor[holdsNullSet](), []byte(`{"s":["b","a"]}`))
	if len(refused) != 0 {
		t.Fatalf("refused %v", refusedCodes(refused))
	}
	if got := v.(holdsNullSet).S; !got.Valid || !slices.Equal(got.V, tagSet{"a", "b"}) {
		t.Errorf("decoded %+v, want the set sorted", got)
	}
}
