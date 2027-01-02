package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

var finding = httpwire.Spec{Finding: true, Remediation: "Choose a profile that the list has."}

func TestNewCatalogRefusesAFindingThatIsAnAnswer(t *testing.T) {
	for name, edit := range map[string]func(*httpwire.Spec){
		"a status":        func(s *httpwire.Spec) { s.Status = http.StatusNotFound },
		"no effect":       func(s *httpwire.Spec) { s.NoEffect = true },
		"before a lookup": func(s *httpwire.Spec) { s.PreLookup = true },
		"a wait":          func(s *httpwire.Spec) { s.RetryAfter = time.Second },
		"a detail":        func(s *httpwire.Spec) { s.Detail = reflect.TypeFor[job]() },
	} {
		s := finding
		edit(&s)
		if _, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"profile_unknown": s}); err == nil || !strings.Contains(err.Error(), `"profile_unknown": a Finding is never an answer`) {
			t.Errorf("with %s: %v, want it refused", name, err)
		}
	}
	for code, s := range map[errcode.Code]httpwire.Spec{"profile_unknown": {Finding: true}, "not_found": finding} {
		if _, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{code: s}); err == nil {
			t.Errorf("%s as %+v is taken", code, s)
		}
	}
}

func TestACatalogTellsAFindingFromAnAnswer(t *testing.T) {
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{"profile_unknown": finding})
	if _, ok := c.Lookup("profile_unknown"); ok {
		t.Error("Lookup holds the finding for an answer")
	}
	if say, ok := c.Finding("profile_unknown"); !ok || say != finding.Remediation {
		t.Errorf("Finding = %q, %v", say, ok)
	}
	for _, code := range []errcode.Code{"not_found", "no_such_code"} {
		if say, ok := c.Finding(code); ok || say != "" {
			t.Errorf("Finding(%s) = %q, %v, want none", code, say, ok)
		}
	}
}

func withFinding(t *testing.T, edits ...func(*httpwire.Table)) *httpwire.Table {
	t.Helper()
	tb := fixtureTable(t)
	tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"profile_unknown": finding})
	for _, edit := range edits {
		edit(tb)
	}
	return described(tb)
}

func TestDeriveSetsFindingsApart(t *testing.T) {
	save := edit("settings.save", func(ep *httpwire.Endpoint) {
		ep.Check, ep.Codes = true, []errcode.Code{"profile_unknown", "job_missing"}
		ep.Findings = []errcode.Code{"by_hand"}
	})
	d, err := httpwire.Derive(withFinding(t, save), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"settings.save", "settings.save.check"} {
		ep := row(d, name)
		if !slices.Equal(ep.Findings, []errcode.Code{"profile_unknown"}) || slices.Contains(ep.Errors, "profile_unknown") || !slices.Contains(ep.Errors, "job_missing") {
			t.Errorf("%s has the findings %q and the errors %q", name, ep.Findings, ep.Errors)
		}
	}
	if ep := row(d, "jobs.start"); len(ep.Findings) != 0 {
		t.Errorf("jobs.start has the findings %q", ep.Findings)
	}
}

func TestDeriveRefusesAFindingInTheWrongPlace(t *testing.T) {
	gone := errors.New("gone")
	for name, tc := range map[string]struct {
		edit func(*httpwire.Table)
		want string
	}{
		"a row whose refusals have no fields": {
			edit("job.get", func(ep *httpwire.Endpoint) { ep.Codes = []errcode.Code{"profile_unknown"} }),
			`row "job.get": "profile_unknown" only stands at a field, and no answer of the row names one`,
		},
		"an error of the app": {
			edit("job.get", func(ep *httpwire.Endpoint) {
				ep.Owners = append(ep.Owners, &httpwire.Owner{Sentinels: map[string]error{"ErrGone": gone}, Codes: []httpwire.OwnerCode{{Err: gone, Code: "profile_unknown"}}})
			}),
			`maps to "profile_unknown", which the catalog marks as a Finding`,
		},
		"a warning with no line": {
			edit("settings.save", func(ep *httpwire.Endpoint) { ep.Check, ep.Warns = true, []errcode.Code{"slow"} }),
			`it warns with "slow", which is not in the catalog`,
		},
	} {
		_, err := httpwire.Derive(withFinding(t, tc.edit), guardCodes)
		if err == nil || strings.Count(err.Error(), tc.want) != 1 {
			t.Errorf("%s: %v, want once %q", name, err, tc.want)
		}
	}
	typed := func(tb *httpwire.Table) {
		tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"some_code": finding})
		edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Codes = append(ep.Codes, "some_code")
			ep.Request = reflect.TypeFor[struct {
				C codeRefusal `json:"c"`
			}]()
		})(tb)
	}
	if _, err := httpwire.Derive(withFinding(t, typed), guardCodes); err != nil {
		t.Errorf("a type that refuses with a finding: %v", err)
	}
	asked := edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Codes = []errcode.Code{"profile_unknown"} })
	if d, err := httpwire.Derive(withFinding(t, asked), guardCodes); err != nil || !slices.Equal(row(d, "jobs.list").Findings, []errcode.Code{"profile_unknown"}) {
		t.Errorf("a finding at a value of a query: %v", err)
	}
	warns := edit("settings.save", func(ep *httpwire.Endpoint) {
		ep.Check, ep.Warns = true, []errcode.Code{"profile_unknown", "job_missing"}
	})
	if _, err := httpwire.Derive(withFinding(t, warns), guardCodes); err != nil {
		t.Errorf("warnings that each have a line: %v", err)
	}
}

type checkedFile struct {
	httpwire.Checked
	Changed []label `json:"changed"`
}

// A check that an app writes itself has its findings in the answer, as one that Derive makes.
func TestDeriveTakesACheckByHand(t *testing.T) {
	check := func(answer reflect.Type) func(*httpwire.Table) {
		return addRow(httpwire.Endpoint{
			Name: "file.look", Method: http.MethodPost, Path: "/file/look", RequestTypes: []string{"application/json"}, Response: answer,
			Codes: []errcode.Code{"profile_unknown"}, Warns: []errcode.Code{"job_missing"},
		})
	}
	for _, answer := range []reflect.Type{reflect.TypeFor[httpwire.Checked](), reflect.TypeFor[checkedFile]()} {
		d, err := httpwire.Derive(withFinding(t, check(answer)), guardCodes)
		if err != nil {
			t.Fatalf("%v: %v", answer, err)
		}
		if ep := row(d, "file.look"); httpwire.FindingsAt(ep) != http.StatusOK || !slices.Equal(ep.Findings, []errcode.Code{"profile_unknown"}) {
			t.Errorf("%v: findings %q at %d", answer, ep.Findings, httpwire.FindingsAt(ep))
		}
	}
	_, err := httpwire.Derive(withFinding(t, check(reflect.TypeFor[job]())), guardCodes)
	for _, want := range []string{"Warns is set only on a row with a Check", `"profile_unknown" only stands at a field`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a row that answers no findings: %v, want %q", err, want)
		}
	}
	twice := func(tb *httpwire.Table) {
		check(reflect.TypeFor[checkedFile]())(tb)
		row(tb, "file.look").Warns = []errcode.Code{"job_missing", "job_missing"}
	}
	if _, err := httpwire.Derive(withFinding(t, twice), guardCodes); err == nil || !strings.Contains(err.Error(), `Warns names "job_missing"`) {
		t.Errorf("a warning named twice: %v", err)
	}
}

// A handler that answers with a finding makes a mistake, so nobody gets a status that no
// document names. At a field of a refusal the same code stands with its words.
func TestAFindingStandsAtAFieldAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		answer  *httpwire.Error
		status  int
		code    errcode.Code
		message string
	}{
		"as the answer": {&httpwire.Error{Code: "over_host", Message: "too much"}, http.StatusInternalServerError, "internal_error", ""},
		"at a field": {
			&httpwire.Error{Code: "invalid_body", Message: "no", Fields: []errcode.Field{{Path: "memory", Code: "over_host"}}},
			http.StatusBadRequest, "invalid_body", "Choose another one.",
		},
	} {
		tb := &httpwire.Table{
			Prefix: "/api", Catalog: newCatalog(t, map[errcode.Code]httpwire.Spec{"over_host": {Finding: true, Remediation: "Choose another one."}}),
			Endpoints: []httpwire.Endpoint{{
				Name: "machines.set", Method: http.MethodPost, Path: "/machines/set", Summary: "Set a machine", Description: "Sets a machine.",
				Request: reflect.TypeFor[machine](), Access: public, Codes: []errcode.Code{"over_host", "invalid_body"},
			}},
		}
		api, err := httpwire.New(described(tb), []httpwire.Binding{
			httpwire.Bind("machines.set", func(context.Context, httpwire.Call[noP, noQ, machine, noH]) (httpwire.None, error) {
				return httpwire.None{}, tc.answer
			}),
		}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		rec := answer(api, request(http.MethodPost, "/api/machines/set", `{"name":"a","host":"big","memory":4}`))
		env := envelopeOf(t, rec)
		if rec.Code != tc.status || env.Code != tc.code {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, env.Code, tc.status, tc.code)
		}
		if tc.message != "" && (len(env.Fields) != 1 || env.Fields[0].Message != tc.message) {
			t.Errorf("%s: fields %+v, want the message %q", name, env.Fields, tc.message)
		}
	}
}
