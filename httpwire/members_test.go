package httpwire_test

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type (
	// The tie leaves name X by its Go name: vet refuses one json tag twice.
	tieLeafB    struct{ X int }
	tieLeafC    struct{ X int }
	tieLeafE    struct{ X int }
	tieSubtreeA struct {
		tieLeafB
		tieLeafC
	}
	tieSubtreeD struct{ tieLeafE }
	// tieAcrossSubtrees has three X two embeds deep, two of them in one
	// subtree: encoding/json drops X.
	tieAcrossSubtrees struct {
		tieSubtreeA
		tieSubtreeD
		Y int `json:"y"`
	}
	deepD struct {
		X int `json:"x"`
	}
	deepC struct {
		deepD
		Z int `json:"z"`
	}
	deepA struct{ deepC }
	deepB struct{ deepC }
	// deepDiamond reaches deepC twice at one depth, which drops its z, and
	// the deepD it embeds once at the next, which keeps x.
	deepDiamond struct {
		deepA
		deepB
		ID int `json:"id"`
	}
	taggedInner struct {
		N int `json:"n"`
	}
	// taggedPrivateEmbed's tag makes its unexported embed one member.
	taggedPrivateEmbed struct {
		taggedInner `json:"inner"`
		K           int `json:"k"`
	}
	// PromotedBase is exported: encoding/json cannot allocate an embedded
	// pointer to an unexported struct.
	PromotedBase struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	// viaPointer promotes id through an embedded pointer.
	viaPointer struct {
		*PromotedBase
		Name string `json:"name"`
	}
	quotedKinds struct {
		Flag  bool    `json:"flag,string"`
		Ratio float64 `json:"ratio,string"`
		Count int     `json:"count,string"`
	}
	// yesNo is a boolean with its own text form, which ",string" leaves
	// to it.
	yesNo bool
	// digits is an integer that writes its own text and has no unmarshaler,
	// so encoding/json reads it quoted under ",string" but writes its text.
	digits int
	// readsText is a string that reads its own text and has no marshaler,
	// so encoding/json writes it quoted under ",string" but reads its text.
	readsText string
	// quotedOthers has the ",string" members that are no plain boolean or
	// number: a json.Number, a text-coded boolean, an integer with only a
	// marshaler and strings.
	quotedOthers struct {
		Num    json.Number `json:"num,string"`
		Bare   json.Number `json:"bare"`
		Word   yesNo       `json:"word,string"`
		Digits digits      `json:"digits,string"`
		Text   string      `json:"text,string"`
		Ptr    *string     `json:"ptr,string"`
	}
	embedChild struct {
		A int `json:"a"`
	}
	// embedOption flattens a named struct field by the embed option.
	embedOption struct {
		Child embedChild `json:",embed"`
		B     int        `json:"b"`
	}
)

func (d digits) MarshalText() ([]byte, error) { return strconv.AppendInt(nil, int64(d), 10), nil }

func (r *readsText) UnmarshalText(b []byte) error {
	*r = readsText(b)
	return nil
}

func (y yesNo) MarshalText() ([]byte, error) {
	if y {
		return []byte("yes"), nil
	}
	return []byte("no"), nil
}

func (y *yesNo) UnmarshalText(b []byte) error {
	switch string(b) {
	case "yes", "no":
		*y = string(b) == "yes"
		return nil
	default:
		return errors.New("not yes or no")
	}
}

// JSONMembers answers exactly the keys encoding/json writes for a value
// with every embed set, so the binder reads the members Go clients send.
func TestJSONMembersAreTheKeysEncodingJSONWrites(t *testing.T) {
	for name, v := range map[string]any{
		"a tie across subtrees":     tieAcrossSubtrees{},
		"a deep diamond":            deepDiamond{},
		"a tagged unexported embed": taggedPrivateEmbed{taggedInner: taggedInner{N: 1}, K: 2},
		"an embedded pointer":       viaPointer{PromotedBase: &PromotedBase{ID: 1, Name: "a"}, Name: "b"},
		"the embed option":          embedOption{Child: embedChild{A: 1}, B: 2},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(b, &keys); err != nil {
				t.Fatal(err)
			}
			got := slices.Sorted(maps.Keys(httpwire.JSONMembers(reflect.TypeOf(v))))
			if want := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) {
				t.Errorf("JSONMembers = %v, want the keys %s writes, %v", got, b, want)
			}
		})
	}
}

// The binder reads what encoding/json writes for each selection fixture.
func TestTheBinderReadsWhatEncodingJSONWrites(t *testing.T) {
	for name, v := range map[string]any{
		"a tie across subtrees":     tieAcrossSubtrees{},
		"a deep diamond":            deepDiamond{},
		"a tagged unexported embed": taggedPrivateEmbed{taggedInner: taggedInner{N: 1}, K: 2},
		"an embedded pointer":       viaPointer{PromotedBase: &PromotedBase{ID: 1, Name: "a"}, Name: "b"},
		"every quoted kind":         quotedKinds{Flag: true, Ratio: 1.25, Count: 3},
		"other quoted members":      quotedOthers{Num: "1.25", Bare: "7", Word: true, Digits: 42, Text: "null", Ptr: new("x")},
		"the embed option":          embedOption{Child: embedChild{A: 1}, B: 2},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if refused := httpwire.CheckBodyAs(reflect.TypeOf(v), b); len(refused) != 0 {
				t.Errorf("the binder refused %s: %v", b, refused)
			}
		})
	}
}

// A ",string" boolean, number or integer crosses inside a JSON string, as
// encoding/json reads it; its bare value, a quoted null and a quoted word
// are refused.
func TestTheBinderReadsEveryQuotedKind(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string // path=code, sorted
	}{
		"a quoted exponent":          {`{"flag":"false","ratio":"1e2","count":"-3"}`, nil},
		"bare values":                {`{"flag":true,"ratio":1.25,"count":3}`, []string{"count=malformed", "flag=malformed", "ratio=malformed"}},
		"a quoted null":              {`{"flag":"null","ratio":"null","count":"3"}`, []string{"flag=malformed", "ratio=malformed"}},
		"a quoted word for a number": {`{"flag":"yes","ratio":"many","count":"3"}`, []string{"flag=malformed", "ratio=malformed"}},
		"spaces inside the quotes":   {`{"flag":" true","ratio":"1.5 ","count":"3 "}`, []string{"count=malformed", "flag=malformed", "ratio=malformed"}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, f := range httpwire.CheckBodyAs(reflect.TypeFor[quotedKinds](), []byte(tc.body)) {
				got = append(got, f.Path+"="+string(f.Code))
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("refused %v, want %v", got, tc.want)
			}
		})
	}
}

// A json.Number crosses as a JSON number and, under ",string", as a quoted
// one; a ",string" text-coded
// boolean crosses as its own text, and a string as a quoted JSON string
// literal,
// so a quoted null, which encoding/json reads as the empty string or a nil
// pointer, is refused.
func TestTheBinderReadsOtherQuotedMembers(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string // path=code, sorted
	}{
		"quoted text":          {`{"bare":1,"num":"-2e3","word":"no","digits":"1","text":"\"null\"","ptr":"\"\""}`, nil},
		"a bare number":        {`{"bare":1,"num":1.25,"word":"yes","digits":"1","text":"\"a\"","ptr":"\"b\""}`, []string{"num=malformed"}},
		"a quoted word":        {`{"bare":1,"num":"many","word":"yes","digits":"1","text":"\"a\"","ptr":"\"b\""}`, []string{"num=malformed"}},
		"quoted nulls":         {`{"bare":1,"num":"1","word":"yes","digits":"1","text":"null","ptr":"null"}`, []string{"ptr=malformed", "text=malformed"}},
		"a text form quoted":   {`{"bare":1,"num":"1","word":"\"yes\"","digits":"1","text":"\"a\"","ptr":"\"b\""}`, []string{"word=malformed"}},
		"a quoted bare number": {`{"bare":"1","num":"1","word":"yes","digits":"1","text":"\"a\"","ptr":"\"b\""}`, []string{"bare=malformed"}},
		"two string literals":  {`{"bare":1,"num":"1","word":"yes","digits":"1","text":"\"a\" \"b\"","ptr":"\"b\""}`, []string{"text=malformed"}},
		"a padded number":      {`{"bare":1,"num":"1 ","word":"yes","digits":"1","text":"\"a\"","ptr":"\"b\""}`, []string{"num=malformed"}},
		"a bare text form":     {`{"bare":1,"num":"1","word":true,"digits":"1","text":"\"a\"","ptr":"\"b\""}`, []string{"word=malformed"}},
		"bare digits":          {`{"bare":1,"num":"1","word":"yes","digits":42,"text":"\"a\"","ptr":"\"b\""}`, []string{"digits=malformed"}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, f := range httpwire.CheckBodyAs(reflect.TypeFor[quotedOthers](), []byte(tc.body)) {
				got = append(got, f.Path+"="+string(f.Code))
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("refused %v, want %v", got, tc.want)
			}
		})
	}
}

type (
	hiddenInner struct {
		A int `json:"a"`
	}
	// taggedPrivatePointer is a member encoding/json writes but panics
	// decoding, since it cannot allocate the unexported pointer.
	taggedPrivatePointer struct {
		*hiddenInner `json:"inner"`
	}
	// embedFallback is a map the embed option marks, which the default Go
	// 1.27 build reads as the struct's unknown members and classic
	// encoding/json as one member.
	embedFallback struct {
		Rest map[string]int `json:",embed"`
	}
	// hiddenFallback's tagged Known wins the name Rest, which hides the map
	// from the members while the default build still writes its entries.
	hiddenFallback struct {
		Rest  map[string]int `json:",embed"`
		Known int            `json:"Rest"`
	}
	// selfDecoded decodes itself, allocating its unexported embed.
	selfDecoded struct {
		*hiddenInner `json:"inner"`
	}
)

func (s *selfDecoded) UnmarshalJSON(b []byte) error {
	var in struct {
		Inner hiddenInner `json:"inner"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	s.hiddenInner = &in.Inner
	return nil
}

// Derive refuses a request type with a member encoding/json cannot read
// back as it writes it, and an answer type with a field encoding/json
// writes two ways; a request's tagged unexported pointer embed, which
// decoding cannot allocate, is no answer's problem.
func TestDeriveRefusesAMemberEncodingJSONCannotReadBack(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string
		// inAnswer: the answer check writes the shape two ways too; it
		// decodes no answer into its Go type, so an embed only decoding
		// cannot allocate is taken there.
		inAnswer bool
	}{
		"a tagged unexported pointer embed": {reflect.TypeFor[taggedPrivatePointer](), `member "inner"`, false},
		"a map under the embed option":      {reflect.TypeFor[embedFallback](), "field Rest", true},
		"a map the winning member hides":    {reflect.TypeFor[hiddenFallback](), "field Rest", true},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "settings.save").Request = tc.typ
			if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Derive = %v, want %s refused in a request", err, tc.want)
			}
			tb = fixtureTable(t)
			row(tb, "job.get").Response = tc.typ
			_, err := httpwire.Derive(described(tb), guardCodes)
			if refused := err != nil && strings.Contains(err.Error(), tc.want); refused != tc.inAnswer {
				t.Errorf("Derive = %v, want %s refused in an answer: %v", err, tc.want, tc.inAnswer)
			}
		})
	}
}

// Derive leaves a type that decodes itself to its decoder, which can
// allocate its unexported embed.
func TestDeriveTakesATypeThatAllocatesItsOwnEmbed(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "settings.save").Request = reflect.TypeFor[selfDecoded]()
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want a type that decodes itself taken", err)
	}
}

// A member an embedded pointer promotes is required in a request, so a
// handler never meets the embed nil, and may be absent from an answer, which
// a nil embed leaves without it.
func TestAMemberAnEmbeddedPointerPromotes(t *testing.T) {
	answer, err := json.Marshal(viaPointer{Name: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if refused := httpwire.CheckAnswerAs(reflect.TypeFor[viaPointer](), answer); len(refused) != 0 {
		t.Errorf("the answer %s was refused: %v", answer, refused)
	}
	refused := httpwire.CheckBodyAs(reflect.TypeFor[viaPointer](), answer)
	if len(refused) != 1 || refused[0].Path != "id" || refused[0].Code != "required" {
		t.Errorf("the request %s was refused %v, want id required", answer, refused)
	}
}

// memberFacts has one field per fact JSONMembers reads from a field.
type memberFacts struct {
	Plain   string          `json:"plain"`
	Omit    []int           `json:"omit,omitempty"`
	Box     struct{ A int } `json:"box,omitempty"` //nolint:modernize // the fixture pins that omitempty never omits a struct
	Zero    struct{ A int } `json:"zero,omitzero"`
	NoArray [0]int          `json:"no_array,omitempty"`
	Array   [2]int          `json:"array,omitempty"`
	Count   *int            `json:"count,string"`
	Tags    []string        `json:"tags,string"` //nolint:staticcheck // the fixture pins that ,string does not apply to a slice
	Word    yesNo           `json:"word,string"`
	Digits  digits          `json:"digits,string"`
	Reads   readsText       `json:"reads,string"`
	*PromotedBase
}

// textBoth is the codecs of a type that writes and reads its own text.
var textBoth = httpwire.JSONCodecs{Read: httpwire.CodecText, Write: httpwire.CodecText}

// JSONMembers reads each member's facts from its field: its path, its omit
// option where it applies, its ",string" option and whether it applies, a
// pointer and an embedded pointer promoting it.
func TestJSONMembersReadEachField(t *testing.T) {
	want := map[string]httpwire.JSONMember{
		"plain":    {Name: "plain", Path: []int{0}, Tagged: true},
		"omit":     {Name: "omit", Path: []int{1}, Tagged: true, Omittable: true},
		"box":      {Name: "box", Path: []int{2}, Tagged: true},
		"zero":     {Name: "zero", Path: []int{3}, Tagged: true, Omittable: true},
		"no_array": {Name: "no_array", Path: []int{4}, Tagged: true, Omittable: true},
		"array":    {Name: "array", Path: []int{5}, Tagged: true},
		"count":    {Name: "count", Path: []int{6}, Tagged: true, StringOption: true, Quotable: true, Pointer: true},
		"tags":     {Name: "tags", Path: []int{7}, Tagged: true, StringOption: true},
		"word":     {Name: "word", Path: []int{8}, Tagged: true, StringOption: true, Quotable: true, Codecs: textBoth},
		"digits":   {Name: "digits", Path: []int{9}, Tagged: true, StringOption: true, Quotable: true, Codecs: httpwire.JSONCodecs{Write: httpwire.CodecText}},
		"reads":    {Name: "reads", Path: []int{10}, Tagged: true, StringOption: true, Quotable: true, Codecs: httpwire.JSONCodecs{Read: httpwire.CodecText}},
		"id":       {Name: "id", Path: []int{11, 0}, Tagged: true, ViaPointer: true},
		"name":     {Name: "name", Path: []int{11, 1}, Tagged: true, ViaPointer: true},
	}
	got := httpwire.JSONMembers(reflect.TypeFor[memberFacts]())
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSONMembers =\n%+v\nwant\n%+v", got, want)
	}
	for name, tc := range map[string]struct{ request, answer bool }{
		"plain": {false, false}, "omit": {true, true}, "count": {true, false}, "id": {false, true},
	} {
		if m := got[name]; m.RequestOptional() != tc.request || m.AnswerOptional() != tc.answer {
			t.Errorf("%s: RequestOptional %v, AnswerOptional %v, want %v, %v", name, m.RequestOptional(), m.AnswerOptional(), tc.request, tc.answer)
		}
	}
	for name, tc := range map[string]struct{ read, write bool }{
		"count": {true, true}, "tags": {false, false}, "word": {false, false}, "digits": {true, false}, "reads": {false, true},
	} {
		if m := got[name]; m.QuotedOn(httpwire.SideRead) != tc.read || m.QuotedOn(httpwire.SideWrite) != tc.write {
			t.Errorf("%s: QuotedOn read %v, write %v, want %v, %v", name, m.QuotedOn(httpwire.SideRead), m.QuotedOn(httpwire.SideWrite), tc.read, tc.write)
		}
	}
	if httpwire.JSONMembers(reflect.TypeFor[int]()) != nil {
		t.Error("JSONMembers answered members for an int")
	}
}

// ClassifyJSON needs an address where the preferred writer is on the
// pointer alone, whichever kind the value's own writer has.
func TestClassifyJSONNeedsAnAddressWhereTheWritersDiffer(t *testing.T) {
	for name, tc := range map[string]struct {
		onValue, onPointer []httpwire.JSONMethod
		write              httpwire.Codec
		needsAddress       bool
	}{
		"one value writer":                          {[]httpwire.JSONMethod{httpwire.MethodMarshalJSON}, nil, httpwire.CodecJSON, false},
		"a pointer writer alone":                    {nil, []httpwire.JSONMethod{httpwire.MethodMarshalText}, httpwire.CodecText, true},
		"a pointer stream beside a value writer":    {[]httpwire.JSONMethod{httpwire.MethodMarshalJSON}, []httpwire.JSONMethod{httpwire.MethodMarshalJSONTo}, httpwire.CodecJSON, true},
		"a pointer appender beside a value text":    {[]httpwire.JSONMethod{httpwire.MethodMarshalText}, []httpwire.JSONMethod{httpwire.MethodAppendText}, httpwire.CodecText, true},
		"a value stream beside a pointer writer":    {[]httpwire.JSONMethod{httpwire.MethodMarshalJSONTo}, []httpwire.JSONMethod{httpwire.MethodMarshalJSON}, httpwire.CodecJSON, false},
		"a pointer text beside a value JSON writer": {[]httpwire.JSONMethod{httpwire.MethodMarshalJSON}, []httpwire.JSONMethod{httpwire.MethodMarshalText}, httpwire.CodecJSON, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := httpwire.ClassifyJSON("example.com/p", "T", func(m httpwire.JSONMethod) (onValue, onPointer bool) {
				onValue = slices.Contains(tc.onValue, m)
				return onValue, onValue || slices.Contains(tc.onPointer, m)
			})
			if c.Write != tc.write || c.WriteNeedsAddress != tc.needsAddress {
				t.Errorf("ClassifyJSON = write %v, needs an address %v; want %v, %v", c.Write, c.WriteNeedsAddress, tc.write, tc.needsAddress)
			}
		})
	}
}

// SelectJSON reads the fields of any handle a caller names its structs by,
// and lists the names it drops.
func TestSelectJSONTakesAnyHandle(t *testing.T) {
	structs := map[string][]httpwire.JSONField[string]{
		"root": {
			{Name: "A", Exported: true, Embedded: true, Kind: reflect.Struct, Struct: "a"},
			{Name: "B", Exported: true, Embedded: true, Kind: reflect.Pointer, Elem: reflect.Struct, Struct: "b"},
			{Name: "Y", Tag: `json:"y,omitempty"`, Exported: true, Kind: reflect.Int},
			{Name: "C", Tag: `json:",embed"`, Exported: true, Kind: reflect.Struct, Struct: "c"},
			{Name: "D", Tag: `json:"d"`, Exported: true, Kind: reflect.Struct, Struct: "c"},
		},
		"a": {{Name: "X", Exported: true, Kind: reflect.Int}, {Name: "W", Exported: true, Kind: reflect.Bool}},
		"b": {{Name: "X", Exported: true, Kind: reflect.Int}},
		"c": {{Name: "V", Tag: `json:"v,string"`, Exported: true, Kind: reflect.Bool, Codecs: textBoth}},
	}
	members, ambiguous := httpwire.SelectJSON("root", func(s string) []httpwire.JSONField[string] { return structs[s] })
	want := []httpwire.JSONMember{
		{Name: "W", Path: []int{0, 1}},
		{Name: "y", Path: []int{2}, Tagged: true, Omittable: true},
		{Name: "v", Path: []int{3, 0}, Tagged: true, StringOption: true, Quotable: true, Codecs: textBoth},
		{Name: "d", Path: []int{4}, Tagged: true},
	}
	if !reflect.DeepEqual(members, want) || !slices.Equal(ambiguous, []string{"X"}) {
		t.Errorf("SelectJSON = %+v, %v, want %+v, [X]", members, ambiguous, want)
	}
}
