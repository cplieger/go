package httpwire_test

import (
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type (
	// growing is a list that may grow, in an answer alone.
	growing string
	// closedGrowing, bareGrowing and longGrowing each break one rule of Open.
	closedGrowing string
	bareGrowing   string
	longGrowing   string
	ptrGrowing    string
	growingBody   struct {
		Why  growing            `json:"why"`
		Each map[growing]string `json:"each,omitempty"`
	}
	growingUnion struct {
		Kind growing `json:"kind"`
		Name *label  `json:"name,omitempty"`
	}
	growingCase struct {
		Name label `json:"name"`
	}
	openPart struct{ exportParams }
)

func (growing) Values() []string    { return []string{"stopped", "failed"} }
func (growing) Bytes() (lo, hi int) { return 1, 12 }
func (growing) Open() bool          { return true }

func (closedGrowing) Values() []string    { return []string{"stopped"} }
func (closedGrowing) Bytes() (lo, hi int) { return 1, 12 }
func (closedGrowing) Open() bool          { return false }

func (bareGrowing) Bytes() (lo, hi int) { return 1, 12 }
func (bareGrowing) Open() bool          { return true }

func (longGrowing) Values() []string { return []string{"stopped"} }
func (longGrowing) Open() bool       { return true }

func (ptrGrowing) Values() []string    { return []string{"stopped"} }
func (ptrGrowing) Bytes() (lo, hi int) { return 1, 12 }
func (*ptrGrowing) Open() bool         { return true }

func (growingUnion) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"stopped": reflect.TypeFor[growingCase]()}
}

func (openPart) Open() bool { return true }

// An answer may carry a word its open list lacks, within the type's Bytes;
// a request may not.
func TestAnOpenListLetsAnAnswerSayANewWord(t *testing.T) {
	body := reflect.TypeFor[growingBody]()
	for sent, want := range map[string]struct{ answer, request bool }{
		`{"why":"failed"}`:                       {true, true},
		`{"why":"paused"}`:                       {true, false},
		`{"why":"failed","each":{"paused":"x"}}`: {true, false},
		`{"why":"far too long a word"}`:          {false, false},
		`{"why":""}`:                             {false, false},
		`{"why":7}`:                              {false, false},
	} {
		if got := httpwire.CheckAnswerAs(body, []byte(sent)); (len(got) == 0) != want.answer {
			t.Errorf("an answer %s is refused with %+v, want it taken: %v", sent, got, want.answer)
		}
		if got := httpwire.CheckBodyAs(body, []byte(sent)); (len(got) == 0) != want.request {
			t.Errorf("a request %s is refused with %+v, want it taken: %v", sent, got, want.request)
		}
	}
	if got := httpwire.CheckBodyAs(body, []byte(`{"why":"failed","each":{"stopped":7}}`)); len(got) != 1 || got[0].Path != "each[stopped]" {
		t.Errorf("a wrong value under a listed key is refused with %+v, want it at each[stopped]", got)
	}
	if !httpwire.EnumOpen(reflect.TypeFor[growing]()) || httpwire.EnumOpen(reflect.TypeFor[label]()) || httpwire.EnumOpen(nil) {
		t.Error("EnumOpen names another type than growing open")
	}
}

func TestDeriveRefusesAnOpenThatSaysNothing(t *testing.T) {
	answer := func(t reflect.Type) func(*httpwire.Table) {
		return edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = t })
	}
	runRefusals(t, map[string]refusal{
		"answering false": {answer(holderOf(reflect.TypeFor[closedGrowing]())), []string{"closedGrowing has Open answering false"}},
		"with no Values":  {answer(holderOf(reflect.TypeFor[bareGrowing]())), []string{"bareGrowing has Open and no Values"}},
		"with no Bytes":   {answer(holderOf(reflect.TypeFor[longGrowing]())), []string{"longGrowing has Open and no Bytes"}},
		"with no Bytes, as a key": {answer(reflect.TypeFor[struct {
			M map[longGrowing]string `json:"m"`
		}]()), []string{"longGrowing has Open and no Bytes"}},
		"on the pointer receiver": {answer(holderOf(reflect.TypeFor[ptrGrowing]())), []string{onPointer("ptrGrowing", "Open")}},
		"on a union's tag":        {answer(reflect.TypeFor[growingUnion]()), []string{`growingUnion has Cases tagged "kind" of type httpwire_test.growing, whose Open lets a value name no case`}},
		"on the query":            {edit("job.get", func(ep *httpwire.Endpoint) { ep.Query = reflect.TypeFor[openPart]() }), []string{onPart("openPart", "Open")}},
	})
}
