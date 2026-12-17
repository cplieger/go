package jsonx

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// tagSeeds are the json tags of encoding/json/v2's own field tests and the
// spellings Fault's reviews found.
var tagSeeds = []string{
	"", "-", "-,", "A", "Hello", "same", "json_name", "0123456789",
	"ABCDEFGHIJKLMOPQRSTUVWXYZ", "abcdefghijklmnopqrstuvwxyz_", "Ελλάδα", "世界",
	"$%-/", "text/html%", "!#$%&()*+-./:;<=>?@[]^_{|}~ ", ",", `,,,,"",,embed,,,,,`,
	",embed", ",embed,omitempty", ",embed,whoknows,string", "json_name_nocase,case:ignore",
	",case", ",case:ignore", ",case:strict", ",case:unknown", ",case:'ignore'",
	",case:ignore,case:strict", ",omitzero", ",omitempty", ",string",
	",omitzero,omitempty", ",format=fizzbuzz", ",format:fizzbuzz",
	",format:'2006-01-02'", ",format:'2006-01-02", ",format:alpha,ordered",
	",case:ignore,embed,omitzero,omitempty,string,format:format",
	",CASE:IGNORE,INLINE,UNKNOWN,OMITZERO,OMITEMPTY,STRING,FORMAT:FORMAT",
	", case:ignore , embed , omitzero , omitempty , string , format:format ",
	`"`, ",embed!", ",format:'x'embed", "items,case:strict", "a.k", "a.n", "ab",
	"-,omitempty", "a,omitempty,omitempty", "a,", "'a'", "x\xff",
}

func TestPlainTagGrammar(t *testing.T) {
	plain := []string{
		"", "-", "-,", "a", "a b", "a.b", "Ελλάδα", "-,omitempty", ",omitempty",
		"a,omitzero,string,omitempty", "!#$%&()*+-./:;<=>?@[]^_{|}~ ",
	}
	opaque := []string{
		",embed", ",embed!", ",format:'x'embed", ",format:RFC3339", ",case:ignore",
		"a,case:strict", ",inline", ",unknown", ",nocase", ",strictcase", "a,", ",",
		",,", "--,", "-,,", ",omitempty,", "a,omitempty,omitempty", "a,Omitempty",
		"a, omitempty", "'a'", "a'b", `a"b`, `a\b`, "a`b", "x\xff",
	}
	for _, tag := range plain {
		if !plainTag(tag) {
			t.Errorf("plainTag(%q) = false, want true", tag)
		}
	}
	for _, tag := range opaque {
		if plainTag(tag) {
			t.Errorf("plainTag(%q) = true, want false", tag)
		}
	}
}

type (
	tagInner  struct{ N int }
	tagScalar int
)

// TestUnfollowedTagsReadFields: an unexported embedded struct counts, since
// encoding/json fills it; an unexported embedded scalar does not.
func TestUnfollowedTagsReadFields(t *testing.T) {
	cases := []struct {
		t    reflect.Type
		want bool
	}{
		{reflect.TypeFor[struct {
			tagInner `json:"x,case:strict"`
		}](), true},
		{reflect.TypeFor[struct {
			*tagInner `json:"x,case:strict"`
		}](), true},
		{reflect.TypeFor[struct {
			tagScalar `json:",embed"`
			N         int `json:"n"`
		}](), false},
		{reflect.TypeFor[struct {
			N int `json:"-"`
		}](), false},
	}
	for _, c := range cases {
		if got := unfollowedTags(c.t); got != c.want {
			t.Errorf("unfollowedTags(%v) = %v, want %v", c.t, got, c.want)
		}
	}
}

// FuzzPlainTagNames checks each plain tag on a plain field against
// encoding/json/v2: it marshals with no tag error, under the name the plan
// takes, as encoding/json does. "-," alone is encoding/json's, which
// encoding/json/v2 refuses.
func FuzzPlainTagNames(f *testing.F) {
	for _, tag := range tagSeeds {
		f.Add(tag)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		if !plainTag(tag) {
			return
		}
		st := reflect.StructOf([]reflect.StructField{
			{Name: "F", Type: reflect.TypeFor[int](), Tag: reflect.StructTag("json:" + strconv.Quote(tag))},
		})
		v := reflect.New(st)
		v.Elem().Field(0).SetInt(1)
		planNamesMatch(t, st, v, tag, tag == "-,")
	})
}

// TagInner is the struct FuzzPlainTagEmbeddedNames embeds.
type TagInner struct {
	N int `json:"n"`
}

// FuzzPlainTagEmbeddedNames checks each plain tag on an embedded struct: with
// no name its members are promoted, and with one it is a member of that name.
// encoding/json/v2 refuses options on an embedding with no name, and "-,".
func FuzzPlainTagEmbeddedNames(f *testing.F) {
	for _, tag := range tagSeeds {
		f.Add(tag)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		if !plainTag(tag) {
			return
		}
		st := reflect.StructOf([]reflect.StructField{
			{Name: "TagInner", Type: reflect.TypeFor[TagInner](), Anonymous: true, Tag: reflect.StructTag("json:" + strconv.Quote(tag))},
		})
		v := reflect.New(st)
		v.Elem().Field(0).Field(0).SetInt(1)
		name, _, hasOpts := strings.Cut(tag, ",")
		planNamesMatch(t, st, v, tag, tag == "-," || (name == "" && hasOpts))
	})
}

// planNamesMatch checks that the plan of st, whose one field carries tag, is
// not vague and takes the member names encoding/json marshals v under, and
// encoding/json/v2 too unless it refuses the tag.
func planNamesMatch(t *testing.T, st reflect.Type, v reflect.Value, tag string, v2Refuses bool) {
	t.Helper()
	p := planFor(st)
	if p.vague {
		t.Fatalf("the plan of a struct tagged %q is vague", tag)
	}
	want := slices.Sorted(maps.Keys(p.exact))
	b, err := json.Marshal(v.Interface())
	if got := memberNames(t, b, err); !slices.Equal(got, want) {
		t.Errorf("encoding/json names %q under the tag %q, the plan %q", got, tag, want)
	}
	b, err = jsonv2.Marshal(v.Interface())
	if v2Refuses {
		if err == nil {
			t.Errorf("encoding/json/v2 took the tag %q", tag)
		}
		return
	}
	if got := memberNames(t, b, err); !slices.Equal(got, want) {
		t.Errorf("encoding/json/v2 names %q under the tag %q, the plan %q", got, tag, want)
	}
}

func memberNames(t *testing.T, b []byte, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	var m map[string]jsontext.Value
	if uerr := jsonv2.Unmarshal(b, &m); uerr != nil {
		t.Fatalf("Unmarshal(%s) = %v", b, uerr)
	}
	return slices.Sorted(maps.Keys(m))
}
