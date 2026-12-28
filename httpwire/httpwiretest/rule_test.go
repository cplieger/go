package httpwiretest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

type box struct {
	Host   jobID   `json:"host"`
	Access []jobID `json:"access,omitempty"`
	Memory int32   `json:"memory"`
	Root   bool    `json:"root,omitempty"`
}

// boxRule says what a box may be, resting on what over and root name.
func boxRule(over, root []string) func(*httpwire.Findings, box) {
	return func(f *httpwire.Findings, b box) {
		if b.Host == "small" && b.Memory > 4 {
			f.Refuse("memory", "over_host", over...)
		}
		if b.Root {
			f.Close("access", "*", "needs_a_list", root...)
		}
	}
}

func TestRuleHoldsAFindingToWhatItRestsOn(t *testing.T) {
	stored, sent := box{Host: "big", Memory: 2, Access: []jobID{"*"}}, box{Host: "small", Memory: 8, Access: []jobID{"*"}, Root: true}
	for name, tc := range map[string]struct {
		over, root []string
		want       string
	}{
		"all named":              {[]string{"memory", "host"}, []string{"access", "root"}, ""},
		"nothing named":          {nil, nil, ""},
		"the host is left out":   {[]string{"memory"}, nil, `over_host at memory rests on ["memory"] and hangs on host too`},
		"the memory is left out": {[]string{"host"}, nil, `over_host at memory rests on ["host"] and hangs on memory too`},
		"the right is left out":  {nil, []string{"access"}, `needs_a_list at access, closing "*", rests on ["access"] and hangs on root too`},
	} {
		for _, was := range []*box{nil, &stored} {
			r := record(t, func(tb testing.TB) { httpwiretest.Rule(tb, was, sent, boxRule(tc.over, tc.root)) })
			if tc.want == "" && len(r.failures) != 0 || tc.want != "" && !r.failed(tc.want) {
				t.Errorf("%s, something new %v: Rule failed with %q, want %q", name, was == nil, r.failures, tc.want)
			}
		}
	}
}

// boxes serves boxes.set, whose check runs with the rule of its own that
// differs where the test says so.
func boxes(t *testing.T, save, check func(*httpwire.Findings, box)) *httpwire.API {
	t.Helper()
	specs := map[errcode.Code]httpwire.Spec{}
	for _, c := range []errcode.Code{"over_host", "needs_a_list"} {
		specs[c] = httpwire.Spec{Status: http.StatusUnprocessableEntity, Remediation: "Choose another one.", NoEffect: true}
	}
	tb := &httpwire.Table{Prefix: "/api", Catalog: newCatalog(t, specs), Endpoints: []httpwire.Endpoint{{
		Name: "boxes.set", Method: http.MethodPost, Path: "/boxes/set", Summary: "Set a box", Description: "Sets a box.",
		Request: reflect.TypeFor[box](), Access: httpwire.Access{Class: httpwire.Public}, Codes: []errcode.Code{"over_host", "needs_a_list"}, Check: true,
	}}}
	d, err := httpwire.Derive(described(tb), nil)
	if err != nil {
		t.Fatal(err)
	}
	api, err := httpwire.New(tb, []httpwire.Binding{
		httpwire.Bind("boxes.set", func(ctx context.Context, c httpwire.Call[none, none, box, none]) (httpwire.None, error) {
			return httpwire.None{}, httpwire.FindingsOf(ctx, nil, c.Body, save).Refusal()
		}),
		httpwire.BindCheck("boxes.set", func(ctx context.Context, c httpwire.Call[none, none, box, none]) (httpwire.Checked, error) {
			return httpwire.FindingsOf(ctx, nil, c.Body, check).Answer()
		}),
	}, httpwire.WithSchema(tableDoc(t, d)))
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func TestCheckHoldsTheCheckToItsSave(t *testing.T) {
	rule := boxRule(nil, nil)
	nothing := func(*httpwire.Findings, box) {}
	for name, tc := range map[string]struct {
		check      func(*httpwire.Findings, box)
		body, want string
	}{
		"both refuse":                            {rule, `{"host":"small","memory":8}`, ""},
		"both let it pass":                       {rule, `{"host":"big","memory":8}`, ""},
		"both miss a field":                      {rule, `{"host":"small"}`, ""},
		"a field is missing and a choice closed": {rule, `{"host":"small","access":["*"],"root":true}`, ""},
		"both cannot read":                       {rule, `[]`, ""},
		"the check is blind":                     {nothing, `{"host":"small","memory":8}`, "want the same fields refused"},
	} {
		api := boxes(t, rule, tc.check)
		save := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/boxes/set", strings.NewReader(tc.body))
		save.Header.Set("Content-Type", "application/json")
		save.Header.Set("Wire-Version", "1.0")
		r := record(t, func(tb testing.TB) { httpwiretest.Check(tb, api, save) })
		if tc.want == "" && len(r.failures) != 0 || tc.want != "" && !r.failed(tc.want) {
			t.Errorf("%s: Check failed with %q, want %q", name, r.failures, tc.want)
		}
	}
	r := record(t, func(tb testing.TB) {
		httpwiretest.Check(tb, boxes(t, rule, rule), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/boxes/other", http.NoBody))
	})
	if !r.fatal || !r.failed("no row with a Check") {
		t.Errorf("Check of another address: %q, want it refused", r.failures)
	}
}

type (
	size struct {
		Memory int32 `json:"memory"`
		Host   jobID `json:"host"`
	}
	nested struct {
		size

		Limits size `json:"limits"`
	}
)

func TestRuleLooksIntoStructs(t *testing.T) {
	sent := nested{size: size{8, "small"}, Limits: size{8, "small"}}
	rule := func(inner, outer []string) func(*httpwire.Findings, nested) {
		return func(f *httpwire.Findings, n nested) {
			if n.Limits.Memory > 4 && n.Limits.Host == "small" {
				f.Refuse("limits.memory", "over_host", inner...)
			}
			if n.Memory > 4 && n.Host == "small" {
				f.Refuse("memory", "over_host", outer...)
			}
		}
	}
	both := []string{"limits.memory", "limits.host"}
	if r := record(t, func(tb testing.TB) { httpwiretest.Rule(tb, nil, sent, rule(both, []string{"memory", "host"})) }); len(r.failures) != 0 {
		t.Errorf("a rule that names all: %q", r.failures)
	}
	if r := record(t, func(tb testing.TB) { httpwiretest.Rule(tb, nil, sent, rule(both[:1], nil)) }); !r.failed("hangs on limits.host too") {
		t.Errorf("a rule that leaves out a field of a struct: %q", r.failures)
	}
}
