package httpwire_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

type (
	checkedWrapper struct {
		*httpwire.Checked[checkedItem]
	}
	deepChecked struct {
		checkedWrapper
	}
	countN struct{ N int64 }
	countM struct{ N int64 }
	// ambiguous embeds two structs naming one JSON member at one depth,
	// which encoding/json drops.
	ambiguous struct {
		countN
		countM
	}
)

// Derive refuses an answer reaching Checked or List through any number of
// pointers or a pointer embedded at any depth.
func TestDeriveRefusesADeepPointerAnswer(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"a pointer to a pointer": reflect.TypeFor[**httpwire.Checked[checkedItem]](),
		"an embedded wrapper":    reflect.TypeFor[deepChecked](),
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "jobs.get").Response = typ
			if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), "pointer") {
				t.Errorf("Derive = %v, want a pointer refusal", err)
			}
		})
	}
}

// Derive refuses a request type two of whose embedded structs name one
// JSON member at one depth: encoding/json ignores both, so a required
// member would pass validation and reach the handler as its zero value.
func TestDeriveRefusesAnAmbiguousMember(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "settings.save").Request = reflect.TypeFor[ambiguous]()
	if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), `"N"`) {
		t.Errorf("Derive = %v, want the ambiguous member N refused", err)
	}
}

type quotedPtr struct {
	N *itemNum `json:"n,string,omitempty"`
}

// A pointer ,string integer is held to its type's Range like a value one.
func TestAPointerQuotedIntegerMeetsItsRange(t *testing.T) {
	fields := httpwire.CheckBodyAs(reflect.TypeFor[quotedPtr](), []byte(`{"n":"101"}`))
	if len(fields) != 1 || fields[0].Code != "range" {
		t.Errorf("fields %+v, want n refused as range", fields)
	}
}

type numberDetail struct {
	N json.Number `json:"n"`
}

// A detail holding a number no float64 holds is refused at the writer, so
// the TypeScript reader, which would read Infinity, never sees one.
func TestADetailNumberPastFloat64IsRefused(t *testing.T) {
	c := httpwire.NewCatalog()
	if err := c.Add("slot_full", httpserver.CodeSpec{Status: http.StatusConflict, Remediation: "Pick another."}); err != nil {
		t.Fatal(err)
	}
	if err := httpwire.SetDetail[numberDetail](c, "slot_full"); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]httpserver.ErrorCode{"3": "slot_full", "1e400": "internal_error", "-1e400": "internal_error"} {
		rec := httptest.NewRecorder()
		c.WriteError(rec, nil, &httpwire.Error{Code: "slot_full", Detail: numberDetail{N: json.Number(n)}})
		if env := envelopeOf(t, rec); env.Code != want {
			t.Errorf("a detail number %s answered %s, want %s", n, env.Code, want)
		}
	}
}
