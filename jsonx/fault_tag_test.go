package jsonx

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// tagSeeds are the json tags of encoding/json/v2's own field tests and
// spellings at the edges of the plain grammar.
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

// Embeds with one codec method each, and one with IsZero that never holds,
// so json.Marshal writes it wherever Go reads it.
type (
	tagMarshalJSON   struct{}
	tagMarshalJSONTo struct{}
	tagAppendText    struct{}
	tagMarshalText   struct{}
	tagUnmarshalJSON struct{}
	tagUnmarshalFrom struct{}
	tagUnmarshalText struct{}
	tagZero          struct{}
)

func (tagMarshalJSON) MarshalJSON() ([]byte, error)                 { return []byte(`{}`), nil }
func (tagMarshalJSONTo) MarshalJSONTo(*jsontext.Encoder) error      { return nil }
func (tagAppendText) AppendText(b []byte) ([]byte, error)           { return b, nil }
func (tagMarshalText) MarshalText() ([]byte, error)                 { return nil, nil }
func (*tagUnmarshalJSON) UnmarshalJSON([]byte) error                { return nil }
func (*tagUnmarshalFrom) UnmarshalJSONFrom(*jsontext.Decoder) error { return nil }
func (*tagUnmarshalText) UnmarshalText([]byte) error                { return nil }
func (tagZero) IsZero() bool                                        { return false }

var (
	_ json.Marshaler             = tagMarshalJSON{}
	_ jsonv2.MarshalerTo         = tagMarshalJSONTo{}
	_ encoding.TextAppender      = tagAppendText{}
	_ encoding.TextMarshaler     = tagMarshalText{}
	_ json.Unmarshaler           = (*tagUnmarshalJSON)(nil)
	_ jsonv2.UnmarshalerFrom     = (*tagUnmarshalFrom)(nil)
	_ encoding.TextUnmarshaler   = (*tagUnmarshalText)(nil)
	_ interface{ IsZero() bool } = tagZero{}
)

// TestReadFieldMatchesGo checks readField against encoding/json for an
// unexported embed a tag names, in value and pointer form. Each row is
// checked in the direction its embed's methods, promoted to the struct, do
// not reach: a Decoder with DisallowUnknownFields refusing the member as
// unknown where the embed has an encoding method, else json.Marshal
// writing it.
func TestReadFieldMatchesGo(t *testing.T) {
	for _, v := range []any{
		&struct {
			tagInner `json:"own"`
		}{},
		&struct {
			tagMarshalJSON `json:"own"`
		}{},
		&struct {
			*tagMarshalJSON `json:"own"`
		}{tagMarshalJSON: &tagMarshalJSON{}},
		&struct {
			tagMarshalJSONTo `json:"own"`
		}{},
		&struct {
			*tagMarshalJSONTo `json:"own"`
		}{tagMarshalJSONTo: &tagMarshalJSONTo{}},
		&struct {
			tagAppendText `json:"own"`
		}{},
		&struct {
			*tagAppendText `json:"own"`
		}{tagAppendText: &tagAppendText{}},
		&struct {
			tagMarshalText `json:"own"`
		}{},
		&struct {
			*tagMarshalText `json:"own"`
		}{tagMarshalText: &tagMarshalText{}},
	} {
		t.Run(fmt.Sprintf("%T", v), func(t *testing.T) {
			dec := json.NewDecoder(strings.NewReader(`{"own":{}}`))
			dec.DisallowUnknownFields()
			err := dec.Decode(v)
			if err != nil && err.Error() != `json: unknown field "own"` {
				t.Fatalf("Decode(%T) = %v", v, err)
			}
			sf := reflect.TypeOf(v).Elem().Field(0)
			if got, want := readField(&sf), err == nil; got != want {
				t.Errorf("readField(%T) = %v, want %v (Decode gives %v)", v, got, want, err)
			}
		})
	}
	for _, v := range []any{
		struct {
			tagInner `json:"own"`
		}{},
		struct {
			*tagInner `json:"own"`
		}{tagInner: &tagInner{}},
		struct {
			tagUnmarshalJSON `json:"own"`
		}{},
		struct {
			*tagUnmarshalJSON `json:"own"`
		}{tagUnmarshalJSON: &tagUnmarshalJSON{}},
		struct {
			tagUnmarshalFrom `json:"own"`
		}{},
		struct {
			*tagUnmarshalFrom `json:"own"`
		}{tagUnmarshalFrom: &tagUnmarshalFrom{}},
		struct {
			tagUnmarshalText `json:"own"`
		}{},
		struct {
			*tagUnmarshalText `json:"own"`
		}{tagUnmarshalText: &tagUnmarshalText{}},
		struct {
			tagZero `json:"own"`
		}{},
		struct {
			tagZero `json:"own,omitzero"`
		}{},
		struct {
			*tagZero `json:"own,omitzero"`
		}{tagZero: &tagZero{}},
		struct {
			tagZero `json:"own,omitzero!x"` //nolint:staticcheck // SA5008: Go reads this malformed tag anyway, which the row pins
		}{},
		struct {
			tagZero `json:"own,omitzero,omitzero"` //nolint:staticcheck // SA5008: Go reads this malformed tag anyway, which the row pins
		}{},
		struct {
			tagZero `json:"own,case:omitzero"` //nolint:staticcheck // SA5008: Go reads this malformed tag anyway, which the row pins
		}{},
		struct {
			*tagInner `json:"own,omitzero"`
		}{tagInner: &tagInner{}},
	} {
		t.Run(fmt.Sprintf("%T", v), func(t *testing.T) {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("Marshal(%T) = %v", v, err)
			}
			sf := reflect.TypeOf(v).Field(0)
			if got, want := readField(&sf), strings.Contains(string(b), `"own"`); got != want {
				t.Errorf("readField(%T) = %v, want %v (json.Marshal gives %s)", v, got, want, b)
			}
		})
	}
}

// FuzzPlainTagNames checks each plain tag on a plain field: both decoders
// marshal it under the name the plan takes and match that name as they do
// with no tag. "-," alone is encoding/json's, which encoding/json/v2 refuses.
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
		namesMatchLikeUntagged(t, st, tag, tag == "-,")
	})
}

type (
	// TagInner is the struct FuzzPlainTagEmbeddedNames embeds.
	TagInner struct {
		N int `json:"n"`
	}
	// TagScalar is the scalar FuzzPlainTagEmbeddedNames embeds.
	TagScalar int
)

// FuzzPlainTagEmbeddedNames checks each plain tag on an embedded struct, a
// pointer to one and a scalar. A struct with no tag name has its members
// promoted; any other embedding is a member of its tag name, else of its type
// name. encoding/json/v2 refuses "-,", options with no name or ,string on a
// struct, and a scalar with no name.
func FuzzPlainTagEmbeddedNames(f *testing.F) {
	for _, tag := range tagSeeds {
		f.Add(tag)
	}
	inner := reflect.TypeFor[TagInner]()
	f.Fuzz(func(t *testing.T, tag string) {
		if !plainTag(tag) {
			return
		}
		name, _, hasOpts := strings.Cut(tag, ",")
		quoted := hasOption(tag, "string")
		for _, ft := range []reflect.Type{inner, reflect.PointerTo(inner), reflect.TypeFor[TagScalar]()} {
			base := ft
			if ft.Kind() == reflect.Pointer {
				base = ft.Elem()
			}
			st := reflect.StructOf([]reflect.StructField{
				{Name: base.Name(), Type: ft, Anonymous: true, Tag: reflect.StructTag("json:" + strconv.Quote(tag))},
			})
			v := reflect.New(st)
			field := v.Elem().Field(0)
			switch ft.Kind() {
			case reflect.Pointer:
				field.Set(reflect.New(inner))
				field.Elem().Field(0).SetInt(1)
			case reflect.Struct:
				field.Field(0).SetInt(1)
			default:
				field.SetInt(1)
			}
			isStruct := base.Kind() == reflect.Struct
			refused := tag == "-," || name == "" && (hasOpts || !isStruct) || quoted && isStruct
			planNamesMatch(t, st, v, tag, refused)
		}
	})
}

// namesMatchLikeUntagged checks that the one name the plan of st takes fills
// its field under both decoders, and that the name with one ASCII letter's
// case flipped fills it under encoding/json only, as with no tag: a plain tag
// never changes how a name matches.
func namesMatchLikeUntagged(t *testing.T, st reflect.Type, tag string, v2Refuses bool) {
	t.Helper()
	names := slices.Collect(maps.Keys(planFor(st).exact))
	if len(names) != 1 {
		return
	}
	value := "1"
	if hasOption(tag, "string") {
		value = `"1"`
	}
	fills := func(v2 bool, name string) bool {
		key, err := json.Marshal(name)
		if err != nil {
			t.Fatalf("Marshal(%q) = %v", name, err)
		}
		doc := []byte("{" + string(key) + ":" + value + "}")
		v := reflect.New(st)
		if v2 {
			err = jsonv2.Unmarshal(doc, v.Interface())
		} else {
			err = json.Unmarshal(doc, v.Interface())
		}
		if err != nil {
			t.Fatalf("Unmarshal(%s) under the tag %q = %v", doc, tag, err)
		}
		return v.Elem().Field(0).Int() == 1
	}
	if !fills(false, names[0]) || !v2Refuses && !fills(true, names[0]) {
		t.Errorf("the name %q does not fill the field tagged %q", names[0], tag)
	}
	i := strings.IndexFunc(names[0], func(r rune) bool { return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' })
	if i < 0 {
		return
	}
	flipped := []byte(names[0])
	flipped[i] ^= 'a' - 'A'
	if !fills(false, string(flipped)) {
		t.Errorf("encoding/json does not fill the field tagged %q from %q", tag, flipped)
	}
	if !v2Refuses && fills(true, string(flipped)) {
		t.Errorf("encoding/json/v2 fills the field tagged %q from %q", tag, flipped)
	}
}

// hasOption reports whether tag holds the option opt.
func hasOption(tag, opt string) bool {
	_, opts, _ := strings.Cut(tag, ",")
	return slices.Contains(strings.Split(opts, ","), opt)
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
