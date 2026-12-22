package httpwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/jsonshape"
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

// jsonshape.Members answers exactly the keys encoding/json writes for a
// value with every embed set, so the binder reads the members Go clients
// send.
func TestMembersAreTheKeysEncodingJSONWrites(t *testing.T) {
	for name, v := range map[string]any{
		"a tie across subtrees":     tieAcrossSubtrees{tieSubtreeA: tieSubtreeA{tieLeafB: tieLeafB{X: 1}, tieLeafC: tieLeafC{X: 2}}, tieSubtreeD: tieSubtreeD{tieLeafE: tieLeafE{X: 3}}, Y: 4},
		"a deep diamond":            deepDiamond{deepA: deepA{deepC: deepC{deepD: deepD{X: 1}, Z: 2}}, deepB: deepB{deepC: deepC{deepD: deepD{X: 3}, Z: 4}}, ID: 5},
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
			got := slices.Sorted(maps.Keys(jsonshape.Members(reflect.TypeOf(v))))
			if want := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) {
				t.Errorf("Members = %v, want the keys %s writes, %v", got, b, want)
			}
		})
	}
}

// The binder reads what encoding/json writes for each selection fixture.
func TestTheBinderReadsWhatEncodingJSONWrites(t *testing.T) {
	for name, v := range map[string]any{
		"a tie across subtrees":     tieAcrossSubtrees{tieSubtreeA: tieSubtreeA{tieLeafB: tieLeafB{X: 1}, tieLeafC: tieLeafC{X: 2}}, tieSubtreeD: tieSubtreeD{tieLeafE: tieLeafE{X: 3}}, Y: 4},
		"a deep diamond":            deepDiamond{deepA: deepA{deepC: deepC{deepD: deepD{X: 1}, Z: 2}}, deepB: deepB{deepC: deepC{deepD: deepD{X: 3}, Z: 4}}, ID: 5},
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
	// taggedPrivatePointer is a member encoding/json writes but fails
	// decoding, since it cannot allocate the unexported pointer.
	taggedPrivatePointer struct {
		*hiddenInner `json:"inner"`
	}
	// promotedPrivatePointer promotes a through the same embed, which
	// encoding/json cannot allocate either.
	promotedPrivatePointer struct {
		*hiddenInner
		K int `json:"k"`
	}
	// privateName is an exported type under an unexported name, so its
	// embedded pointer is an unexported field too.
	privateName         = PromotedBase
	aliasPrivatePointer struct {
		*privateName
	}
	ExportedHolder struct {
		*hiddenInner `json:"inner"`
	}
	deepPrivatePointer struct{ ExportedHolder }
	// shadowsPrivatePointer's own a shadows the one hiddenInner promotes,
	// so no member reaches through the unexported embed.
	shadowsPrivatePointer struct {
		*hiddenInner
		A int `json:"a"`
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
// writes two ways; a request's unexported pointer embed, tagged or
// promoting members, which decoding cannot allocate, is no answer's
// problem.
func TestDeriveRefusesAMemberEncodingJSONCannotReadBack(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string
		// inAnswer: the answer check writes the shape two ways too; it
		// decodes no answer into its Go type, so an embed only decoding
		// cannot allocate is taken there.
		inAnswer bool
	}{
		"a tagged unexported pointer embed":  {reflect.TypeFor[taggedPrivatePointer](), `member "inner", which is the embedded pointer hiddenInner to httpwire_test.hiddenInner under an unexported name`, false},
		"a member promoted through one":      {reflect.TypeFor[promotedPrivatePointer](), `member "a", which is promoted through the embedded pointer hiddenInner to httpwire_test.hiddenInner under an unexported name`, false},
		"an exported type under an alias":    {reflect.TypeFor[aliasPrivatePointer](), `member "id", which is promoted through the embedded pointer privateName to httpwire_test.PromotedBase under an unexported name`, false},
		"a tagged one below an exported one": {reflect.TypeFor[deepPrivatePointer](), `member "inner", which is the embedded pointer hiddenInner to httpwire_test.hiddenInner under an unexported name`, false},
		"a map under the embed option":       {reflect.TypeFor[embedFallback](), "field Rest", true},
		"a map the winning member hides":     {reflect.TypeFor[hiddenFallback](), "field Rest", true},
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
			if refused := err != nil && strings.Contains(err.Error(), tc.want); refused != tc.inAnswer || !tc.inAnswer && err != nil {
				t.Errorf("Derive = %v, want %s refused in an answer: %v, else no refusal", err, tc.want, tc.inAnswer)
			}
		})
	}
}

func TestDeriveTakesARequestDecodingCanAllocate(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"members promoted through an exported embedded pointer":     reflect.TypeFor[viaPointer](),
		"a member shadowing the one an unexported pointer promotes": reflect.TypeFor[shadowsPrivatePointer](),
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "settings.save").Request = typ
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v, want the request taken", err)
			}
		})
	}
}

// The binder allocates an exported embedded pointer as it decodes a
// request, so the handler reads the members it promotes.
func TestARequestDecodesMembersAnExportedEmbeddedPointerPromotes(t *testing.T) {
	c := newCase(t)
	row(c.tb, "settings.save").Request = reflect.TypeFor[viaPointer]()
	var got viaPointer
	c.binds["settings.save"] = httpwire.Bind("settings.save", func(_ context.Context, call httpwire.Call[noP, noQ, viaPointer, noH]) (httpwire.None, error) {
		got = call.Body
		return httpwire.None{}, nil
	})
	rec := answer(c.mustBuild(t), request(http.MethodPut, "/api/settings", `{"id":7,"name":"b"}`, "If-Match", fixtureIfMatch))
	if rec.Code != http.StatusNoContent || got.PromotedBase == nil || got.ID != 7 || got.Name != "b" {
		t.Errorf("answered %d %s, the handler read %+v; want 204 and id 7, name b", rec.Code, rec.Body, got)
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

// A request may leave out a member under an omit option that applies, or a
// pointer member, which encoding/json leaves nil; promotion through an
// embedded pointer adds no optionality.
func TestARequestMayLeaveOutAnOptionalMember(t *testing.T) {
	type facts struct {
		Plain string `json:"plain"`
		Omit  []int  `json:"omit,omitempty"`
		Count *int   `json:"count"`
		*PromotedBase
	}
	members := jsonshape.Members(reflect.TypeFor[facts]())
	for name, want := range map[string]bool{"plain": false, "omit": true, "count": true, "id": false} {
		if got := httpwire.RequestMemberOptional(members[name]); got != want {
			t.Errorf("RequestMemberOptional(%s) = %v, want %v", name, got, want)
		}
	}
}
