package httpwire_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	ptrRange      int8
	valueRange    int8
	ptrValuesText string
	ptrValuesList []ptrValuesText
	ptrBytesKey   string
	limitText     string
	// promotedLimit writes its own text and reaches limitText's Bytes
	// through an embedded pointer, which a zero value holds nil.
	promotedLimit struct{ *limitText }
	readsLimit    string
	// promotedReader reaches readsLimit's reader and Bytes through an
	// embedded pointer.
	promotedReader struct{ *readsLimit }
	// Counter is an interface whose Count a struct may embed.
	Counter      interface{ Count() (lo, hi int) }
	ifaceCounted struct {
		Counter `json:"-"`
		Items   []string `json:"items"`
	}
	ptrCountList  []string
	ptrSetList    []string
	ptrCasesUnion struct {
		Kind string          `json:"kind"`
		N    json.RawMessage `json:"n,omitempty"`
	}
	// otherSignatures has methods named as rules with other signatures,
	// as flag.Value's Set and a byte accessor have: no rule.
	otherSignatures string
	// rawSlotUnion holds n as raw JSON; its one case reads it as a type
	// the binder checks, whatever the slot holds.
	rawSlotUnion struct {
		Kind string          `json:"kind"`
		N    json.RawMessage `json:"n,omitempty"`
	}
	rawSlotCase struct {
		N ptrRange `json:"n"`
	}
	// rawBoundUnion's case reads n as bytesInt, whose Bytes does not fit
	// the number it crosses as.
	rawBoundUnion struct {
		Kind string          `json:"kind"`
		N    json.RawMessage `json:"n,omitempty"`
	}
	rawBoundCase struct {
		N bytesInt `json:"n"`
	}
	// addressedWriter's only writer is on its pointer receiver, which
	// encoding/json does not call on a value written as an event's data.
	addressedWriter struct{ A int }
	// innerBytes has Bytes on its pointer receiver; outerBytes embeds it
	// by value, and shadowsBytes holds it at a shallower depth than
	// limitText's value Bytes, which it shadows.
	innerBytes   string
	outerBytes   struct{ innerBytes }
	deeperBytes  struct{ limitText }
	shadowsBytes struct {
		innerBytes
		deeperBytes
	}
	byteBounder interface{ Bytes() (lo, hi int) }
	// ifaceKey is a map key no key plan takes that also reaches Bytes
	// through an embedded interface.
	ifaceKey struct{ byteBounder }
)

func (*ptrRange) Range() (lo, hi int64)  { return 1, 9 }
func (valueRange) Range() (lo, hi int64) { return 1, 9 }
func (p *ptrValuesText) UnmarshalText(b []byte) error {
	*p = ptrValuesText(b)
	return nil
}

func (*ptrValuesText) Values() []string            { return []string{"on"} }
func (ptrValuesList) Count() (lo, hi int)          { return 0, 4 }
func (*ptrBytesKey) Bytes() (lo, hi int)           { return 1, 8 }
func (limitText) Bytes() (lo, hi int)              { return 1, 2 }
func (readsLimit) Bytes() (lo, hi int)             { return 1, 2 }
func (*readsLimit) UnmarshalText([]byte) error     { return nil }
func (promotedLimit) MarshalText() ([]byte, error) { return []byte("abc"), nil }
func (*promotedLimit) UnmarshalText([]byte) error  { return nil }
func (*ptrCountList) Count() (lo, hi int)          { return 0, 4 }
func (*ptrSetList) Set() bool                      { return true }
func (*ptrCasesUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[rawSlotCase]()}
}
func (*otherSignatures) Set(string) error { return nil }
func (*otherSignatures) Bytes() []byte    { return nil }
func (rawSlotUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[rawSlotCase]()}
}

func (rawBoundUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[rawBoundCase]()}
}
func (*addressedWriter) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }
func (*innerBytes) Bytes() (lo, hi int)               { return 1, 2 }

// onPointer and promoted are the refusals of a rule the binder never
// reads, by where it is declared.
func onPointer(typ, rule string) string {
	return "type httpwire_test." + typ + " has " + rule + " on its pointer receiver, which the binder never reads; declare it on the value receiver"
}

func promoted(typ, rule string) string {
	return "type httpwire_test." + typ + " has " + rule + " through an embedded pointer or interface, which the binder never reads, since a zero httpwire_test." + typ + " holds it nil; declare " + rule + " on httpwire_test." + typ
}

// onEmbeddedPointer is the refusal of a pointer-receiver rule of a type
// outer embeds by value.
func onEmbeddedPointer(outer, inner, rule string) string {
	o, i := "httpwire_test."+outer, "httpwire_test."+inner
	return "type " + o + " has " + i + "'s " + rule + " on " + i + "'s pointer receiver, which the binder never reads; declare it on " + i + "'s value receiver, or on " + o
}

// Derive refuses a rule method with the rule's exact signature that the
// binder never reads, on every type a row reaches: both sides, Params,
// Query and Headers fields and list items, map keys, union case members
// behind a raw slot, an event's data, an adapter's included, and an
// adapter's detail type.
func TestDeriveRefusesARuleTheBinderNeverReads(t *testing.T) {
	answer := func(typ reflect.Type) func(*httpwire.Table) {
		return edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = typ })
	}
	request := func(typ reflect.Type) func(*httpwire.Table) {
		return edit("jobs.start", func(ep *httpwire.Endpoint) { ep.Request = typ })
	}
	event := func(typ reflect.Type) func(*httpwire.Table) {
		return edit("live.stream", func(ep *httpwire.Endpoint) { ep.Events[0].Data = typ })
	}
	nRange := reflect.TypeFor[struct {
		N ptrRange `json:"n"`
	}]()
	runRefusals(t, map[string]refusal{
		"Range in a request": {request(nRange), []string{`row "jobs.start": ` + onPointer("ptrRange", "Range")}},
		"Range in an answer": {answer(nRange), []string{`row "job.get": ` + onPointer("ptrRange", "Range")}},
		"Values on a Params field": {params(reflect.TypeFor[struct {
			ID ptrValuesText `json:"id"`
		}]()), []string{`row "job.get": ` + onPointer("ptrValuesText", "Values")}},
		"Values on a Query list's items": {query(reflect.TypeFor[struct {
			On ptrValuesList `json:"on,omitempty"`
		}]()), []string{`row "job.get": ` + onPointer("ptrValuesText", "Values")}},
		"Values on a Headers field": {headers(oneHeader(reflect.TypeFor[ptrValuesText](), `header:"X-Mode"`)), []string{`row "jobs.list": ` + onPointer("ptrValuesText", "Values")}},
		"Bytes on a map key": {answer(reflect.TypeFor[struct {
			M map[ptrBytesKey]int `json:"m"`
		}]()), []string{"has map key httpwire_test.ptrBytesKey: " + onPointer("ptrBytesKey", "Bytes")}},
		"Bytes through an embedded pointer": {answer(reflect.TypeFor[struct {
			L promotedLimit `json:"l"`
		}]()), []string{promoted("promotedLimit", "Bytes")}},
		"a pointer-receiver Bytes of a value embed": {answer(reflect.TypeFor[struct {
			B outerBytes `json:"b"`
		}]()), []string{onEmbeddedPointer("outerBytes", "innerBytes", "Bytes")}},
		"a pointer-receiver Bytes shadowing a deeper value one": {answer(reflect.TypeFor[struct {
			B shadowsBytes `json:"b"`
		}]()), []string{onEmbeddedPointer("shadowsBytes", "innerBytes", "Bytes")}},
		"Bytes on a map key no plan takes": {answer(reflect.TypeFor[struct {
			M map[ifaceKey]int `json:"m"`
		}]()), []string{"has map key httpwire_test.ifaceKey: " + promoted("ifaceKey", "Bytes"), "has map key httpwire_test.ifaceKey, which"}},
		// The field's reader is promoted through the embedded pointer too,
		// which the text check refuses on its own; both are named.
		"Bytes beside a promoted reader in a text field": {query(reflect.TypeFor[struct {
			L promotedReader `json:"l"`
		}]()), []string{promoted("promotedReader", "Bytes"), "UnmarshalText through an embedded pointer or interface"}},
		"Count through an embedded interface": {request(reflect.TypeFor[struct {
			C ifaceCounted `json:"c"`
		}]()), []string{promoted("ifaceCounted", "Count")}},
		"Count on a pointer receiver": {request(reflect.TypeFor[struct {
			C ptrCountList `json:"c"`
		}]()), []string{onPointer("ptrCountList", "Count")}},
		"Set on a pointer receiver": {answer(reflect.TypeFor[struct {
			S ptrSetList `json:"s"`
		}]()), []string{onPointer("ptrSetList", "Set")}},
		"Cases on a pointer receiver": {request(reflect.TypeFor[struct {
			U ptrCasesUnion `json:"u"`
		}]()), []string{onPointer("ptrCasesUnion", "Cases")}},
		"a case member behind a raw slot in an answer": {answer(reflect.TypeFor[struct {
			U rawSlotUnion `json:"u"`
		}]()), []string{`row "job.get": ` + onPointer("ptrRange", "Range")}},
		"a case member behind a raw slot in a request": {request(reflect.TypeFor[struct {
			U rawSlotUnion `json:"u"`
		}]()), []string{`row "jobs.start": ` + onPointer("ptrRange", "Range")}},
		"an event's data": {event(nRange), []string{`row "live.stream": event "changed": ` + onPointer("ptrRange", "Range")}},
		// The full answer walk runs on event data: a union streamed only as
		// event data has its raw member's case type checked, and a root
		// writer that needs an address is refused.
		"a bound an event's union reaches": {event(reflect.TypeFor[rawBoundUnion]()), []string{
			`row "live.stream": event "changed": type httpwire_test.bytesInt has Bytes, which only a value crossing as text takes; it crosses as a number here`,
		}},
		"an event's root writer that needs an address": {event(reflect.TypeFor[addressedWriter]()), []string{
			`row "live.stream": event "changed": type httpwire_test.addressedWriter is written by value`,
		}},
		"an adapter's event data": {func(tb *httpwire.Table) {
			a := toastAdapter()
			a.Events[0].Data = nRange
			mountToasts(tb, a)
		}, []string{`row "live.stream": event "toast" (adapter "toasthttp"): ` + onPointer("ptrRange", "Range")}},
		"an adapter's event data on the Feed row": {func(tb *httpwire.Table) {
			row(tb, "live.stream").Feed = true
			a := toastAdapter()
			a.Events[0].Data = nRange
			mountToasts(tb, a)
		}, []string{`row "live.stream": event "toast" (adapter "toasthttp"): ` + onPointer("ptrRange", "Range")}},
		"an adapter's detail type": {func(tb *httpwire.Table) {
			a := toastAdapter()
			s := a.Specs["toast_gone"]
			s.Detail = nRange
			a.Specs["toast_gone"] = s
			mountToasts(tb, a)
		}, []string{onPointer("ptrRange", "Range")}},
	})
}

// NewCatalog refuses a detail type reaching a rule the binder never
// reads, as Derive does an answer's.
func TestNewCatalogRefusesADetailRuleTheBinderNeverReads(t *testing.T) {
	_, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"job_odd": {Status: http.StatusConflict, Remediation: "Read the job again.", Detail: reflect.TypeFor[struct {
			N ptrRange `json:"n"`
		}]()},
	})
	if want := onPointer("ptrRange", "Range"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("NewCatalog answered %v, want an error holding %q", err, want)
	}
}

// A pointer member is judged at the type it points to, whose value rules
// the binder reads, a method named as a rule with another signature is no
// rule, and an event with no members is data like any other: Derive takes
// each.
func TestDeriveTakesPointerMembersAndOtherSignatures(t *testing.T) {
	for name, mutate := range map[string]func(*httpwire.Table){
		"a pointer member in a request": edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Request = reflect.TypeFor[struct {
				N *valueRange `json:"n,omitempty"`
			}]()
		}),
		"a pointer member in an answer": edit("job.get", func(ep *httpwire.Endpoint) {
			ep.Response = reflect.TypeFor[struct {
				N *valueRange `json:"n,omitempty"`
			}]()
		}),
		"a pointer Query field": query(reflect.TypeFor[struct {
			N *valueRange `json:"n"`
		}]()),
		"another signature": edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Request = reflect.TypeFor[struct {
				S otherSignatures `json:"s"`
			}]()
		}),
		"an empty event": edit("live.stream", func(ep *httpwire.Endpoint) {
			ep.Events[0].Data = reflect.TypeFor[struct{}]()
		}),
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			mutate(tb)
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v, want it taken", err)
			}
		})
	}
}

type (
	// textByte reads and writes its own text, readByte only reads it,
	// writeByte only writes it, ptrWriteByte writes it on its pointer
	// receiver alone and plainByte has no codec: a slice of each is a
	// list on a side where the element has a codec, else base64 text.
	textByte     uint8
	readByte     uint8
	writeByte    uint8
	ptrWriteByte uint8
	plainByte    uint8
	// jsonByte reads and writes its own JSON.
	jsonByte      uint8
	textBytes     []textByte
	readBytes     []readByte
	writeBytes    []writeByte
	ptrWriteBytes []ptrWriteByte
	plainBytes    []plainByte
)

func octetText(n uint8) []byte { return []byte("o" + strconv.Itoa(int(n))) }

func readOctet(b []byte) (uint8, error) {
	n, err := strconv.ParseUint(strings.TrimPrefix(string(b), "o"), 10, 8)
	if err != nil || !strings.HasPrefix(string(b), "o") {
		return 0, errors.New("not an octet")
	}
	return uint8(n), nil
}

func (o textByte) MarshalText() ([]byte, error) { return octetText(uint8(o)), nil }
func (o *textByte) UnmarshalText(b []byte) error {
	n, err := readOctet(b)
	*o = textByte(n)
	return err
}

func (o *readByte) UnmarshalText(b []byte) error {
	n, err := readOctet(b)
	*o = readByte(n)
	return err
}

func (o jsonByte) MarshalJSON() ([]byte, error) { return json.Marshal(string(octetText(uint8(o)))) }
func (o *jsonByte) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	n, err := readOctet([]byte(s))
	*o = jsonByte(n)
	return err
}

func (o writeByte) MarshalText() ([]byte, error)     { return octetText(uint8(o)), nil }
func (o *ptrWriteByte) MarshalText() ([]byte, error) { return octetText(uint8(*o)), nil }

func (textBytes) Count() (lo, hi int)     { return 1, 3 }
func (readBytes) Count() (lo, hi int)     { return 1, 3 }
func (writeBytes) Count() (lo, hi int)    { return 1, 3 }
func (ptrWriteBytes) Count() (lo, hi int) { return 1, 3 }
func (plainBytes) Count() (lo, hi int)    { return 1, 3 }

// holderOf is a struct with one member v of type elem.
func holderOf(elem reflect.Type) reflect.Type {
	return reflect.StructOf([]reflect.StructField{{Name: "V", Type: elem, Tag: `json:"v"`}})
}

// Derive takes a Count on a slice of a uint8 kind on each side where its
// element has a codec, and refuses it where the slice is base64 text.
func TestDeriveReadsAByteSliceByItsElementsForm(t *testing.T) {
	for _, tc := range []struct {
		name            string
		typ             reflect.Type
		request, answer bool // the Count taken
	}{
		{"textBytes", reflect.TypeFor[textBytes](), true, true},
		{"readBytes", reflect.TypeFor[readBytes](), true, false},
		{"writeBytes", reflect.TypeFor[writeBytes](), false, true},
		{"ptrWriteBytes", reflect.TypeFor[ptrWriteBytes](), false, true},
		{"plainBytes", reflect.TypeFor[plainBytes](), false, false},
	} {
		for side, taken := range map[string]bool{"jobs.start": tc.request, "job.get": tc.answer} {
			tb := fixtureTable(t)
			if side == "jobs.start" {
				row(tb, side).Request = holderOf(tc.typ)
			} else {
				row(tb, side).Response = holderOf(tc.typ)
			}
			_, err := httpwire.Derive(described(tb), guardCodes)
			refused := err != nil && strings.Contains(err.Error(), "httpwire_test."+tc.name+" has Count, which only a value crossing as a list takes; it crosses as another form here")
			if refused == taken || (err != nil && !refused) {
				t.Errorf("%s on %s: Derive = %v, want the Count taken: %v", tc.name, side, err, taken)
			}
		}
	}
}

// The answer check takes what the API's writer writes for a slice of each
// uint8 kind.
func TestTheAnswerCheckTakesWhatTheWriterWritesForAByteSlice(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{struct{ V []textByte }{[]textByte{1, 2}}, `["o1","o2"]`},
		{struct{ V []writeByte }{[]writeByte{1, 2}}, `["o1","o2"]`},
		{struct{ V []ptrWriteByte }{[]ptrWriteByte{1, 2}}, `["o1","o2"]`},
		{struct{ V []readByte }{[]readByte{1, 2}}, `"AQI="`},
		{struct{ V []plainByte }{[]plainByte{1, 2}}, `"AQI="`},
	} {
		typ := reflect.TypeOf(tc.value)
		b, err := httpwire.EncodeAnswer(tc.value)
		if err != nil || string(b) != `{"V":`+tc.want+`}` {
			t.Errorf("%v: the writer writes %s %v, want {\"V\":%s}", typ, b, err, tc.want)
			continue
		}
		if got := httpwire.CheckAnswerAs(typ, b); len(got) != 0 {
			t.Errorf("%v: the answer check refuses what the writer writes: %+v", typ, got)
		}
	}
}

// The binder reads a request's slice of a uint8 kind in the one form its
// element's reader publishes, a list through that reader, refusing the
// base64 text encoding/json would also read past it, or else base64 text;
// the answer check holds the form the element's writer writes.
func TestTheBinderHoldsAByteSliceToItsElementsForm(t *testing.T) {
	for _, tc := range []struct {
		name            string
		elem            reflect.Type
		body            string
		request, answer []string // refused paths
	}{
		{"texts", reflect.TypeFor[[]textByte](), `{"v":["o1","o2"]}`, nil, nil},
		// The answer check runs no reader, so it takes a text the reader
		// refuses.
		{"a text the reader refuses", reflect.TypeFor[[]textByte](), `{"v":["o1","x"]}`, []string{"v[1]"}, nil},
		{"base64 for texts", reflect.TypeFor[[]textByte](), `{"v":"AQI="}`, []string{"v"}, []string{"v"}},
		{"over the Count", reflect.TypeFor[textBytes](), `{"v":["o1","o2","o3","o4"]}`, []string{"v"}, []string{"v"}},
		{"a null Null of JSON-coded bytes", reflect.TypeFor[httpwire.Null[[]jsonByte]](), `{"v":null}`, nil, nil},
		{"a Null of JSON-coded bytes", reflect.TypeFor[httpwire.Null[[]jsonByte]](), `{"v":["o1","o2"]}`, nil, nil},
		{"a Null's item its reader refuses", reflect.TypeFor[httpwire.Null[[]jsonByte]](), `{"v":["o1","x"]}`, []string{"v[1]"}, nil},
		{"base64 for a Null of JSON-coded bytes", reflect.TypeFor[httpwire.Null[[]jsonByte]](), `{"v":"AQI="}`, []string{"v"}, []string{"v"}},
		{"reader only, texts", reflect.TypeFor[[]readByte](), `{"v":["o1","o2"]}`, nil, []string{"v"}},
		{"reader only, base64", reflect.TypeFor[[]readByte](), `{"v":"AQI="}`, []string{"v"}, nil},
		{"writer only, texts", reflect.TypeFor[[]writeByte](), `{"v":["o1","o2"]}`, []string{"v"}, nil},
		{"writer only, base64", reflect.TypeFor[[]writeByte](), `{"v":"AQI="}`, nil, []string{"v"}},
		{"pointer writer only, texts", reflect.TypeFor[[]ptrWriteByte](), `{"v":["o1","o2"]}`, []string{"v"}, nil},
		{"plain base64", reflect.TypeFor[[]plainByte](), `{"v":"AQI="}`, nil, nil},
		{"a plain list", reflect.TypeFor[[]plainByte](), `{"v":[1,2]}`, []string{"v"}, []string{"v"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := holderOf(tc.elem)
			for side, got := range map[string][]errcode.Field{
				"request": httpwire.CheckBodyAs(typ, []byte(tc.body)),
				"answer":  httpwire.CheckAnswerAs(typ, []byte(tc.body)),
			} {
				want := tc.request
				if side == "answer" {
					want = tc.answer
				}
				var paths []string
				for _, f := range got {
					paths = append(paths, f.Path)
				}
				if strings.Join(paths, ",") != strings.Join(want, ",") {
					t.Errorf("%s: refused at %q (%+v), want %q", side, paths, got, want)
				}
			}
		})
	}
}

// A list of texts past its Count is refused as a range of items with the
// Count's ends, on both sides, and one within it decodes to the values
// the element's reader reads.
func TestTheBinderCountsAndDecodesAListOfTexts(t *testing.T) {
	typ := holderOf(reflect.TypeFor[textBytes]())
	over := []byte(`{"v":["o1","o2","o3","o4"]}`)
	for side, got := range map[string][]errcode.Field{"request": httpwire.CheckBodyAs(typ, over), "answer": httpwire.CheckAnswerAs(typ, over)} {
		if len(got) != 1 || got[0].Path != "v" || got[0].Code != errcode.FieldRange || got[0].Range == nil ||
			got[0].Range.Of != errcode.RangeItems || got[0].Range.Min == nil || *got[0].Range.Min != 1 || got[0].Range.Max == nil || *got[0].Range.Max != 3 {
			t.Errorf("%s: refused %+v, want one range of 1 to 3 items at v", side, got)
		}
	}
	v, refused := httpwire.DecodeBodyAs(typ, []byte(`{"v":["o1","o2"]}`))
	if len(refused) != 0 {
		t.Fatalf("refused %+v", refused)
	}
	if got := reflect.ValueOf(v).Field(0).Interface().(textBytes); !reflect.DeepEqual(got, textBytes{1, 2}) {
		t.Errorf("decoded %v, want [1 2]", got)
	}
}
