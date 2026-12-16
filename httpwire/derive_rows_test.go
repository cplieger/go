package httpwire_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// Derive refuses two rows of one method whose patterns can match one
// request, in either order, since a call built for one would reach the
// other's handler, and two patterns ServeMux refuses together, since
// neither is more specific; rows of two methods pass. The error names both
// rows, never a path.
func TestDeriveRefusesOverlappingRoutes(t *testing.T) {
	jobs := reflect.TypeFor[jobParams]()
	byID := httpwire.Endpoint{Name: "jobs.stop", Method: http.MethodPost, Path: "/jobs/{id}", Params: jobs}
	current := httpwire.Endpoint{Name: "jobs.current", Method: http.MethodPost, Path: "/jobs/current"}
	for name, rows := range map[string][]httpwire.Endpoint{
		"a wildcard then a literal": {byID, current},
		"a literal then a wildcard": {current, byID},
		"neither more specific": {
			{Name: "jobs.stop", Method: http.MethodPost, Path: "/jobs/{id}/zq9canary", Params: jobs},
			{Name: "jobs.current", Method: http.MethodPost, Path: "/jobs/zq9canary/{id}", Params: jobs},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			for _, ep := range rows {
				addRow(ep)(tb)
			}
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil || !strings.Contains(err.Error(), `"jobs.stop"`) || !strings.Contains(err.Error(), `"jobs.current"`) || !strings.Contains(err.Error(), "overlap") {
				t.Errorf("Derive = %v, want the two rows refused as overlapping", err)
			}
			if err != nil && (strings.Contains(err.Error(), "zq9canary") || strings.Contains(err.Error(), "/jobs")) {
				t.Errorf("error %q quotes a path", err)
			}
		})
	}
	t.Run("two methods", func(t *testing.T) {
		tb := fixtureTable(t)
		addRow(current)(tb)
		if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
			t.Errorf("Derive = %v, want POST /jobs/current beside GET /jobs/{id} accepted", err)
		}
	})
}

// listByPointer embeds a pointer to List, which the bound walk would not
// reach.
type listByPointer struct {
	*httpwire.List[job]
}

// Derive refuses an answer reaching List through a pointer, since the
// bounds a page is held to read the value itself.
func TestDeriveRefusesAPointerAnswer(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"an embedded pointer":       reflect.TypeFor[listByPointer](),
		"a pointer to a List":       reflect.TypeFor[*httpwire.List[job]](),
		"a pointer to a plain type": nil,
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			if typ != nil {
				row(tb, "jobs.get").Response = typ
			} else {
				row(tb, "jobs.get").Response = reflect.TypeFor[*job]()
			}
			_, err := httpwire.Derive(described(tb), guardCodes)
			if refused := err != nil && strings.Contains(err.Error(), "pointer"); refused != (typ != nil) {
				t.Errorf("Derive = %v, want a pointer refusal %v", err, typ != nil)
			}
		})
	}
}

// A DocumentBinding serves the document at 200 with no-store, so New
// refuses it on a row declaring another status.
func TestDocumentBindingRefusesAnotherStatus(t *testing.T) {
	for name, edit := range map[string]func(*httpwire.Endpoint){
		"a 201": func(ep *httpwire.Endpoint) { ep.Status = http.StatusCreated },
	} {
		t.Run(name, func(t *testing.T) {
			tb := documentTable("")
			for i := range tb.Endpoints {
				if tb.Endpoints[i].Name == "meta.document" {
					edit(&tb.Endpoints[i])
				}
			}
			if _, err := httpwire.New(described(tb), documentBindings(), httpwire.WithSchema(documentDoc(""))); err == nil || !strings.Contains(err.Error(), "DocumentBinding") {
				t.Errorf("New = %v, want the DocumentBinding refused", err)
			}
		})
	}
}

type tinyCount int8

func (tinyCount) Range() (lo, hi int64) { return 0, 200 }

type tinyHeaders struct {
	Count tinyCount `header:"X-Count"`
}

// Derive refuses a Range its Go type cannot hold, which would publish
// values the binder refuses.
func TestDeriveRefusesARangePastItsType(t *testing.T) {
	if err := httpwire.CheckHeaders(reflect.TypeFor[tinyHeaders](), ""); err == nil || !strings.Contains(err.Error(), "Range") {
		t.Errorf("CheckHeaders = %v, want the Range past int8 refused", err)
	}
}

// Derive refuses a Range its type cannot hold on a response type too, whose
// schema a generator publishes.
func TestDeriveRefusesARangePastItsTypeInAnAnswer(t *testing.T) {
	type answer struct {
		Count tinyCount `json:"count"`
	}
	tb := fixtureTable(t)
	row(tb, "jobs.get").Response = reflect.TypeFor[answer]()
	if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), "Range") {
		t.Errorf("Derive = %v, want the answer's Range past int8 refused", err)
	}
}
