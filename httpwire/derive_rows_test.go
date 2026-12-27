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
	byID := httpwire.Endpoint{Name: "jobs.cancel", Method: http.MethodPost, Path: "/jobs/{id}", Params: jobs}
	current := httpwire.Endpoint{Name: "jobs.current", Method: http.MethodPost, Path: "/jobs/current"}
	for name, rows := range map[string][]httpwire.Endpoint{
		"a wildcard then a literal": {byID, current},
		"a literal then a wildcard": {current, byID},
		"neither more specific": {
			{Name: "jobs.cancel", Method: http.MethodPost, Path: "/jobs/{id}/zq9canary", Params: jobs},
			{Name: "job.cancel", Method: http.MethodPost, Path: "/jobs/zq9canary/{id}", Params: jobs},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			for _, ep := range rows {
				addRow(ep)(tb)
			}
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil || !strings.Contains(err.Error(), `"`+rows[0].Name+`"`) || !strings.Contains(err.Error(), `"`+rows[1].Name+`"`) || !strings.Contains(err.Error(), "overlap") {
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

// namedJob is a pointer under a name of its own.
type namedJob *job

// Derive refuses an answer that is a pointer, whose nil would answer null,
// and one reaching List through a pointer, since the bounds a page is held
// to read the value itself.
func TestDeriveRefusesAPointerAnswer(t *testing.T) {
	const null = "is a pointer, whose nil would answer null, which the document does not allow; declare "
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string
	}{
		"an embedded pointer":       {reflect.TypeFor[listByPointer](), "embedded through a pointer"},
		"a pointer to a List":       {reflect.TypeFor[*httpwire.List[job]](), null + "httpwire.List["},
		"a pointer to a plain type": {reflect.TypeFor[*job](), null + "httpwire_test.job"},
		"a named pointer":           {reflect.TypeFor[namedJob](), null + "httpwire_test.job"},
	} {
		t.Run(name, func(t *testing.T) {
			for part, set := range map[string]func(*httpwire.Endpoint){
				"the first answer": func(ep *httpwire.Endpoint) { ep.Response = tc.typ },
				"a further answer": func(ep *httpwire.Endpoint) {
					ep.Response, ep.Status = nil, http.StatusNoContent
					ep.Successes = []httpwire.Success{{Status: http.StatusOK, Response: tc.typ}}
				},
			} {
				tb := fixtureTable(t)
				set(row(tb, "job.get"))
				if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s: Derive = %v, want a refusal holding %q", part, err, tc.want)
				}
			}
		})
	}
}

type tinyCount int8

func (tinyCount) Range() (lo, hi int64) { return 0, 200 }

type tinyHeaders struct {
	Count tinyCount `header:"X-Count"`
}

// A Range its Go type cannot hold would publish values the binder refuses.
func TestCheckHeadersRefusesARangePastItsType(t *testing.T) {
	if err := httpwire.CheckHeaders(reflect.TypeFor[tinyHeaders]()); err == nil || !strings.Contains(err.Error(), "Range") {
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
	row(tb, "job.get").Response = reflect.TypeFor[answer]()
	if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), "Range") {
		t.Errorf("Derive = %v, want the answer's Range past int8 refused", err)
	}
}
