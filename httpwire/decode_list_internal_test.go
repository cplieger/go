package httpwire

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/cplieger/go/core/errcode"
)

type picked []string

func (picked) Count() (lo, hi int) { return 2, 3 }
func (picked) Refusal() string     { return "pick_two" }

func TestAQueryListIsRefusedUnderTheCodeItsTypeNames(t *testing.T) {
	type query struct {
		Paths picked `json:"path"`
	}
	for sent, want := range map[string]errcode.Field{
		"":                            {Path: "path", Code: "pick_two"},
		"path=a":                      {Path: "path", Code: "pick_two"},
		"path=a&path=b&path=c&path=d": {Path: "path[3]", Code: errcode.FieldRange, Range: span(2, 3, errcode.RangeItems)},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/things?"+sent, http.NoBody)
		_, got := decodeQuery(r, &Endpoint{Query: reflect.TypeFor[query]()})
		if !reflect.DeepEqual(got, []errcode.Field{want}) {
			t.Errorf("%q: %+v, want %+v", sent, got, want)
		}
	}
}
