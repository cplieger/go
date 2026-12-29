package httpwiretest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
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

type (
	hostName string
	inner    struct {
		Mode jobID `json:"mode"`
		Size int32 `json:"size"`
	}
	outer struct {
		Name    hostName             `json:"name,omitempty"`
		Pointer *inner               `json:"pointer,omitempty"`
		Null    httpwire.Null[inner] `json:"null,omitzero"`
		Self    *outer               `json:"-"`
	}
)

func (hostName) Refusal() string { return "not_a_host" }

func (n *hostName) UnmarshalText(b []byte) error {
	if string(b) == "?" {
		return errNoHost
	}
	*n = hostName(b)
	return nil
}

var errNoHost = errors.New("no host")

func TestRuleLooksBehindPointersAndNull(t *testing.T) {
	size := inner{Mode: "wide", Size: 9}
	sent := outer{Pointer: &size, Null: httpwire.Null[inner]{V: size, Valid: true}}
	for name, rule := range map[string]func(*httpwire.Findings, outer){
		"hangs on pointer.size too": func(f *httpwire.Findings, o outer) {
			if o.Pointer != nil && o.Pointer.Mode == "wide" && o.Pointer.Size > 4 {
				f.Refuse("pointer.mode", "over_host", "pointer.mode")
			}
		},
		"hangs on null.size too": func(f *httpwire.Findings, o outer) {
			if o.Null.Valid && o.Null.V.Mode == "wide" && o.Null.V.Size > 4 {
				f.Refuse("null.mode", "over_host", "null.mode")
			}
		},
		"it names a field the body does not have": func(f *httpwire.Findings, _ outer) { f.Refuse("title", "over_host") },
	} {
		if r := record(t, func(tb testing.TB) { httpwiretest.Rule(tb, nil, sent, rule) }); !r.failed(name) {
			t.Errorf("Rule failed with %q, want %q", r.failures, name)
		}
	}
	whole := func(f *httpwire.Findings, o outer) {
		if o.Pointer != nil && o.Pointer.Size > 4 {
			f.Refuse("pointer.mode", "over_host", "pointer")
		}
	}
	if r := record(t, func(tb testing.TB) { httpwiretest.Rule(tb, nil, sent, whole) }); len(r.failures) != 0 || size.Size != 9 {
		t.Errorf("a rule that names the whole: %q, and the value is now %+v", r.failures, size)
	}
}

// A type may refuse with a code of the row, and a rule with one of errcode's:
// only the first stops a save before its rule.
func TestCheckTellsATypeFromARule(t *testing.T) {
	limit := errcode.Range{Min: new(int64(1)), Of: errcode.RangeValue}
	named := func(also bool) func(*httpwire.Findings, outer) {
		return func(f *httpwire.Findings, o outer) {
			if o.Pointer != nil && o.Pointer.Size == 0 {
				f.RefuseRange("pointer.size", limit)
			}
			if also && o.Pointer != nil && o.Pointer.Mode == "" {
				f.Refuse("pointer.mode", "required")
			}
		}
	}
	for name, tc := range map[string]struct {
		check func(*httpwire.Findings, outer)
		body  string
		fails bool
	}{
		"a type and the rule":             {named(true), `{"name":"?","pointer":{"mode":"","size":0}}`, false},
		"a check that says more":          {named(true), `{"pointer":{"mode":"","size":0}}`, true},
		"a check that says what the save": {named(false), `{"pointer":{"mode":"","size":0}}`, false},
	} {
		api := outers(t, named(false), tc.check)
		save := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/outers/set", strings.NewReader(tc.body))
		save.Header.Set("Content-Type", "application/json")
		save.Header.Set("Wire-Version", "1.0")
		if r := record(t, func(tb testing.TB) { httpwiretest.Check(tb, api, save) }); (len(r.failures) != 0) != tc.fails {
			t.Errorf("%s: Check failed with %q, want it to fail %v", name, r.failures, tc.fails)
		}
	}
}

func outers(t *testing.T, save, check func(*httpwire.Findings, outer)) *httpwire.API {
	t.Helper()
	refusal := httpwire.Spec{Status: http.StatusUnprocessableEntity, Remediation: "Choose another one.", NoEffect: true}
	tb := &httpwire.Table{Prefix: "/api", Catalog: newCatalog(t, map[errcode.Code]httpwire.Spec{"not_a_host": refusal}), Endpoints: []httpwire.Endpoint{{
		Name: "outers.set", Method: http.MethodPost, Path: "/outers/set", Summary: "Set", Description: "Sets.",
		Request: reflect.TypeFor[outer](), Access: httpwire.Access{Class: httpwire.Public}, Codes: []errcode.Code{"not_a_host"}, Check: true,
	}}}
	d, err := httpwire.Derive(described(tb), nil)
	if err != nil {
		t.Fatal(err)
	}
	api, err := httpwire.New(tb, []httpwire.Binding{
		httpwire.Bind("outers.set", func(ctx context.Context, c httpwire.Call[none, none, outer, none]) (httpwire.None, error) {
			return httpwire.None{}, httpwire.FindingsOf(ctx, nil, c.Body, save).Refusal()
		}),
		httpwire.BindCheck("outers.set", func(ctx context.Context, c httpwire.Call[none, none, outer, none]) (httpwire.Checked, error) {
			return httpwire.FindingsOf(ctx, nil, c.Body, check).Answer()
		}),
	}, httpwire.WithSchema(tableDoc(t, d)))
	if err != nil {
		t.Fatal(err)
	}
	return api
}
