package httpwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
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
	for _, at := range []string{"sites[12].port", "labels[x.y]", "extra[a]b]", "extra[X-App]", "sites"} {
		f := httpwire.FindingsOf(t.Context(), nil, machine{}, func(f *httpwire.Findings, _ machine) { f.Refuse(at, "required") })
		if got := fields(t, f.Refusal()); at != "extra[a]b].c]" && got[at] != "required" {
			t.Errorf("Refuse(%q) gives %v", at, got)
		}
	}
}

// machines is an API whose save and check run machineRule over stored.
func machines(t *testing.T, stored *machine, log *[]string) *httpwire.API {
	t.Helper()
	specs := map[errcode.Code]httpwire.Spec{}
	for _, c := range []errcode.Code{"over_host", "in_the_open", "needs_a_list"} {
		specs[c] = httpwire.Spec{Status: http.StatusUnprocessableEntity, Remediation: "Choose another one.", NoEffect: true}
	}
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
			if err := httpwire.FindingsOf(ctx, stored, c.Body, machineRule).Refusal(); err != nil {
				return httpwire.None{}, err
			}
			*log = append(*log, string(c.Body.Name))
			return httpwire.None{}, nil
		}),
		httpwire.BindCheck("machines.set", func(ctx context.Context, c httpwire.Call[machineRef, noQ, machine, noH]) (httpwire.Checked, error) {
			if err := find(c.Params.ID); err != nil {
				return httpwire.Checked{}, err
			}
			return httpwire.FindingsOf(ctx, stored, c.Body, machineRule).Answer()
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
