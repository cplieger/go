package httpwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	memoryGB int
	machine  struct {
		Name       label             `json:"name"`
		Host       label             `json:"host"`
		Access     []label           `json:"access,omitempty"`
		Sites      []site            `json:"sites,omitempty"`
		Labels     map[label]label   `json:"labels,omitempty"`
		Memory     memoryGB          `json:"memory"`
		FullRights bool              `json:"full_rights,omitempty"`
		Outside    bool              `json:"outside,omitempty"`
		Extra      map[string]string `json:"extra,omitempty"`
	}
	site struct {
		Address label `json:"address"`
		Port    port  `json:"port"`
	}
	port       int
	machineRef struct {
		ID label `json:"id"`
	}
)

func (memoryGB) Range() (lo, hi int64) { return 1, 64 }
func (port) Range() (lo, hi int64)     { return 1, 65535 }

var hostMemory = map[label]memoryGB{"big": 32, "small": 4}

func machineRule(f *httpwire.Findings, m machine) {
	if m.FullRights {
		f.Close("access", "*", "needs_a_list")
	}
	if m.Memory > hostMemory[m.Host] {
		f.Refuse("memory", "over_host", "memory", "host")
	}
	for i, s := range m.Sites {
		if strings.HasPrefix(string(s.Address), "http:") {
			f.Refuse("sites["+string(rune('0'+i))+"].address", "in_the_open", "sites")
		}
	}
	if m.Outside {
		f.Warn("reaches_outside")
	}
}

// fields is what a refusal names, by path, and nil for no refusal.
func fields(t *testing.T, err error) map[string]errcode.Code {
	t.Helper()
	if err == nil {
		return nil
	}
	e, ok := errors.AsType[*httpwire.Error](err)
	if !ok || e.Code != "invalid_body" {
		t.Fatalf("Refusal = %v, want an invalid_body", err)
	}
	out := map[string]errcode.Code{}
	for _, f := range e.Fields {
		out[f.Path] = f.Code
	}
	return out
}

func warned(t *testing.T, c httpwire.Checked) map[string]errcode.Code {
	t.Helper()
	out := map[string]errcode.Code{}
	for _, w := range c.Warnings {
		out[w.Field] = w.Code
	}
	return out
}

// What was wrong before a rule came, and nobody has touched, only warns.
func TestFindingsOfAStoredThing(t *testing.T) {
	type codes = map[string]errcode.Code
	legacy := machine{Name: "a", Host: "small", Memory: 8, Access: []label{"*"}, Sites: []site{{"http:x", 1}, {"https:y", 1}}}
	edit := func(f func(*machine)) machine {
		m := legacy
		m.Access, m.Sites = append([]label{}, legacy.Access...), append([]site{}, legacy.Sites...)
		f(&m)
		return m
	}
	for name, tc := range map[string]struct {
		stored       *machine
		sent         machine
		stand, warns codes
	}{
		"something new":                 {nil, legacy, codes{"memory": "over_host", "sites[0].address": "in_the_open"}, codes{}},
		"another field":                 {&legacy, edit(func(m *machine) { m.Name = "b" }), nil, codes{"memory": "over_host", "sites[0].address": "in_the_open"}},
		"a value that gets worse":       {&legacy, edit(func(m *machine) { m.Memory = 16 }), codes{"memory": "over_host"}, codes{"sites[0].address": "in_the_open"}},
		"a field the finding rests on":  {&legacy, edit(func(m *machine) { m.Host = "tiny" }), codes{"memory": "over_host"}, codes{"sites[0].address": "in_the_open"}},
		"repaired":                      {&legacy, edit(func(m *machine) { m.Host = "big" }), nil, codes{"sites[0].address": "in_the_open"}},
		"an entry added":                {&legacy, edit(func(m *machine) { m.Sites = append(m.Sites, site{"https:z", 1}) }), codes{"sites[0].address": "in_the_open"}, codes{"memory": "over_host"}},
		"another right for every place": {&legacy, edit(func(m *machine) { m.FullRights = true }), codes{"access": "needs_a_list"}, codes{"memory": "over_host", "sites[0].address": "in_the_open"}},
		"a list that was never made":    {&machine{Name: "a", Host: "big", Memory: 8}, machine{Name: "b", Host: "big", Memory: 8, Sites: []site{}}, nil, codes{}},
	} {
		t.Run(name, func(t *testing.T) {
			f := httpwire.FindingsOf(t.Context(), tc.stored, tc.sent, machineRule)
			if got := fields(t, f.Refusal()); !reflect.DeepEqual(got, tc.stand) {
				t.Errorf("the save refuses %v, want %v", got, tc.stand)
			}
			c, err := f.Answer()
			if got := warned(t, c); err != nil || !reflect.DeepEqual(got, tc.warns) {
				t.Errorf("the check warns of %v, %v, want %v", got, err, tc.warns)
			}
			for at, code := range tc.stand {
				if c.Fields[at].Code != code {
					t.Errorf("the check says %+v of %s, want %s", c.Fields[at], at, code)
				}
			}
		})
	}
}

// A closed value is refused where it was chosen, and named where it was not.
func TestACloseIsSaidOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		access []label
		code   errcode.Code
	}{"chosen": {[]label{"a", "*"}, "needs_a_list"}, "not chosen": {[]label{"a"}, ""}} {
		t.Run(name, func(t *testing.T) {
			f := httpwire.FindingsOf(t.Context(), nil, machine{Host: "big", Memory: 1, FullRights: true, Access: tc.access}, machineRule)
			c, err := f.Answer()
			got := c.Fields["access"]
			if err != nil || got.Code != tc.code || len(got.Closed) != 1 || string(got.Closed[0].Value) != `"*"` || got.Closed[0].Code != "needs_a_list" {
				t.Errorf("access is %+v, %v, want the code %q and * closed", got, err, tc.code)
			}
			if (f.Refusal() != nil) != (tc.code != "") {
				t.Errorf("Refusal = %v", f.Refusal())
			}
		})
	}
}

// A rule that names a field or a code nobody has fails its request, since the
// form would stay open for a save that is refused.
func TestAMistakeOfARuleFailsTheRequest(t *testing.T) {
	for name, rule := range map[string]func(*httpwire.Findings, machine){
		"a field that is not there": func(f *httpwire.Findings, _ machine) { f.Refuse("memroy", "over_host") },
		"one it rests on":           func(f *httpwire.Findings, _ machine) { f.Refuse("memory", "over_host", "memory", "hosts") },
		"below a text":              func(f *httpwire.Findings, _ machine) { f.Refuse("name.first", "over_host") },
		"an entry by a name":        func(f *httpwire.Findings, _ machine) { f.Refuse("sites[a].port", "over_host") },
		"an entry with no end":      func(f *httpwire.Findings, _ machine) { f.Refuse("sites[0", "over_host") },
		"no field":                  func(f *httpwire.Findings, _ machine) { f.Refuse("", "over_host") },
		"a value JSON cannot hold":  func(f *httpwire.Findings, _ machine) { f.Close("access", make(chan int), "over_host") },
	} {
		t.Run(name, func(t *testing.T) {
			f := httpwire.FindingsOf(t.Context(), nil, machine{}, rule)
			if err := f.Refusal(); err == nil {
				t.Error("Refusal = nil, want the request to fail")
			} else if _, ok := errors.AsType[*httpwire.Error](err); ok {
				t.Errorf("Refusal = %v, want no refusal of the caller", err)
			}
			if _, err := f.Answer(); err == nil {
				t.Error("Answer has no error, want the request to fail")
			}
		})
	}
	for at, want := range map[string]string{"sites[12].port": "sites[12].port", "labels[x.y]": "labels", "extra[X-App]": "extra", "sites": "sites"} {
		f := httpwire.FindingsOf(t.Context(), nil, machine{}, func(f *httpwire.Findings, _ machine) { f.Refuse(at, "required") })
		if got := fields(t, f.Refusal()); got[want] != "required" {
			t.Errorf("Refuse(%q) gives %v", at, got)
		}
	}
}

// machines is an API whose save and check run machineRule over stored.
func machines(t *testing.T, stored *machine, log *[]string) *httpwire.API {
	return machinesUnder(t, machineRule, stored, log)
}

func machinesUnder(t *testing.T, rule func(*httpwire.Findings, machine), stored *machine, log *[]string) *httpwire.API {
	t.Helper()
	specs := map[errcode.Code]httpwire.Spec{}
	for _, c := range []errcode.Code{"over_host", "needs_a_list", "reaches_outside"} {
		specs[c] = httpwire.Spec{Finding: true, Remediation: "Choose another one."}
	}
	specs["in_the_open"] = httpwire.Spec{Status: http.StatusUnprocessableEntity, Remediation: "Choose another one.", NoEffect: true}
	specs["machine_missing"] = httpwire.Spec{Status: http.StatusNotFound, Remediation: "Read the machines.", NoEffect: true}
	tb := &httpwire.Table{
		Prefix: "/api", Catalog: newCatalog(t, specs),
		Endpoints: []httpwire.Endpoint{{
			Name: "machines.set", Method: http.MethodPost, Path: "/machines/{id}/set", Summary: "Set a machine", Description: "Sets a machine.",
			Params: reflect.TypeFor[machineRef](), Request: reflect.TypeFor[machine](), Access: public,
			Codes: []errcode.Code{"over_host", "in_the_open", "needs_a_list", "machine_missing"},
			Check: true, Warns: []errcode.Code{"reaches_outside"},
		}},
	}
	find := func(id label) error {
		if id == "gone" {
			return &httpwire.Error{Code: "machine_missing", Message: "no such machine"}
		}
		return nil
	}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("machines.set", func(ctx context.Context, c httpwire.Call[machineRef, noQ, machine, noH]) (httpwire.None, error) {
			if err := find(c.Params.ID); err != nil {
				return httpwire.None{}, err
			}
			if err := httpwire.FindingsOf(ctx, stored, c.Body, rule).Refusal(); err != nil {
				return httpwire.None{}, err
			}
			*log = append(*log, string(c.Body.Name))
			return httpwire.None{}, nil
		}),
		httpwire.BindCheck("machines.set", func(ctx context.Context, c httpwire.Call[machineRef, noQ, machine, noH]) (httpwire.Checked, error) {
			if err := find(c.Params.ID); err != nil {
				return httpwire.Checked{}, err
			}
			return httpwire.FindingsOf(ctx, stored, c.Body, rule).Answer()
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

func TestACheckSaysWhatTheSaveSays(t *testing.T) {
	var saved []string
	api := machines(t, nil, &saved)
	send := func(target, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, request(http.MethodPost, target, body))
		return rec
	}
	for name, tc := range map[string]struct {
		body, check string
		save        map[string]errcode.Code
	}{
		"all is well": {`{"name":"a","host":"big","memory":8,"outside":true}`, `{"fields":{},"warnings":[{"code":"reaches_outside"}]}`, nil},
		"a rule": {
			`{"name":"a","host":"small","memory":8,"sites":[{"address":"http:x","port":1}]}`,
			`{"fields":{"memory":{"code":"over_host"},"sites[0].address":{"code":"in_the_open"}},"warnings":[]}`,
			map[string]errcode.Code{"memory": "over_host", "sites[0].address": "in_the_open"},
		},
		"nothing typed yet, and a choice closed": {
			`{"full_rights":true}`,
			`{"fields":{"access":{"closed":[{"value":"*","code":"needs_a_list"}]},"host":{"code":"required"},"memory":{"code":"required"},"name":{"code":"required"}},"warnings":[]}`,
			map[string]errcode.Code{"host": "required", "memory": "required", "name": "required"},
		},
		"a number out of range, on which a rule rests": {
			`{"name":"a","host":"small","memory":99}`,
			`{"fields":{"memory":{"range":{"min":1,"max":64,"of":"value"},"code":"range"}},"warnings":[]}`,
			map[string]errcode.Code{"memory": "range"},
		},
		"an entry with a fault keeps its place": {
			`{"name":"a","host":"big","memory":8,"sites":[{"address":7,"port":1},{"address":"http:x","port":1}]}`,
			`{"fields":{"sites[0].address":{"code":"malformed"}},"warnings":[]}`,
			map[string]errcode.Code{"sites[0].address": "malformed"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			saved = nil
			rec := send("/api/machines/m/set/check", tc.body)
			if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != tc.check {
				t.Errorf("the check answers %d %s, want %s", rec.Code, rec.Body, tc.check)
			}
			if len(saved) != 0 {
				t.Error("the check saved something")
			}
			rec = send("/api/machines/m/set", tc.body)
			var env struct {
				Code   string
				Fields []struct {
					Path string       `json:"path"`
					Code errcode.Code `json:"code"`
				}
			}
			if tc.save == nil {
				if rec.Code != http.StatusNoContent || len(saved) != 1 {
					t.Errorf("the save answers %d %s, want it saved", rec.Code, rec.Body)
				}
				return
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			got := map[string]errcode.Code{}
			for _, f := range env.Fields {
				got[f.Path] = f.Code
			}
			if env.Code != "invalid_body" || !reflect.DeepEqual(got, tc.save) || len(saved) != 0 {
				t.Errorf("the save answers %d %s, want invalid_body with %v", rec.Code, rec.Body, tc.save)
			}
		})
	}
	for name, tc := range map[string][3]string{
		"a thing that is not there": {"/api/machines/gone/set/check", `{"name":"a","host":"big","memory":8}`, "machine_missing"},
		"a member nobody knows":     {"/api/machines/m/set/check", `{"name":"a","host":"big","memory":8,"nickname":"b"}`, "invalid_body"},
		"a body that is no object":  {"/api/machines/m/set/check", `[]`, "invalid_body"},
		"a body that is no JSON":    {"/api/machines/m/set/check", `{`, "bad_body"},
	} {
		if rec := send(tc[0], tc[1]); string(codeOf(t, rec)) != tc[2] {
			t.Errorf("%s: %d %s, want %s", name, rec.Code, rec.Body, tc[2])
		}
	}
}

func TestDeriveMakesTheCheck(t *testing.T) {
	tb := fixtureTable(t)
	tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"reaches_outside": {Finding: true, Remediation: "Trust a smaller network."}})
	for i := range tb.Endpoints {
		if tb.Endpoints[i].Name == "settings.save" {
			tb.Endpoints[i].Check, tb.Endpoints[i].Warns = true, []errcode.Code{"reaches_outside"}
		}
	}
	d, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	var save, check *httpwire.Endpoint
	for i := range d.Endpoints {
		switch d.Endpoints[i].Name {
		case "settings.save":
			save = &d.Endpoints[i]
		case "settings.save.check":
			check = &d.Endpoints[i]
		}
	}
	switch {
	case check == nil:
		t.Fatal("Derive made no settings.save.check")
	case check.Method != http.MethodPost || check.Path != save.Path+"/check" || check.Checks != "settings.save" || check.IfMatch || check.Keyed || check.Access.RecentAuth != 0:
		t.Errorf("the check is %+v", check)
	case check.Request != save.Request || check.MaxBody != save.MaxBody || check.Access.Class != save.Access.Class || check.Access.PersonOnly != save.Access.PersonOnly:
		t.Errorf("the check takes another request or other callers than the save: %+v", check)
	}
	set := func(name string, f func(*httpwire.Endpoint)) func(*httpwire.Table) {
		return func(tb *httpwire.Table) {
			for i := range tb.Endpoints {
				if tb.Endpoints[i].Name == name {
					f(&tb.Endpoints[i])
				}
			}
		}
	}
	yes := func(ep *httpwire.Endpoint) { ep.Check = true }
	runRefusals(t, map[string]refusal{
		"of a read":                   {set("jobs.list", yes), []string{`"jobs.list"`, "a row that writes"}},
		"of a row that takes no body": {set("archive.export", yes), []string{`"archive.export"`, "a Check is of a"}},
		"Warns alone":                 {set("settings.save", func(ep *httpwire.Endpoint) { ep.Warns = []errcode.Code{"a"} }), []string{"Warns is set only on a row with a Check"}},
		"a Warns that is no code":     {set("settings.save", func(ep *httpwire.Endpoint) { ep.Check, ep.Warns = true, []errcode.Code{"No Code"} }), []string{`Warns names "No Code"`}},
		"Checks by hand":              {set("settings.save", func(ep *httpwire.Endpoint) { ep.Checks = "jobs.start" }), []string{"Checks is Derive's to set"}},
	})
}

type (
	odd struct {
		Limits  map[string]int `json:"limits,omitempty"`
		Slots   [1]site        `json:"slots"`
		Dash    label          `json:"display-name,omitempty"`
		Count   int            `json:"count,string"`
		Enabled bool           `json:"enabled,omitempty"`
	}
	needsDash struct {
		Dash label `json:"display-name"`
		Name label `json:"name"`
	}
)

func TestOddFieldsOfARule(t *testing.T) {
	closed := func(at string, v any) func(*httpwire.Findings, odd) {
		return func(f *httpwire.Findings, _ odd) { f.Close(at, v, "over_host") }
	}
	for name, tc := range map[string]struct {
		sent odd
		rule func(*httpwire.Findings, odd)
		at   string
	}{
		"off, which is left out":  {odd{}, closed("enabled", false), "enabled"},
		"a number in a string":    {odd{Count: 3}, closed("count", 3), "count"},
		"another number in one":   {odd{Count: 4}, closed("count", 3), ""},
		"on, where off is closed": {odd{Enabled: true}, closed("enabled", false), ""},
	} {
		got := fields(t, httpwire.FindingsOf(t.Context(), nil, tc.sent, tc.rule).Refusal())
		if (tc.at == "") != (len(got) == 0) || tc.at != "" && got[tc.at] != "over_host" {
			t.Errorf("%s: refused %v, want %q", name, got, tc.at)
		}
	}
	type kept struct {
		Limits map[string]int `json:"limits"`
	}
	f := httpwire.FindingsOf(t.Context(), &kept{}, kept{Limits: map[string]int{}}, func(f *httpwire.Findings, _ kept) { f.Refuse("limits", "over_host", "limits") })
	if got := fields(t, f.Refusal()); len(got) != 0 {
		t.Errorf("an empty map where none was made: %v, want it unchanged", got)
	}
	if err := httpwire.FindingsOf(t.Context(), nil, odd{}, func(f *httpwire.Findings, _ odd) { f.Refuse("slots[1].port", "over_host") }).Refusal(); err == nil || fieldsHeld(err) {
		t.Errorf("an entry past the end of an array: %v, want the request to fail", err)
	}
}

func fieldsHeld(err error) bool { _, ok := errors.AsType[*httpwire.Error](err); return ok }

// A field that no answer can name makes the check refuse as the save does.
func TestACheckNeverHidesAFault(t *testing.T) {
	tb := &httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "names.set", Method: http.MethodPost, Path: "/names/set", Summary: "Set the names", Description: "Sets the names.",
		Request: reflect.TypeFor[needsDash](), Access: public, Check: true,
	}}}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("names.set", func(context.Context, httpwire.Call[noP, noQ, needsDash, noH]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}),
		httpwire.BindCheck("names.set", func(ctx context.Context, c httpwire.Call[noP, noQ, needsDash, noH]) (httpwire.Checked, error) {
			return httpwire.FindingsOf(ctx, nil, c.Body, func(*httpwire.Findings, needsDash) {}).Answer()
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"/api/names/set", "/api/names/set/check"} {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, request(http.MethodPost, at, `{"name":"a"}`))
		if codeOf(t, rec) != "invalid_body" {
			t.Errorf("%s: %d %s, want invalid_body", at, rec.Code, rec.Body)
		}
	}
}

// A finding of one entry of a map was there before when that entry has not
// changed, whatever else in the map has.
func TestAFindingOfAMapEntryRestsOnThatEntry(t *testing.T) {
	type sites struct {
		Sites  map[label]site           `json:"sites"`
		Labels map[label]label          `json:"labels"`
		Days   map[label]map[label]site `json:"days"`
	}
	stored := sites{
		Sites:  map[label]site{"a": {Address: "http:a", Port: 1}, "b": {Address: "b", Port: 1}, "x].y[z": {Address: "http:x", Port: 1}},
		Labels: map[label]label{"a": "old", "a].b[c": "old"},
		Days:   map[label]map[label]site{"a": {"mon": {Address: "http:a", Port: 1}, "tue": {Address: "t", Port: 1}}, "b": {}},
	}
	for name, tc := range map[string]struct {
		edit   func(*sites)
		field  string
		stands bool
	}{
		"another entry of an entry":          {func(s *sites) { s.Days["a"] = map[label]site{"mon": {Address: "http:a", Port: 1}} }, "days[a][mon].address", false},
		"that entry of an entry":             {func(s *sites) { s.Days["a"] = map[label]site{"mon": {Address: "http:c", Port: 1}} }, "days[a][mon].address", true},
		"another entry":                      {func(s *sites) { s.Sites["b"] = site{Address: "c", Port: 1} }, "sites[a].address", false},
		"a new entry":                        {func(s *sites) { s.Sites["c"] = site{Address: "c", Port: 1} }, "sites[a].address", false},
		"another field of the entry":         {func(s *sites) { s.Sites["a"] = site{Address: "http:a", Port: 2} }, "sites[a].address", false},
		"that field of the entry":            {func(s *sites) { s.Sites["a"] = site{Address: "http:c", Port: 1} }, "sites[a].address", true},
		"the entry goes":                     {func(s *sites) { delete(s.Sites, "a") }, "sites[a]", true},
		"a key that a path cannot name":      {func(s *sites) { s.Sites["x].y[z"] = site{Address: "http:q", Port: 1} }, "sites[x].y[z].address", true},
		"a key that a path reads as another": {func(s *sites) { s.Labels["a].b[c"] = "new" }, "labels[a].b[c]", true},
		"nothing of a key that is no path":   {func(*sites) {}, "labels[a].b[c]", false},
	} {
		sent := sites{Sites: maps.Clone(stored.Sites), Labels: maps.Clone(stored.Labels), Days: maps.Clone(stored.Days)}
		tc.edit(&sent)
		f := httpwire.FindingsOf(t.Context(), &stored, sent, func(f *httpwire.Findings, _ sites) { f.Refuse(tc.field, "unknown", tc.field) })
		if got := f.Refusal() != nil; got != tc.stands {
			t.Errorf("%s: the finding stands: %v (%v), want %v", name, got, f.Refusal(), tc.stands)
		}
	}
}

func TestFieldsRefusedOfAValueFromElsewhere(t *testing.T) {
	bad, err := httpwire.FieldsRefused(machine{Name: "a", Host: "b", Memory: 99, Sites: []site{{Address: "c"}}})
	got := map[string]errcode.Code{}
	for _, f := range bad {
		got[f.Path] = f.Code
	}
	if want := map[string]errcode.Code{"memory": "range", "sites[0].port": "range"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("FieldsRefused = %v, %v, want %v", got, err, want)
	}
	if bad, err := httpwire.FieldsRefused(machine{Name: "a", Host: "b", Memory: 9}); err != nil || bad != nil {
		t.Errorf("FieldsRefused of a good value = %v, %v", bad, err)
	}
}

type kept struct {
	Limit *memoryGB `json:"limit"`
	Host  string    `json:"host"`
	Hours memoryGB  `json:"hours"`
}

type keptAll struct {
	ByHost map[string]kept `json:"by_host"`
	Lists  []kept          `json:"lists"`
}

// A value of the app's own names an entry by its key, whatever that is, and a pointer that
// is nil is one that nobody has chosen.
func TestFieldsRefusedNamesEachEntryByItsKey(t *testing.T) {
	good, bad := kept{Host: "a", Hours: 9}, kept{Host: "a", Hours: 99}
	for name, tc := range map[string]struct {
		v    any
		want []string
	}{
		"a map":                {map[string]kept{"nas": bad, "attic": good}, []string{"[nas].hours range"}},
		"a key like a path":    {map[string]kept{"/config": bad, "#1": bad}, []string{"[#1].hours range", "[/config].hours range"}},
		"a map in a struct":    {keptAll{ByHost: map[string]kept{"nas": bad, "attic": good}}, []string{"by_host[nas].hours range"}},
		"a pointer that is":    {kept{Host: "a", Hours: 9, Limit: new(memoryGB(99))}, []string{"limit range"}},
		"none in a list":       {keptAll{Lists: []kept{good}}, nil},
		"none in the value":    {good, nil},
		"none in a map":        {map[string]kept{"nas": good}, nil},
		"an entry of a list":   {keptAll{Lists: []kept{good, bad}}, []string{"lists[1].hours range"}},
		"a limit of its own":   {map[string]memoryGB{"nas": 99}, []string{"[nas] range"}},
		"nothing in it at all": {keptAll{}, nil},
	} {
		refused, err := httpwire.FieldsRefused(tc.v)
		var got []string
		for _, f := range refused {
			got = append(got, f.Path+" "+string(f.Code))
		}
		if slices.Sort(got); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, %v, want %q", name, got, err, tc.want)
		}
	}
}

// A judge that needs the whole form waits until it is there.
func TestARuleKnowsWhetherTheFormIsFinished(t *testing.T) {
	tb := &httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "sites.set", Method: http.MethodPost, Path: "/sites/set", Summary: "Set a site", Description: "Sets a site.",
		Request: reflect.TypeFor[site](), Access: public, Check: true,
	}}}
	judge := func(ctx context.Context, sent site) *httpwire.Findings {
		return httpwire.FindingsOf(ctx, nil, sent, func(f *httpwire.Findings, _ site) {
			if !f.Unfinished() {
				f.Refuse("address", "unknown")
			}
		})
	}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("sites.set", func(ctx context.Context, c httpwire.Call[noP, noQ, site, noH]) (httpwire.None, error) {
			return httpwire.None{}, judge(ctx, c.Body).Refusal()
		}),
		httpwire.BindCheck("sites.set", func(ctx context.Context, c httpwire.Call[noP, noQ, site, noH]) (httpwire.Checked, error) {
			return judge(ctx, c.Body).Answer()
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{
		`{"address":"a"}`:          `{"fields":{"port":{"code":"required"}},"warnings":[]}`,
		`{"address":"a","port":1}`: `{"fields":{"address":{"code":"unknown"}},"warnings":[]}`,
	} {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, request(http.MethodPost, "/api/sites/set/check", body))
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("%s: the check answers %s, want %s", body, got, want)
		}
	}
}

// Work that goes on after the answer judges a value of its own. It has other fields than the
// request that began it, and its codes are none of that row's.
func TestARuleAfterTheAnswer(t *testing.T) {
	type begin struct {
		Run label `json:"run"`
	}
	tb := &httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "sites.fetch", Method: http.MethodPost, Path: "/sites/fetch", Summary: "Fetch a site", Description: "Fetches a site.",
		Request: reflect.TypeFor[begin](), Access: public,
	}}}
	var after context.Context
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("sites.fetch", func(ctx context.Context, _ httpwire.Call[noP, noQ, begin, noH]) (httpwire.None, error) {
			after = httpwire.Detached(ctx)
			return httpwire.None{}, nil
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatal(err)
	}
	r := request(http.MethodPost, "/api/sites/fetch", `{"run":"a"}`)
	ctx, end := context.WithCancel(r.Context())
	api.ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx))
	if end(); after == nil || after.Err() != nil {
		t.Fatalf("the work ends with the request: %v", after)
	}
	f := httpwire.FindingsOf(after, nil, site{Address: "a", Port: 1}, func(f *httpwire.Findings, _ site) {
		f.Warn("site_in_the_open")
		f.Refuse("address", "site_closed")
	})
	e, _ := errors.AsType[*httpwire.Error](f.Refusal())
	if e == nil || len(e.Fields) != 1 || e.Fields[0].Path != "address" || e.Fields[0].Code != "site_closed" {
		t.Errorf("the rule says %v, want the address refused", f.Refusal())
	}
	if ctx := httpwire.Detached(t.Context()); httpwire.PrincipalOf(ctx).Credential() != "" {
		t.Error("outside of a request there is somebody")
	}
}

func TestARuleSaysItsLimit(t *testing.T) {
	lo, hi := int64(7), int64(400)
	limit := errcode.Range{Min: &lo, Max: &hi, Of: errcode.RangeValue}
	rule := func(f *httpwire.Findings, m machine) {
		if m.Memory < 7 {
			f.RefuseRange("memory", limit, "memory")
		}
	}
	f := httpwire.FindingsOf(t.Context(), nil, machine{Memory: 2}, rule)
	e, _ := errors.AsType[*httpwire.Error](f.Refusal())
	if e == nil || len(e.Fields) != 1 || e.Fields[0].Code != "range" || !reflect.DeepEqual(e.Fields[0].Range, &limit) {
		t.Errorf("the save refuses %+v, want memory outside of 7 to 400", e)
	}
	c, err := f.Answer()
	if r := c.Fields["memory"].Range; err != nil || r == nil || *r.Min != 7 || *r.Max != 400 || r.Of != errcode.RangeValue {
		t.Errorf("the check says %+v, %v, want the limit", c.Fields["memory"], err)
	}
	if fields(t, httpwire.FindingsOf(t.Context(), &machine{Memory: 2}, machine{Name: "b", Memory: 2}, rule).Refusal()) != nil {
		t.Error("a stored value under a new limit stops another field")
	}
	wrong := httpwire.FindingsOf(t.Context(), nil, machine{}, func(f *httpwire.Findings, _ machine) {
		f.RefuseRange("memory", errcode.Range{Min: &hi, Max: &lo, Of: errcode.RangeValue})
	})
	if err := wrong.Refusal(); err == nil || fieldsHeld(err) {
		t.Errorf("a limit whose ends are swapped: %v, want the request to fail", err)
	}
}

// A form can say how many things a save concerns, such as passkeys that stop
// working.
func TestAWarningSaysHowMany(t *testing.T) {
	const body = `{"name":"a","host":"big","memory":8}`
	for name, tc := range map[string]struct {
		code        errcode.Code
		check       string
		n           int
		status      int
		checkStatus int
	}{
		"some":                    {"reaches_outside", `{"fields":{},"warnings":[{"code":"reaches_outside","count":3}]}`, 3, http.StatusNoContent, http.StatusOK},
		"none":                    {"reaches_outside", `{"fields":{},"warnings":[]}`, 0, http.StatusNoContent, http.StatusOK},
		"fewer than none":         {"reaches_outside", `{"fields":{},"warnings":[]}`, -1, http.StatusNoContent, http.StatusOK},
		"a code outside of Warns": {"over_host", "", 3, http.StatusInternalServerError, http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			api := machinesUnder(t, func(f *httpwire.Findings, _ machine) { f.WarnCount(tc.code, tc.n) }, nil, new([]string))
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, request(http.MethodPost, "/api/machines/m/set/check", body))
			if got := strings.TrimSpace(rec.Body.String()); rec.Code != tc.checkStatus || tc.check != "" && got != tc.check {
				t.Errorf("the check: %d %s, want %d %s", rec.Code, got, tc.checkStatus, tc.check)
			}
			rec = httptest.NewRecorder()
			api.ServeHTTP(rec, request(http.MethodPost, "/api/machines/m/set", body))
			if rec.Code != tc.status {
				t.Errorf("the save: %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
		})
	}
}
