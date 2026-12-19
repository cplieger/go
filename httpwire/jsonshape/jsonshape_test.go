package jsonshape

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

type (
	// PromotedBase is exported: encoding/json cannot allocate an embedded
	// pointer to an unexported struct.
	PromotedBase struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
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
	// memberFacts has one field per fact Members reads from a field.
	memberFacts struct {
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

// textBoth is the codecs of a type that writes and reads its own text.
var textBoth = Codecs{Read: CodecText, Write: CodecText}

// Members reads each member's facts from its field: its path, its omit
// option where it applies, its ",string" option and whether it applies, a
// pointer and an embedded pointer promoting it.
func TestMembersReadEachField(t *testing.T) {
	want := map[string]Member{
		"plain":    {Name: "plain", Path: []int{0}, Tagged: true},
		"omit":     {Name: "omit", Path: []int{1}, Tagged: true, Omittable: true},
		"box":      {Name: "box", Path: []int{2}, Tagged: true},
		"zero":     {Name: "zero", Path: []int{3}, Tagged: true, Omittable: true},
		"no_array": {Name: "no_array", Path: []int{4}, Tagged: true, Omittable: true},
		"array":    {Name: "array", Path: []int{5}, Tagged: true},
		"count":    {Name: "count", Path: []int{6}, Tagged: true, StringOption: true, quotable: true, Pointer: true},
		"tags":     {Name: "tags", Path: []int{7}, Tagged: true, StringOption: true},
		"word":     {Name: "word", Path: []int{8}, Tagged: true, StringOption: true, quotable: true, codecs: textBoth},
		"digits":   {Name: "digits", Path: []int{9}, Tagged: true, StringOption: true, quotable: true, codecs: Codecs{Write: CodecText}},
		"reads":    {Name: "reads", Path: []int{10}, Tagged: true, StringOption: true, quotable: true, codecs: Codecs{Read: CodecText}},
		"id":       {Name: "id", Path: []int{11, 0}, Tagged: true, ViaPointer: true},
		"name":     {Name: "name", Path: []int{11, 1}, Tagged: true, ViaPointer: true},
	}
	got := Members(reflect.TypeFor[memberFacts]())
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Members =\n%+v\nwant\n%+v", got, want)
	}
	for name, want := range map[string]bool{"plain": false, "omit": true, "count": false, "id": true} {
		if m := got[name]; m.MayOmitOnWrite() != want {
			t.Errorf("%s: MayOmitOnWrite %v, want %v", name, m.MayOmitOnWrite(), want)
		}
	}
	for name, tc := range map[string]struct{ read, write bool }{
		"count": {true, true}, "tags": {false, false}, "word": {false, false}, "digits": {true, false}, "reads": {false, true},
	} {
		if m := got[name]; m.QuotedOn(SideRead) != tc.read || m.QuotedOn(SideWrite) != tc.write {
			t.Errorf("%s: QuotedOn read %v, write %v, want %v, %v", name, m.QuotedOn(SideRead), m.QuotedOn(SideWrite), tc.read, tc.write)
		}
	}
	if Members(reflect.TypeFor[int]()) != nil {
		t.Error("Members answered members for an int")
	}
}

// Classify needs an address where the preferred writer is on the pointer
// alone, whichever kind the value's own writer has.
func TestClassifyNeedsAnAddressWhereTheWritersDiffer(t *testing.T) {
	for name, tc := range map[string]struct {
		onValue, onPointer []Method
		write              Codec
		needsAddress       bool
	}{
		"one value writer":                          {[]Method{MethodMarshalJSON}, nil, CodecJSON, false},
		"a pointer writer alone":                    {nil, []Method{MethodMarshalText}, CodecText, true},
		"a pointer stream beside a value writer":    {[]Method{MethodMarshalJSON}, []Method{MethodMarshalJSONTo}, CodecJSON, true},
		"a pointer appender beside a value text":    {[]Method{MethodMarshalText}, []Method{MethodAppendText}, CodecText, true},
		"a value stream beside a pointer writer":    {[]Method{MethodMarshalJSONTo}, []Method{MethodMarshalJSON}, CodecJSON, false},
		"a pointer text beside a value JSON writer": {[]Method{MethodMarshalJSON}, []Method{MethodMarshalText}, CodecJSON, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := Classify("example.com/p", "T", func(m Method) (onValue, onPointer bool) {
				onValue = slices.Contains(tc.onValue, m)
				return onValue, onValue || slices.Contains(tc.onPointer, m)
			})
			if c.Write != tc.write || c.WriteNeedsAddress != tc.needsAddress {
				t.Errorf("Classify = write %v, needs an address %v; want %v, %v", c.Write, c.WriteNeedsAddress, tc.write, tc.needsAddress)
			}
		})
	}
}

// PlanKey names the text method a key crosses through on each side:
// UnmarshalText for a name read where the type has it, AppendText before
// MarshalText for a text name written, and none for a string or a decimal
// written as itself.
func TestPlanKeyNamesTheMethodAKeyCrossesThrough(t *testing.T) {
	has := func(on ...Method) func(Method) (bool, bool) {
		return func(m Method) (bool, bool) {
			v := slices.Contains(on, m)
			return v, v
		}
	}
	text := []Method{MethodMarshalText, MethodUnmarshalText}
	for name, tc := range map[string]struct {
		has  func(Method) (bool, bool)
		want KeyPlan
		kind reflect.Kind
		side Side
	}{
		"a string read":                {has(), KeyPlan{Form: KeyLiteral}, reflect.String, SideRead},
		"a string with a reader, read": {has(MethodUnmarshalText), KeyPlan{Form: KeyLiteral, Method: MethodUnmarshalText}, reflect.String, SideRead},
		"a string with text, written":  {has(text...), KeyPlan{Form: KeyLiteral}, reflect.String, SideWrite},
		"a text key read":              {has(text...), KeyPlan{Form: KeyText, Method: MethodUnmarshalText}, reflect.Struct, SideRead},
		"a text key written":           {has(text...), KeyPlan{Form: KeyText, Method: MethodMarshalText}, reflect.Struct, SideWrite},
		"an appender written":          {has(append(text, MethodAppendText)...), KeyPlan{Form: KeyText, Method: MethodAppendText}, reflect.Struct, SideWrite},
		"a decimal read":               {has(), KeyPlan{Form: KeyDecimal}, reflect.Int, SideRead},
		"a decimal written":            {has(), KeyPlan{Form: KeyDecimal}, reflect.Uint8, SideWrite},
	} {
		if got, why := PlanKey(tc.kind, false, tc.side, tc.has); got != tc.want || why != "" {
			t.Errorf("%s: PlanKey = %+v %q, want %+v", name, got, why, tc.want)
		}
	}
}

// Select reads the fields of any handle a caller names its structs by, and
// lists the names it drops.
func TestSelectTakesAnyHandle(t *testing.T) {
	structs := map[string][]Field[string]{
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
	members, ambiguous := Select("root", func(s string) []Field[string] { return structs[s] })
	want := []Member{
		{Name: "W", Path: []int{0, 1}},
		{Name: "y", Path: []int{2}, Tagged: true, Omittable: true},
		{Name: "v", Path: []int{3, 0}, Tagged: true, StringOption: true, quotable: true, codecs: textBoth},
		{Name: "d", Path: []int{4}, Tagged: true},
	}
	if !reflect.DeepEqual(members, want) || !slices.Equal(ambiguous, []string{"X"}) {
		t.Errorf("Select = %+v, %v, want %+v, [X]", members, ambiguous, want)
	}
}
