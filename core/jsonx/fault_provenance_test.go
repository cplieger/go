package jsonx_test

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/jsonx"
)

// Destinations for the provenance rule: Fault places a refusal only when
// nothing on the document's way to it decoded itself.
type (
	provHost struct {
		Egress struct {
			Allow []struct {
				To string `json:"to"`
			} `json:"allow"`
		} `json:"egress"`
	}
	provHosts struct {
		Hosts map[string]provHost `json:"hosts"`
	}
	provProfile struct {
		Mounts []string `json:"mounts"`
	}
	provProfiles struct {
		Profiles map[string]provProfile `json:"profiles"`
	}
	provIntLists struct {
		M map[int][]int `json:"m"`
	}
	// provCounts, provInner, provBlob and provFloat each decode themselves,
	// so a refusal inside one is relative to the value it decodes, which
	// encoding/json still labels with the outer root.
	provCounts struct {
		Counts map[string]int `json:"counts"`
	}
	provBeside struct {
		Counts map[string]int `json:"counts"`
		Own    provCounts     `json:"own"`
	}
	provInner struct {
		N int `json:"n"`
	}
	provMember struct {
		Own provInner `json:"own"`
		N   int       `json:"n"`
	}
	provBlob struct {
		Blob []byte `json:"blob"`
	}
	provBlobs struct {
		Blob []byte   `json:"blob"`
		Own  provBlob `json:"own"`
	}
	provFloat struct {
		A float64 `json:"a"`
	}
	provAny struct {
		A   any       `json:"a"`
		Own provFloat `json:"own"`
	}
	provPlainN struct {
		N int `json:"n"`
	}
	provNamedN struct{ V provPlainN }
	provByName struct {
		M map[string]provNamedN `json:"m"`
	}
	provPlainDoc struct {
		At    time.Time    `json:"at"`
		Items []provPlainN `json:"items"`
	}
	// provMixed holds an interface and a type that decodes itself, so a
	// document reaching Own runs a method and one reaching only the rest
	// does not.
	provMixed struct {
		Any   any            `json:"any"`
		At    *time.Time     `json:"at"`
		Raw   jsontext.Value `json:"raw"`
		Str   fmt.Stringer   `json:"str"`
		Strs  []fmt.Stringer `json:"strs"`
		Own   provInner      `json:"own"`
		Items []provPlainN   `json:"items"`
	}
	provKey   string
	provByKey struct {
		M map[provKey]int `json:"m"`
	}
	provNumber struct {
		Num json.Number `json:"num"`
	}
	// encoding/json fills provEmbedded's X.Own under "own" through a tag
	// option the plan does not follow, and provFolded holds two names one
	// member folds to, so the walk cannot say which field a member fills.
	provWrap struct {
		Own provNamedN `json:"own"`
	}
	provEmbedded struct {
		N string   `json:"n"`
		X provWrap `json:",embed"`
	}
	provFolded struct {
		Ab provNamedN `json:"Ab"`
		AB string     `json:"AB"`
		N  string     `json:"n"`
	}
	provWhole struct {
		List []provInner `json:"list"`
	}
	// Go drops provDropped's tagged embed, whose type has a method it
	// cannot call on an unexported field, so "own" fills the promoted
	// ProvOwn.Own, which the embed would hide.
	provHidden struct{ N int }
	ProvOwn    struct {
		Own provNamedN `json:"own"`
	}
	provDropped struct {
		provHidden `json:"own"`
		ProvOwn
		N string `json:"n"`
	}
	// Go drops the same embed through a pointer, and one whose type has
	// IsZero under omitzero.
	provDroppedPtr struct {
		*provHidden `json:"own"`
		ProvOwn
		N string `json:"n"`
	}
	provZero        struct{ N int }
	provDroppedZero struct {
		provZero `json:"own,omitzero"`
		ProvOwn
		N string `json:"n"`
	}
	// provArr's array has no room, so its elements are skipped unread;
	// provArrFull's last element is still filled.
	provArr struct {
		Arr   [0]provInner `json:"arr"`
		Items []provPlainN `json:"items"`
	}
	provArrFull struct {
		N   string        `json:"n"`
		Arr [1]provNamedN `json:"arr"`
	}
	// provWrapsV2 wraps a v2 semantic error whose pointer is relative to its
	// own value.
	provWrapsV2 struct{ N int }
	provOuterV2 struct {
		N   int         `json:"n"`
		Own provWrapsV2 `json:"own"`
	}
	// provCaseIgnore's tag is not plain, and nothing it holds decodes
	// itself.
	provCaseIgnore struct {
		N int `json:"n,case:ignore"`
	}
)

func (k *provKey) UnmarshalText(b []byte) error { *k = provKey(b); return nil }

func (provHidden) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

func (provZero) IsZero() bool { return false }

func (d *provWrapsV2) UnmarshalJSON(b []byte) error {
	if err := jsonv2.Unmarshal(b, (*struct {
		N int `json:"n"`
	})(d)); err != nil {
		return fmt.Errorf("own: %w", err)
	}
	return nil
}

// The literals write every field and the assertions name every decode
// method: deadset keeps a field reflection reads only where the program
// writes it, and a method only where it can see a caller
// (github.com/cplieger/deadset-go docs/encoding-reflection.md).
var (
	_ encoding.TextUnmarshaler   = (*provKey)(nil)
	_ json.Unmarshaler           = (*provCounts)(nil)
	_ json.Unmarshaler           = (*provBlob)(nil)
	_ json.Unmarshaler           = (*provFloat)(nil)
	_ json.Unmarshaler           = (*provNamedN)(nil)
	_ json.Unmarshaler           = (*provWrapsV2)(nil)
	_ json.Marshaler             = provHidden{}
	_ interface{ IsZero() bool } = provZero{}
	_                            = provDropped{provHidden: provHidden{N: 0}, ProvOwn: ProvOwn{}, N: ""}
	_                            = provDroppedPtr{provHidden: nil, ProvOwn: ProvOwn{}, N: ""}
	_                            = provDroppedZero{provZero: provZero{N: 0}, ProvOwn: ProvOwn{}, N: ""}
	_                            = ProvOwn{Own: provNamedN{V: provPlainN{N: 0}}}
	_                            = provArr{Arr: [0]provInner{}, Items: nil}
	_                            = provArrFull{N: "", Arr: [1]provNamedN{}}
	_                            = provOuterV2{N: 0, Own: provWrapsV2{N: 0}}

	_ = provIntLists{M: nil}
	_ = provBeside{Counts: nil, Own: provCounts{Counts: nil}}
	_ = provMember{Own: provInner{N: 0}, N: 0}
	_ = provBlobs{Blob: nil, Own: provBlob{Blob: nil}}
	_ = provAny{A: nil, Own: provFloat{A: 0}}
	_ = provByName{M: map[string]provNamedN{"": {V: provPlainN{N: 0}}}}
	_ = provPlainDoc{At: time.Time{}, Items: nil}
	_ = provMixed{Any: nil, At: nil, Raw: nil, Str: nil, Strs: nil, Own: provInner{N: 0}, Items: nil}
	_ = provByKey{M: map[provKey]int{"": 0}}
	_ = provNumber{Num: ""}
	_ = provEmbedded{N: "", X: provWrap{Own: provNamedN{V: provPlainN{N: 0}}}}
	_ = provFolded{Ab: provNamedN{V: provPlainN{N: 0}}, AB: "", N: ""}
	_ = provWhole{List: nil}
	_ = provCaseIgnore{N: 0}
)

func (d *provCounts) UnmarshalJSON(b []byte) error {
	return jsonv2.Unmarshal(b, (*struct {
		Counts map[string]int `json:"counts"`
	})(d))
}

func (d *provInner) UnmarshalJSON(b []byte) error {
	return jsonv2.Unmarshal(b, (*struct {
		N int `json:"n"`
	})(d))
}

func (d *provBlob) UnmarshalJSON(b []byte) error {
	return jsonv2.Unmarshal(b, (*struct {
		Blob []byte `json:"blob"`
	})(d))
}

func (d *provFloat) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, (*struct {
		A float64 `json:"a"`
	})(d))
}

// UnmarshalJSON decodes into a named struct through encoding/json.
func (d *provNamedN) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &d.V) }

// leadingSpace is JSON whitespace a settings file can open with; a placed
// refusal's offset counts it.
const leadingSpace = " \n\t"

// TestFaultProvenance pins docs/capped-decoding.md "The path": a refusal
// jsonx.Unmarshal reports is placed, with the document offset of the byte
// after the refused token, only when no value of the document reaches a
// type that decodes itself outside the fixed set; any other refusal has no
// path and Offset -1.
func TestFaultProvenance(t *testing.T) {
	const unplaced = -1
	cases := []struct {
		name, doc   string
		dst         func() any
		path, named string
		offset      int64
	}{
		{name: "host map", doc: `{"hosts":{"nas":{"egress":{"allow":[{"to":5}]}}}}`, dst: func() any { return new(provHosts) }, path: "hosts[*].egress.allow[0].to", named: "hosts[nas].egress.allow[0].to", offset: 43},
		{name: "host map after leading space", doc: leadingSpace + `{"hosts":{"nas":{"egress":{"allow":[{"to":5}]}}}}`, dst: func() any { return new(provHosts) }, path: "hosts[*].egress.allow[0].to", named: "hosts[nas].egress.allow[0].to", offset: 46},
		{name: "dotted profile key, string", doc: `{"profiles":{"p.v1":{"mounts":"x"}}}`, dst: func() any { return new(provProfiles) }, path: "profiles[*].mounts", named: "profiles[p.v1].mounts", offset: 33},
		{name: "dotted profile key, number", doc: `{"profiles":{"p.v1":{"mounts":0}}}`, dst: func() any { return new(provProfiles) }, path: "profiles[*].mounts", named: "profiles[p.v1].mounts", offset: 31},
		{name: "dotted profile key, object", doc: `{"profiles":{"p.v1":{"mounts":{}}}}`, dst: func() any { return new(provProfiles) }, path: "profiles[*].mounts", named: "profiles[p.v1].mounts", offset: 31},
		{name: "escaped profile key", doc: `{"profiles":{"a/b~":{"mounts":"x"}}}`, dst: func() any { return new(provProfiles) }, path: "profiles[*].mounts", named: "profiles[a/b~].mounts", offset: 33},
		{name: "int key refused", doc: `{"m":{"key.123":[]}}`, dst: func() any { return new(provIntLists) }, path: "m", named: "m", offset: 15},
		{name: "int key element", doc: `{"m":{"42":"x"}}`, dst: func() any { return new(provIntLists) }, path: "m[*]", named: "m[42]", offset: 14},
		{name: "v2 delegate holds the only counts", doc: `{"own":{"counts":{"42":"x"}}}`, dst: func() any { return new(provBeside) }, offset: unplaced},
		{name: "v2 delegate beside counts", doc: `{"counts":{"42":123},"own":{"counts":{"42":"x"}}}`, dst: func() any { return new(provBeside) }, offset: unplaced},
		{name: "v2 delegate beside counts, offsets coincide", doc: `{"counts":{"42":123},"own":{"counts":{"42":   "x"}}}`, dst: func() any { return new(provBeside) }, offset: unplaced},
		{name: "v2 delegate beside a member", doc: `{"n":1,"own":{"n":"x"}}`, dst: func() any { return new(provMember) }, offset: unplaced},
		{name: "v2 delegate beside a valid blob", doc: `{"blob":"eA==","own":{"blob":      "!"}}`, dst: func() any { return new(provBlobs) }, offset: unplaced},
		{name: "v1 delegate beside an any", doc: `{"a":1e1000,"own":{"a":1e1000}}`, dst: func() any { return new(provAny) }, offset: unplaced},
		{name: "v1 delegate in a map", doc: `{"m":{"k":{"n":"x"}}}`, dst: func() any { return new(provByName) }, offset: unplaced},
		{name: "a document reaching no method", doc: `{"any":{"k":[1]},"at":"2020-01-01T00:00:00Z","extra":{"n":"y"},"items":[{"n":"x"}]}`, dst: func() any { return new(provMixed) }, path: "items[0].n", named: "items[0].n", offset: 80},
		{name: "the same type reaching its method", doc: `{"own":{"n":1},"items":[{"n":"x"}]}`, dst: func() any { return new(provMixed) }, offset: unplaced},
		{name: "a key type decoding itself", doc: `{"m":{"a":"x"}}`, dst: func() any { return new(provByKey) }, offset: unplaced},
		{name: "a tag the plan does not follow", doc: `{"n":"x","own":{"n":"x"}}`, dst: func() any { return new(provEmbedded) }, offset: unplaced},
		{name: "a name two fields fold to", doc: `{"n":"x","aB":{"n":"x"}}`, dst: func() any { return new(provFolded) }, offset: unplaced},
		{name: "a container its type refuses whole", doc: `{"list":{"a":{"n":1}}}`, dst: func() any { return new(provWhole) }, path: "list", named: "list", offset: 9},
		{name: "a raw value holding an array", doc: `{"raw":[1,{"a":2}],"items":[{"n":"x"}]}`, dst: func() any { return new(provMixed) }, path: "items[0].n", named: "items[0].n", offset: 36},
		{name: "an interface with methods refuses later", doc: `{"items":[{"n":"x"}],"str":{"a":1}}`, dst: func() any { return new(provMixed) }, path: "items[0].n", named: "items[0].n", offset: 18},
		{name: "an interface with methods reports where its value starts", doc: `{"str":{"a":1}}`, dst: func() any { return new(provMixed) }, offset: unplaced},
		{name: "a first element reports where it starts", doc: `{"strs":[5]}`, dst: func() any { return new(provMixed) }, offset: unplaced},
		{name: "a tag the plan does not follow, nothing decoding itself", doc: `{"n":"x"}`, dst: func() any { return new(provCaseIgnore) }, offset: 8},
		{name: "a scalar into a type decoding itself", doc: `{"own":5}`, dst: func() any { return new(provAny) }, offset: unplaced},
		{name: "a tagged embed Go drops", doc: `{"n":"x","own":{"n":"x"}}`, dst: func() any { return new(provDropped) }, offset: unplaced},
		{name: "a tagged pointer embed Go drops", doc: `{"n":"x","own":{"n":"x"}}`, dst: func() any { return new(provDroppedPtr) }, offset: unplaced},
		{name: "a tagged embed Go drops under omitzero", doc: `{"n":"x","own":{"n":"x"}}`, dst: func() any { return new(provDroppedZero) }, offset: unplaced},
		{name: "array elements past its length", doc: `{"arr":[{"n":1}],"items":[{"n":"x"}]}`, dst: func() any { return new(provArr) }, path: "items[0].n", named: "items[0].n", offset: 34},
		{name: "the last element an array fills", doc: `{"n":"x","arr":[{"n":"x"}]}`, dst: func() any { return new(provArrFull) }, offset: unplaced},
		{name: "a method wrapping a v2 error", doc: `{"own":{"n":"x"}}`, dst: func() any { return new(provOuterV2) }, offset: unplaced},
		{name: "json.Number names no token", doc: `{"num":"nope"}`, dst: func() any { return new(provNumber) }, offset: unplaced},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dst := c.dst()
			err := jsonx.Unmarshal([]byte(c.doc), dst, jsonx.Limits{})
			f, ok := jsonx.Fault(err, reflect.TypeOf(dst).Elem())
			if !ok {
				t.Fatalf("Fault(%v) = false, want a DecodeFault", err)
			}
			if !errors.Is(f, jsonx.ErrWrongKind) {
				t.Errorf("Class = %v, want ErrWrongKind", f.Class)
			}
			calls := 0
			named := f.Path(func(key string) (string, bool) { calls++; return key, true })
			if got := f.Path(nil); got != c.path || named != c.named {
				t.Errorf("Path = %q / %q, want %q / %q", got, named, c.path, c.named)
			}
			if c.named == "" && calls != 0 {
				t.Errorf("the map-key hook ran %d times for a path Fault could not place", calls)
			}
			if f.Offset != c.offset {
				t.Errorf("Offset = %d, want %d", f.Offset, c.offset)
			}
		})
	}
}

// TestFaultBareProvenance pins the same rule for an error encoding/json
// returned itself, which carries no proof of where it came from: its Field
// is placed only when the destination type holds no type that decodes
// itself, other than the standard library's fixed set, and no interface.
func TestFaultBareProvenance(t *testing.T) {
	cases := []struct {
		name, doc   string
		dst         func() any
		path, named string
	}{
		{name: "v2 delegate holds the only counts", doc: `{"own":{"counts":{"42":"x"}}}`, dst: func() any { return new(provBeside) }},
		{name: "v2 delegate beside a member", doc: `{"n":1,"own":{"n":"x"}}`, dst: func() any { return new(provMember) }},
		{name: "v1 delegate beside an any", doc: `{"own":{"a":"x"}}`, dst: func() any { return new(provAny) }},
		{name: "a fixed-set type keeps the path", doc: `{"items":[{"n":"x"}]}`, dst: func() any { return new(provPlainDoc) }, path: "items[0].n", named: "items[0].n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dst := c.dst()
			err := json.Unmarshal([]byte(c.doc), dst)
			f, ok := jsonx.Fault(err, reflect.TypeOf(dst).Elem())
			if !ok {
				t.Fatalf("Fault(%v) = false, want a DecodeFault", err)
			}
			if got, named := f.Path(nil), f.Path(nameKey); got != c.path || named != c.named {
				t.Errorf("Path = %q / %q, want %q / %q", got, named, c.path, c.named)
			}
		})
	}
}

// TestFaultFixedDecoders pins the standard library's fixed set: a type that
// holds one of them, or a pointer to one, beside a plain field keeps that
// field's path, and a type holding any other self-decoding type does not.
func TestFaultFixedDecoders(t *testing.T) {
	for _, c := range []struct {
		field reflect.Type
		path  string
	}{
		{reflect.TypeFor[time.Time](), "name"},
		{reflect.TypeFor[jsontext.Value](), "name"},
		{reflect.TypeFor[json.Number](), "name"},
		{reflect.TypeFor[netip.Addr](), "name"},
		{reflect.TypeFor[netip.AddrPort](), "name"},
		{reflect.TypeFor[netip.Prefix](), "name"},
		{reflect.TypeFor[big.Int](), "name"},
		{reflect.TypeFor[big.Float](), "name"},
		{reflect.TypeFor[big.Rat](), "name"},
		{reflect.TypeFor[provInner](), ""},
	} {
		for _, ft := range []reflect.Type{c.field, reflect.PointerTo(c.field)} {
			t.Run(ft.String(), func(t *testing.T) {
				dst := reflect.StructOf([]reflect.StructField{
					{Name: "Name", Type: reflect.TypeFor[string](), Tag: `json:"name"`},
					{Name: "X", Type: ft, Tag: `json:"x"`},
				})
				err := json.Unmarshal([]byte(`{"name":5}`), reflect.New(dst).Interface())
				f, ok := jsonx.Fault(err, dst)
				if !ok {
					t.Fatalf("Fault(%v) = false, want a DecodeFault", err)
				}
				if got := f.Path(nil); got != c.path {
					t.Errorf("Path = %q, want %q", got, c.path)
				}
			})
		}
	}
}

// TestUnmarshalRefusalShape pins what a type refusal from jsonx.Unmarshal
// keeps: errors.As reaches encoding/json's error, the caller's destination
// is untouched, and %#v prints no document text.
func TestUnmarshalRefusalShape(t *testing.T) {
	dst := provHosts{Hosts: map[string]provHost{"kept": {}}}
	err := jsonx.Unmarshal([]byte(`{"hosts":{"nas":{"egress":{"allow":[{"to":5}]}}}}`), &dst, jsonx.Limits{})
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok || te.Value != "number" {
		t.Fatalf("errors.As(%v) = %v, want encoding/json's type error", err, ok)
	}
	if _, kept := dst.Hosts["kept"]; !kept || len(dst.Hosts) != 1 {
		t.Errorf("destination = %v, want it untouched", dst.Hosts)
	}
	if s := fmt.Sprintf("%#v", err); strings.Contains(s, "nas") {
		t.Errorf("%%#v = %q holds the document key", s)
	}
	throughPointer := &provHosts{}
	viaPointer := jsonx.Unmarshal([]byte(`{"hosts":{"nas":{"egress":{"allow":[{"to":5}]}}}}`), &throughPointer, jsonx.Limits{})
	type hostsPointer *provHosts
	type cycle *cycle
	for _, c := range []struct {
		name   string
		err    error
		dst    reflect.Type
		placed bool
	}{
		{"the decoded type", err, reflect.TypeFor[provHosts](), true},
		{"a pointer to it", err, reflect.TypeFor[*provHosts](), true},
		{"a pointer to a pointer to it", err, reflect.TypeFor[**provHosts](), true},
		{"a named pointer to it", err, reflect.TypeFor[hostsPointer](), true},
		{"the type a decoded pointer points to", viaPointer, reflect.TypeFor[provHosts](), true},
		{"another type", err, reflect.TypeFor[provProfiles](), false},
		{"a pointer cycle", err, reflect.TypeFor[cycle](), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, offset := "", int64(-1)
			if c.placed {
				path, offset = "hosts[*].egress.allow[0].to", 43
			}
			if f, ok := jsonx.Fault(c.err, c.dst); !ok || f.Path(nil) != path || f.Offset != offset {
				t.Errorf("Fault(%v) = %v, %v, want path %q and Offset %d", c.dst, f, ok, path, offset)
			}
		})
	}
}

// TestFaultLargeDottedKey places a refusal under one dotted key among many
// in a 64 KiB document.
func TestFaultLargeDottedKey(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"profiles":{`)
	for i := 0; b.Len() < 64<<10; i++ {
		b.WriteString(`"p` + strconv.Itoa(i) + `":{"mounts":[]},`)
	}
	const key = "team.alpha.v1"
	b.WriteString(`"` + key + `":{"mounts":"x"}}}`)
	doc := b.String()
	var dst provProfiles
	err := jsonx.Unmarshal([]byte(doc), &dst, jsonx.Limits{})
	f, ok := jsonx.Fault(err, reflect.TypeFor[provProfiles]())
	if !ok {
		t.Fatalf("Fault(%v) = false, want a DecodeFault", err)
	}
	if got, named := f.Path(nil), f.Path(nameKey); got != "profiles[*].mounts" || named != "profiles["+key+"].mounts" {
		t.Errorf("Path = %q / %q, want profiles[*].mounts / profiles[%s].mounts", got, named, key)
	}
	if want := int64(len(doc) - len(`}}}`)); f.Offset != want {
		t.Errorf("Offset = %d, want %d", f.Offset, want)
	}
}
