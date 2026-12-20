package httpwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	ruleParams struct {
		ID jobID `json:"id"`
	}
	ruleQuery struct {
		State jobState `json:"state,omitempty"`
	}
	ruleHeaders struct {
		Mode jobState `header:"X-Mode"`
	}
	valueRuleParams struct {
		ID jobID `json:"id"`
	}
	valueRuleQuery struct {
		State jobState `json:"state,omitempty"`
	}
	valueRuleHeaders struct {
		Mode jobState `header:"X-Mode"`
	}
	Ranger         interface{ Range() (lo, hi int64) }
	ifaceRuleQuery struct {
		Ranger `json:"-"`
		State  jobState `json:"state,omitempty"`
	}
	rangeBase      struct{}
	embedRuleQuery struct {
		rangeBase
		State jobState `json:"state,omitempty"`
	}
	ptrEmbedRuleQuery struct {
		*rangeBase `json:"-"`
		State      jobState `json:"state,omitempty"`
	}
	shadowRuleQuery struct {
		Ranger `json:"-"`
		State  jobState `json:"state,omitempty"`
	}
	sharedPart struct {
		ID jobID `json:"id"`
	}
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
	Counter        interface{ Count() (lo, hi int) }
	ifaceCounted   struct {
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

func (*ruleParams) Count() (lo, hi int)        { return 0, 4 }
func (*ruleQuery) Range() (lo, hi int64)       { return 1, 9 }
func (*ruleHeaders) Values() []string          { return []string{"on"} }
func (valueRuleParams) Count() (lo, hi int)    { return 0, 4 }
func (valueRuleQuery) Range() (lo, hi int64)   { return 1, 9 }
func (valueRuleHeaders) Values() []string      { return []string{"on"} }
func (rangeBase) Range() (lo, hi int64)        { return 1, 9 }
func (shadowRuleQuery) Range() string          { return "" }
func (*sharedPart) Range() (lo, hi int64)      { return 1, 9 }
func (sharedPart) Refusal() string             { return "Not-A-Code" }
func (*sharedPart) UnmarshalText([]byte) error { return nil }
func (*ptrRange) Range() (lo, hi int64)        { return 1, 9 }
func (valueRange) Range() (lo, hi int64)       { return 1, 9 }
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

func onPart(typ, rule string) string {
	return "type httpwire_test." + typ + " has " + rule + " on its pointer receiver or through an embedded pointer or interface, which the binder never reads; on a Params, Query or Headers struct, put the rule on the field's type or delete it"
}

func onPointer(typ, rule string) string {
	return "type httpwire_test." + typ + " has " + rule + " on its pointer receiver, which the binder never reads; declare it on the value receiver"
}

func promoted(typ, rule string) string {
	return "type httpwire_test." + typ + " has " + rule + " through an embedded pointer or interface, which the binder never reads, since a zero httpwire_test." + typ + " holds it nil; declare " + rule + " on httpwire_test." + typ
}

func onEmbeddedPointer(outer, inner, rule string) string {
	o, i := "httpwire_test."+outer, "httpwire_test."+inner
	return "type " + o + " has " + i + "'s " + rule + " on " + i + "'s pointer receiver, which the binder never reads; declare it on " + i + "'s value receiver, or on " + o
}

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
		"Values on a Headers field":                           {headers(oneHeader(reflect.TypeFor[ptrValuesText](), `header:"X-Mode"`)), []string{`row "jobs.list": ` + onPointer("ptrValuesText", "Values")}},
		"Count on the Params struct":                          {params(reflect.TypeFor[ruleParams]()), []string{`row "job.get": ` + onPart("ruleParams", "Count")}},
		"Range on the Query struct":                           {query(reflect.TypeFor[ruleQuery]()), []string{`row "job.get": ` + onPart("ruleQuery", "Range")}},
		"Values on the Headers struct":                        {headers(reflect.TypeFor[ruleHeaders]()), []string{`row "jobs.list": ` + onPart("ruleHeaders", "Values")}},
		"Range through the Query struct's embedded interface": {query(reflect.TypeFor[ifaceRuleQuery]()), []string{`row "job.get": ` + onPart("ifaceRuleQuery", "Range")}},
		"Range through the Query struct's embedded pointer":   {query(reflect.TypeFor[ptrEmbedRuleQuery]()), []string{`row "job.get": ` + onPart("ptrEmbedRuleQuery", "Range")}},
		"Bytes through an embedded pointer": {answer(reflect.TypeFor[struct {
			L promotedLimit `json:"l"`
		}]()), []string{promoted("promotedLimit", "Bytes")}},
		"a pointer-receiver Bytes of a value embed": {answer(reflect.TypeFor[struct {
			B outerBytes `json:"b"`
		}]()), []string{onEmbeddedPointer("outerBytes", "innerBytes", "Bytes")}},
		"a pointer-receiver Bytes shadowing a deeper value one": {answer(reflect.TypeFor[struct {
			B shadowsBytes `json:"b"`
		}]()), []string{onEmbeddedPointer("shadowsBytes", "innerBytes", "Bytes")}},
		// The field's reader is promoted through the embedded pointer too,
		// which the text check refuses on its own; both are named.
		"Bytes beside a promoted reader in a text field": {query(reflect.TypeFor[struct {
			L promotedReader `json:"l"`
		}]()), []string{promoted("promotedReader", "Bytes"), "UnmarshalText through an embedded pointer or interface"}},
		"Bytes beside a promoted reader in a request member": {request(reflect.TypeFor[struct {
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
		"one data type an event and an adapter's share": {func(tb *httpwire.Table) {
			row(tb, "live.stream").Events[0].Data = nRange
			a := toastAdapter()
			a.Events[0].Data = nRange
			mountToasts(tb, a)
		}, []string{`row "live.stream": event "changed": ` + onPointer("ptrRange", "Range"), `row "live.stream": event "toast" (adapter "toasthttp"): ` + onPointer("ptrRange", "Range")}},
		"one data type two events share": {func(tb *httpwire.Table) {
			ep := row(tb, "live.stream")
			ep.Events[0].Data = nRange
			ep.Events = append(ep.Events, httpwire.Event{Name: "moved", Data: nRange})
		}, []string{`row "live.stream": event "changed": ` + onPointer("ptrRange", "Range"), `row "live.stream": event "moved": ` + onPointer("ptrRange", "Range")}},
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
		"a value-receiver rule on the Params struct":  params(reflect.TypeFor[valueRuleParams]()),
		"a value-receiver rule on the Query struct":   query(reflect.TypeFor[valueRuleQuery]()),
		"a value-receiver rule on the Headers struct": headers(reflect.TypeFor[valueRuleHeaders]()),
		"a rule the Query struct embeds by value":     query(reflect.TypeFor[embedRuleQuery]()),
		"a Set on a base64 slice's element": edit("job.get", func(ep *httpwire.Endpoint) {
			ep.Response = holderOf(reflect.TypeFor[[]setOctet]())
		}),
		"a base64 slice's element whose case holds an unreadable rule": edit("job.get", func(ep *httpwire.Endpoint) {
			ep.Response = holderOf(reflect.TypeFor[[]badCaseOctet]())
		}),
		"a Query struct's own Range of another signature shadowing a promoted one": query(reflect.TypeFor[shadowRuleQuery]()),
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

type valuesWriteByte uint8

func (o valuesWriteByte) MarshalText() ([]byte, error) { return octetText(uint8(o)), nil }
func (valuesWriteByte) Values() []string               { return []string{"o1", "o2"} }

func TestAByteSliceSkipsItsElementsCrossingChecksOnTheBase64Side(t *testing.T) {
	typ := holderOf(reflect.TypeFor[[]valuesWriteByte]())
	tb := fixtureTable(t)
	row(tb, "jobs.start").Request = typ
	row(tb, "job.get").Response = typ
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Fatalf("Derive = %v, want the request and the answer taken", err)
	}
	if got := httpwire.CheckBodyAs(typ, []byte(`{"v":"AQI="}`)); len(got) != 0 {
		t.Errorf("the request check refuses base64 text: %+v", got)
	}
	if got := httpwire.CheckAnswerAs(typ, []byte(`{"v":["o1","o2"]}`)); len(got) != 0 {
		t.Errorf("the answer check refuses the element's values: %+v", got)
	}
	if got := httpwire.CheckAnswerAs(typ, []byte(`{"v":["o1","o3"]}`)); len(got) != 1 || got[0].Path != "v[1]" || got[0].Code != errcode.FieldEnum {
		t.Errorf("the answer check refused %+v, want one enum refusal at v[1]", got)
	}
	tb = fixtureTable(t)
	row(tb, "jobs.start").Request = reflect.TypeFor[struct {
		V []valuesWriteByte `json:"v"`
		S valuesWriteByte   `json:"s"`
	}]()
	_, err := httpwire.Derive(described(tb), guardCodes)
	if want := "type httpwire_test.valuesWriteByte has Values, which only a value crossing as text takes; it crosses as a number here"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Derive = %v, want it to hold %q", err, want)
	}
}

type (
	ptrRangeOctet uint8
	boundsOctet   uint8
	countOctet    uint8
	setFalseOctet uint8
	noValuesOctet uint8
	twiceOctet    uint8
	refusalOctet  uint8
	badCaseOctet  uint8
	octetRange    uint8
	octetRanges   []octetRange
	otherOctets   []octetRange
	ptrBytesKeys  map[ptrBytesKey]int
	setOctet      uint8
	rawOctetUnion struct {
		Kind string          `json:"kind"`
		N    json.RawMessage `json:"n,omitempty"`
	}
	rawOctetCase struct {
		N octetRanges `json:"n"`
	}
)

func (*ptrRangeOctet) Range() (lo, hi int64) { return 0, 9 }
func (boundsOctet) Bytes() (lo, hi int)      { return 3, 1 }
func (countOctet) Count() (lo, hi int)       { return 0, 0 }
func (setFalseOctet) Set() bool              { return false }
func (noValuesOctet) Values() []string       { return nil }
func (twiceOctet) Values() []string          { return []string{"a", "a"} }
func (refusalOctet) Refusal() string         { return "Not-A-Code" }
func (badCaseOctet) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[rawSlotCase]()}
}
func (octetRange) Range() (lo, hi int64) { return 0, 9 }
func (setOctet) Set() bool               { return true }
func (rawOctetUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[rawOctetCase]()}
}

func TestDeriveChecksABase64ElementsDeclaration(t *testing.T) {
	const bad = "type httpwire_test.octetRange has a Range, which only a signed integer type takes"
	held := holderOf(reflect.TypeFor[octetRanges]())
	answer := func(typ reflect.Type) func(*httpwire.Table) {
		return edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = typ })
	}
	runRefusals(t, map[string]refusal{
		"in a request":   {edit("jobs.start", func(ep *httpwire.Endpoint) { ep.Request = held }), []string{`row "jobs.start": ` + bad}},
		"in an answer":   {answer(held), []string{`row "job.get": ` + bad}},
		"behind a Null":  {answer(holderOf(reflect.TypeFor[httpwire.Null[octetRanges]]())), []string{`row "job.get": ` + bad}},
		"as a map value": {answer(holderOf(reflect.TypeFor[map[string]octetRanges]())), []string{`row "job.get": ` + bad}},
		"in a Successes answer": {edit("job.get", func(ep *httpwire.Endpoint) {
			ep.Status, ep.Response = http.StatusNoContent, nil
			ep.Successes = []httpwire.Success{{Status: http.StatusOK, Response: held}}
		}), []string{`row "job.get": ` + bad}},
		"in a case member behind a raw slot": {edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Request = holderOf(reflect.TypeFor[rawOctetUnion]())
		}), []string{`row "jobs.start": ` + bad}},
		"in an adapter's event data": {func(tb *httpwire.Table) {
			a := toastAdapter()
			a.Events[0].Data = held
			mountToasts(tb, a)
		}, []string{`row "live.stream": event "toast" (adapter "toasthttp"): ` + bad}},
		"a pointer-receiver Range": {answer(holderOf(reflect.TypeFor[[]ptrRangeOctet]())), []string{onPointer("ptrRangeOctet", "Range")}},
		"crossed Bytes ends":       {answer(holderOf(reflect.TypeFor[[]boundsOctet]())), []string{"type httpwire_test.boundsOctet has Bytes 3 to 1; a bound takes"}},
		"an empty Count":           {answer(holderOf(reflect.TypeFor[[]countOctet]())), []string{"type httpwire_test.countOctet has Count 0 to 0; a bound takes"}},
		"a Set answering false":    {answer(holderOf(reflect.TypeFor[[]setFalseOctet]())), []string{"type httpwire_test.setFalseOctet has Set answering false"}},
		"an empty Values":          {answer(holderOf(reflect.TypeFor[[]noValuesOctet]())), []string{"type httpwire_test.noValuesOctet has Values listing no value"}},
		"a Values listed twice":    {answer(holderOf(reflect.TypeFor[[]twiceOctet]())), []string{`type httpwire_test.twiceOctet has Values listing "a" twice`}},
		"a request's Refusal off the grammar": {edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Request = holderOf(reflect.TypeFor[[]refusalOctet]())
		}), []string{`type httpwire_test.refusalOctet answers Refusal "Not-A-Code", which is not in the code grammar`}},
	})
	twice := reflect.TypeFor[struct {
		V octetRanges `json:"v"`
		W otherOctets `json:"w"`
	}]()
	tb := fixtureTable(t)
	ep := row(tb, "live.stream")
	ep.Events[0].Data = twice
	ep.Events = append(ep.Events, httpwire.Event{Name: "moved", Data: twice})
	_, err := httpwire.Derive(described(tb), guardCodes)
	for _, ev := range []string{"changed", "moved"} {
		if want := `row "live.stream": event "` + ev + `": ` + bad; err == nil || strings.Count(err.Error(), want) != 1 {
			t.Errorf("Derive = %v, want %q once", err, want)
		}
	}
	_, err = httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"job_odd": {Status: http.StatusConflict, Remediation: "Read the job again.", Detail: held},
	})
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("NewCatalog answered %v, want an error holding %q", err, bad)
	}
}

// A walk reports a problem once however many of its positions reach it:
// an element two byte-slice types share, also reached as itself, in either
// order, and a key two map types share.
func TestAWalkReportsAProblemOnce(t *testing.T) {
	const bad = "type httpwire_test.octetRange has a Range, which only a signed integer type takes"
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string
	}{
		"two byte slices, then their element": {reflect.TypeFor[struct {
			A octetRanges `json:"a"`
			B otherOctets `json:"b"`
			E octetRange  `json:"e"`
		}](), bad},
		"the element, then two byte slices": {reflect.TypeFor[struct {
			E octetRange  `json:"e"`
			A octetRanges `json:"a"`
			B otherOctets `json:"b"`
		}](), bad},
		"two maps sharing a key": {reflect.TypeFor[struct {
			M map[ptrBytesKey]int `json:"m"`
			N ptrBytesKeys        `json:"n"`
		}](), onPointer("ptrBytesKey", "Bytes")},
	} {
		for side, mutate := range map[string]func(*httpwire.Endpoint){
			"jobs.start": func(ep *httpwire.Endpoint) { ep.Request = tc.typ },
			"job.get":    func(ep *httpwire.Endpoint) { ep.Response = tc.typ },
		} {
			t.Run(name+", "+side, func(t *testing.T) {
				tb := fixtureTable(t)
				mutate(row(tb, side))
				_, err := httpwire.Derive(described(tb), guardCodes)
				if want := `row "` + side + `": ` + tc.want; err == nil || strings.Count(err.Error(), want) != 1 {
					t.Errorf("Derive = %v, want %q once", err, want)
				}
			})
		}
	}
}

func TestAMapKeysRuleIsNamedOnTheKey(t *testing.T) {
	for name, tc := range map[string]struct {
		row, line string
		set       func(*httpwire.Endpoint, reflect.Type)
		typ       reflect.Type
		also      string // a fragment another line holds, "" for none
	}{
		"Bytes on an answer map's key": {"job.get", onPointer("ptrBytesKey", "Bytes"), func(ep *httpwire.Endpoint, t reflect.Type) { ep.Response = t }, reflect.TypeFor[struct {
			M map[ptrBytesKey]int `json:"m"`
		}](), ""},
		"Bytes on a map key no plan takes": {"job.get", promoted("ifaceKey", "Bytes"), func(ep *httpwire.Endpoint, t reflect.Type) { ep.Response = t }, reflect.TypeFor[struct {
			M map[ifaceKey]int `json:"m"`
		}](), "has map key httpwire_test.ifaceKey, which"},
		"Bytes on a request map's key": {"jobs.start", onPointer("ptrBytesKey", "Bytes"), func(ep *httpwire.Endpoint, t reflect.Type) { ep.Request = t }, reflect.TypeFor[struct {
			M map[ptrBytesKey]int `json:"m"`
		}](), ""},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.set(row(tb, tc.row), tc.typ)
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil {
				t.Fatal("Derive accepted the table")
			}
			want := `httpwire: row "` + tc.row + `": ` + tc.line
			if got := linesHolding(err, tc.line); len(got) != 1 || got[0] != want {
				t.Errorf("Derive = %v, want one line holding the rule, %q", err, want)
			}
			if tc.also != "" && !strings.Contains(err.Error(), tc.also) {
				t.Errorf("Derive = %v, want a line holding %q", err, tc.also)
			}
		})
	}
}

func TestDeriveReportsEachRefusalOnce(t *testing.T) {
	stray := reflect.TypeFor[struct {
		L httpwire.List[job] `json:"l"`
	}]()
	for name, tc := range map[string]struct {
		mutate   func(*httpwire.Table)
		want     string // the line after "httpwire: ", or its start beside fragment
		fragment string
	}{
		// Built with StructOf, since vet refuses a repeated json tag in a
		// struct literal.
		"three query fields of one name": {query(reflect.StructOf([]reflect.StructField{
			{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"q,omitempty"`},
			{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"q,omitempty"`},
			{Name: "C", Type: reflect.TypeFor[string](), Tag: `json:"q,omitempty"`},
		})), `row "job.get": Query field "q" is declared twice`, ""},
		"three headers of one name": {headers(reflect.TypeFor[struct {
			A string `header:"X-Mode"`
			B string `header:"X-Mode"`
			C string `header:"X-Mode"`
		}]()), `row "jobs.list": Headers field "X-Mode" is declared twice`, ""},
		"a stray List in the answer and a success": {edit("job.get", func(ep *httpwire.Endpoint) {
			ep.Response, ep.Successes = stray, []httpwire.Success{{Status: http.StatusAccepted, Response: stray}}
		}), `row "job.get": answer type `, "carries a List its page rules do not read"},
		"a Refusal code a query field and a request member share (a control)": {edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Query = reflect.TypeFor[struct {
				C codeRefusal `json:"c"`
			}]()
			ep.Request = reflect.TypeFor[struct {
				C codeRefusal `json:"c"`
			}]()
		}), `row "jobs.start": type httpwire_test.codeRefusal answers Refusal "some_code", which is neither a field code nor in the row's union`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.mutate(tb)
			_, err := httpwire.Derive(described(tb), guardCodes)
			want := "httpwire: " + tc.want
			key := tc.want
			if tc.fragment != "" {
				key = tc.fragment
			}
			got := linesHolding(err, key)
			if len(got) != 1 || tc.fragment == "" && got[0] != want || !strings.HasPrefix(got[0], want) {
				t.Errorf("Derive = %v, want one line %q", err, want)
			}
		})
	}
	err := httpwire.CheckHeaders(reflect.TypeFor[struct {
		A string `header:"X-Mode"`
		B string `header:"X-Mode"`
		C string `header:"X-Mode"`
	}]())
	if want := `Headers field "X-Mode" is declared twice`; !slices.Equal(linesHolding(err, want), []string{want}) {
		t.Errorf("CheckHeaders = %v, want the line %q once", err, want)
	}
	// Two fields naming one header httpwire owns, or one Fetch forbids, are
	// two places to fix.
	for header, rule := range map[string]string{"Host": "httpwire or the platform owns", "Sec-Fetch-Mode": "a browser's Fetch forbids a script to set"} {
		err := httpwire.CheckHeaders(reflect.StructOf([]reflect.StructField{
			{Name: "A", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(`header:"` + header + `"`)},
			{Name: "B", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(`header:"` + header + `"`)},
		}))
		stem := `Headers field "` + header + `" names a header `
		want := []string{stem + rule + ` (Go field A)`, stem + rule + ` (Go field B)`}
		if got := linesHolding(err, stem); !slices.Equal(got, want) {
			t.Errorf("CheckHeaders = %v, want exactly the lines %q", err, want)
		}
	}
}

func linesHolding(err error, fragment string) []string {
	if err == nil {
		return nil
	}
	return slices.DeleteFunc(strings.Split(err.Error(), "\n"), func(l string) bool { return !strings.Contains(l, fragment) })
}

func TestAPartTypeIsCheckedOnceAsAPartAndOnceAsAField(t *testing.T) {
	tb := fixtureTable(t)
	ep := row(tb, "job.get")
	ep.Params, ep.Query = reflect.TypeFor[sharedPart](), reflect.TypeFor[sharedPart]()
	ep.Headers = reflect.TypeFor[struct {
		A sharedPart `header:"X-Shared-A"`
		B sharedPart `header:"X-Shared-B"`
	}]()
	_, err := httpwire.Derive(described(tb), guardCodes)
	if err == nil {
		t.Fatal("Derive accepted the table")
	}
	for _, want := range []string{onPart("sharedPart", "Range"), onPointer("sharedPart", "Range"), `type httpwire_test.sharedPart answers Refusal "Not-A-Code", which is not in the code grammar`} {
		if n := strings.Count(err.Error(), want); n != 1 {
			t.Errorf("Derive names %q %d times, want once: %v", want, n, err)
		}
	}
}

func servedAnswer[R any](v R) func(*testing.T) (reflect.Type, string) {
	return func(t *testing.T) (reflect.Type, string) {
		t.Helper()
		c := newCase(t)
		ep := row(c.tb, "events.wait")
		ep.Response, ep.Successes = reflect.TypeFor[R](), nil
		c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (R, error) { return v, nil })
		rec := serve(c.mustBuild(t), http.MethodGet, "/api/events/wait", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("answered %d %s", rec.Code, rec.Body)
		}
		return reflect.TypeFor[R](), strings.TrimSuffix(rec.Body.String(), "\n")
	}
}

type listCaseByte uint8

func (listCaseByte) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"paged": reflect.TypeFor[struct {
		Page httpwire.List[string] `json:"page"`
	}]()}
}

func TestABase64ByteSliceCarriesNoStrayList(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "job.get").Response = holderOf(reflect.TypeFor[[]listCaseByte]())
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want the answer taken", err)
	}
}

func TestTheAnswerCheckTakesWhatTheWriterWritesForAByteSlice(t *testing.T) {
	for _, tc := range []struct {
		serve func(*testing.T) (reflect.Type, string)
		want  string
	}{
		{servedAnswer(struct{ V []textByte }{[]textByte{1, 2}}), `["o1","o2"]`},
		{servedAnswer(struct{ V []writeByte }{[]writeByte{1, 2}}), `["o1","o2"]`},
		{servedAnswer(struct{ V []ptrWriteByte }{[]ptrWriteByte{1, 2}}), `["o1","o2"]`},
		{servedAnswer(struct{ V []readByte }{[]readByte{1, 2}}), `"AQI="`},
		{servedAnswer(struct{ V []plainByte }{[]plainByte{1, 2}}), `"AQI="`},
	} {
		typ, b := tc.serve(t)
		if b != `{"V":`+tc.want+`}` {
			t.Errorf("%v: the row writes %s, want {\"V\":%s}", typ, b, tc.want)
			continue
		}
		if got := httpwire.CheckAnswerAs(typ, []byte(b)); len(got) != 0 {
			t.Errorf("%v: the answer check refuses what the row writes: %+v", typ, got)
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
