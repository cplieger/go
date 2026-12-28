package httpwire_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	groups []label
	relay  struct {
		Host label           `json:"host"`
		Key  httpwire.Secret `json:"key,omitzero"`
	}
	mirror struct {
		Address label           `json:"address"`
		Key     httpwire.Secret `json:"key,omitzero"`
		Paths   []label         `json:"paths,omitzero"`
	}
	server struct {
		Name    label                  `json:"name"`
		Relay   httpwire.Null[relay]   `json:"relay"`
		Groups  groups                 `json:"groups"`
		Mirrors []mirror               `json:"mirrors"`
		Repos   httpwire.Null[[]label] `json:"repos"`
		Only    *[]label               `json:"only,omitempty"`
		Network *network               `json:"network,omitempty"`
		Config  any                    `json:"config,omitempty"`
		Volumes map[string]volume      `json:"volumes,omitempty"`
		Limits  map[string]int         `json:"limits,omitempty"`
	}
	network struct {
		Isolated bool `json:"isolated"`
		MTU      int  `json:"mtu"`
	}
	volume struct {
		Size int `json:"size"`
	}
)

func (groups) Set() bool { return true }

func relayWith(key string) httpwire.Null[relay] {
	return httpwire.Null[relay]{V: relay{Host: "r", Key: httpwire.NewSecret(key)}, Valid: true}
}

func reposOf(names ...label) httpwire.Null[[]label] {
	return httpwire.Null[[]label]{V: names, Valid: true}
}

// What a finding rests on is unchanged where a person who reads the API sees
// the same thing, and a secret where none was sent.
func TestWhatCountsAsChanged(t *testing.T) {
	for name, tc := range map[string]struct {
		stored, sent server
		restsOn      string
		changed      bool
	}{
		"a set in another order":              {server{Groups: groups{"b", "a"}}, server{Groups: groups{"a", "b"}}, "groups", false},
		"another set":                         {server{Groups: groups{"b", "a"}}, server{Groups: groups{"a", "c"}}, "groups", true},
		"a secret in a Null, left out":        {server{Relay: relayWith("old")}, server{Relay: relayWith("")}, "relay", false},
		"a secret in a Null, sent":            {server{Relay: relayWith("old")}, server{Relay: relayWith("new")}, "relay", true},
		"a secret in a Null, sent as it is":   {server{Relay: relayWith("old")}, server{Relay: relayWith("old")}, "relay", true},
		"a secret in an entry, left out":      {server{Mirrors: []mirror{{Address: "a", Key: httpwire.NewSecret("old")}}}, server{Mirrors: []mirror{{Address: "a"}}}, "mirrors", false},
		"a secret in an entry, sent":          {server{Mirrors: []mirror{{Address: "a", Key: httpwire.NewSecret("old")}}}, server{Mirrors: []mirror{{Address: "a", Key: httpwire.NewSecret("new")}}}, "mirrors", true},
		"a list in an entry, never made":      {server{Mirrors: []mirror{{Address: "a"}}}, server{Mirrors: []mirror{{Address: "a", Paths: []label{}}}}, "mirrors", false},
		"every repository in place of none":   {server{Repos: reposOf([]label{}...)}, server{}, "repos", true},
		"no repository in place of every one": {server{}, server{Repos: reposOf([]label{}...)}, "repos", true},
		"every repository, as before":         {server{}, server{}, "repos", false},
		"none, made and never made":           {server{Repos: reposOf()}, server{Repos: reposOf([]label{}...)}, "repos", false},
		"a list behind a pointer, left out":   {server{Only: &[]label{}}, server{}, "only", true},
		"a value of any form":                 {server{Config: map[string]any{"port": 1}}, server{Config: map[string]any{"port": 2}}, "config.prot", true},
		"the same value of any form":          {server{Config: map[string]any{"port": 1}}, server{Config: map[string]any{"port": 1}}, "config.port", false},
		"what stands behind a pointer":        {server{Network: &network{MTU: 1}}, server{Network: &network{MTU: 2}}, "network.mtu", true},
		"a pointer that went":                 {server{Network: &network{}}, server{}, "network.mtu", true},
	} {
		t.Run(name, func(t *testing.T) {
			tc.sent.Name = "another"
			f := httpwire.FindingsOf(t.Context(), &tc.stored, tc.sent, func(f *httpwire.Findings, _ server) { f.Refuse("name", "over_host", tc.restsOn) })
			if got := fields(t, f.Refusal()); (len(got) != 0) != tc.changed {
				t.Errorf("refused %v, want changed %v", got, tc.changed)
			}
		})
	}
}

// Whatever key a person chose for an entry, the rule names it in brackets, and
// the answer names it where it can.
func TestAFindingOnAnEntryOfAMap(t *testing.T) {
	sized := func(f *httpwire.Findings, s server) {
		for key, v := range s.Volumes {
			if v.Size > 9 {
				f.Refuse("volumes["+key+"].size", "over_host", "volumes["+key+"].size")
			}
		}
		for key := range s.Limits {
			f.Close("limits["+key+"]", 0, "needs_a_list")
		}
	}
	for key, at := range map[string]string{
		"data":                   "volumes[data].size",
		"/config":                "volumes",
		"app.kubernetes.io/name": "volumes",
		"":                       "volumes",
		"a]b":                    "volumes",
		"a].b":                   "volumes",
		"a[b":                    "volumes",
		"#3":                     "volumes",
		strings.Repeat("k", 200): "volumes",
	} {
		sent := server{Volumes: map[string]volume{key: {10}}}
		f := httpwire.FindingsOf(t.Context(), nil, sent, sized)
		if got := fields(t, f.Refusal()); !reflect.DeepEqual(got, map[string]errcode.Code{at: "over_host"}) {
			t.Errorf("the key %q: refused %v, want %s", key, got, at)
		}
		stored := server{Volumes: map[string]volume{key: {10}}}
		sent.Name = "another"
		if got := fields(t, httpwire.FindingsOf(t.Context(), &stored, sent, sized).Refusal()); got != nil {
			t.Errorf("the key %q, as it was stored: refused %v", key, got)
		}
		for _, size := range []int{0, 1} {
			got := fields(t, httpwire.FindingsOf(t.Context(), nil, server{Limits: map[string]int{key: size}}, sized).Refusal())
			if len(got) != 1-size {
				t.Errorf("the key %q with %d, where 0 is closed: refused %v", key, size, got)
			}
		}
	}
}

// Such a path can be read in two ways, and neither leads to what was sent.
func TestACloseThatNobodyFinds(t *testing.T) {
	f := httpwire.FindingsOf(t.Context(), nil, server{Volumes: map[string]volume{"a": {0}}}, func(f *httpwire.Findings, _ server) {
		f.Close("volumes[a].sizes[/b]", volume{}, "over_host")
	})
	if got := fields(t, f.Refusal()); got["volumes"] != "over_host" {
		t.Errorf("refused %v, want volumes", got)
	}
}

func TestACloseOfWhatNobodySent(t *testing.T) {
	for name, rule := range map[string]func(*httpwire.Findings, server){
		"an entry of a map":  func(f *httpwire.Findings, _ server) { f.Close("limits[cpu]", 0, "over_host") },
		"an entry of a list": func(f *httpwire.Findings, _ server) { f.Close("mirrors[5].address", "", "over_host") },
		"behind a pointer":   func(f *httpwire.Findings, _ server) { f.Close("network.isolated", false, "over_host") },
	} {
		f := httpwire.FindingsOf(t.Context(), nil, server{}, rule)
		if got := fields(t, f.Refusal()); got != nil {
			t.Errorf("%s: refused %v, though nobody sent it", name, got)
		}
		if c, err := f.Answer(); err != nil || len(c.Fields) != 1 {
			t.Errorf("%s: the check says %v, %v, want what is closed", name, c.Fields, err)
		}
	}
}

func TestACloseThatClosesNothing(t *testing.T) {
	for name, rule := range map[string]func(*httpwire.Findings, server){
		"a text for a number":  func(f *httpwire.Findings, _ server) { f.Close("limits[cpu]", "8", "over_host") },
		"a text for an object": func(f *httpwire.Findings, _ server) { f.Close("mirrors", "a", "over_host") },
		"a secret":             func(f *httpwire.Findings, _ server) { f.Close("mirrors[0].key", "a", "over_host") },
	} {
		sent := server{Mirrors: []mirror{{Address: "a", Key: httpwire.NewSecret("a")}}, Limits: map[string]int{"cpu": 8}}
		if err := httpwire.FindingsOf(t.Context(), nil, sent, rule).Refusal(); err == nil || fieldsHeld(err) {
			t.Errorf("%s: %v, want the request to fail", name, err)
		}
	}
}

// No key that a person sent reaches the log.
func TestALogOfAMistakeHoldsNoKey(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	for _, at := range []string{"nothing[hunter2]", "nothing[a].hunter2]", "mirrors[0].nothing[hunter2", "mirrors[1].street"} {
		_ = httpwire.FindingsOf(t.Context(), nil, server{}, func(f *httpwire.Findings, _ server) { f.Refuse(at, "over_host") })
	}
	if s := log.String(); strings.Contains(s, "hunter2") || !strings.Contains(s, "mirrors[1].street") || strings.Count(s, "\n") != 4 {
		t.Errorf("the log holds %s", s)
	}
}

type (
	source struct {
		Kind   label           `json:"kind"`
		Config json.RawMessage `json:"config"`
	}
	gitSource struct {
		Config struct {
			Host label `json:"host"`
		} `json:"config"`
	}
	fileSource struct {
		Config struct {
			Folder label `json:"folder"`
		} `json:"config"`
	}
	holder struct {
		Source source `json:"source"`
	}
	leaky struct {
		Kind   label           `json:"kind"`
		Config json.RawMessage `json:"config"`
	}
	leakyCase struct {
		Config relay `json:"config"`
	}
)

func (source) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"file": reflect.TypeFor[fileSource](), "git": reflect.TypeFor[gitSource]()}
}

func (leaky) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"relay": reflect.TypeFor[leakyCase]()}
}

func TestAFindingInACaseOfAUnion(t *testing.T) {
	git := func(host string) holder {
		return holder{source{"git", json.RawMessage(`{"host": "` + host + `"}`)}}
	}
	rule := func(f *httpwire.Findings, _ holder) {
		f.Refuse("source.config.host", "over_host", "source.config.host")
	}
	stored := git("a")
	for range 40 {
		if got := fields(t, httpwire.FindingsOf(t.Context(), &stored, git("b"), rule).Refusal()); got["source.config.host"] != "over_host" {
			t.Fatalf("refused %v, want source.config.host", got)
		}
	}
	if err := httpwire.FindingsOf(t.Context(), &stored, git("a"), rule).Refusal(); err != nil {
		t.Errorf("as it was stored: %v", err)
	}
}

func TestDeriveRefusesASecretThatIsShown(t *testing.T) {
	add := func(f func(*httpwire.Endpoint)) func(*httpwire.Table) {
		return func(tb *httpwire.Table) {
			ep := httpwire.Endpoint{Name: "mail.set", Method: http.MethodPost, Path: "/mail", Summary: "Set", Description: "Sets.", Access: public}
			f(&ep)
			tb.Endpoints = append(tb.Endpoints, ep)
		}
	}
	type (
		query struct {
			Key httpwire.Secret `json:"key,omitzero"`
		}
		params struct {
			Key httpwire.Secret `json:"key"`
		}
	)
	runRefusals(t, map[string]refusal{
		"in a query": {add(func(ep *httpwire.Endpoint) { ep.Query = reflect.TypeFor[query]() }), []string{"Query field key is a Secret in an address"}},
		"in a path": {add(func(ep *httpwire.Endpoint) {
			ep.Path, ep.Params = "/mail/{key}", reflect.TypeFor[params]()
		}), []string{"Params field key is a Secret in an address"}},
		"in raw JSON": {add(func(ep *httpwire.Endpoint) { ep.Request = reflect.TypeFor[leaky]() }), []string{"holds a Secret, but it holds the member as raw JSON"}},
	})
}

// A fault in an entry that has no name of its own empties the map for the
// rule, and what the rule then says of the map is not so.
func TestAFaultInAnEntryIsNotSaidOfItsMap(t *testing.T) {
	needsLabels := func(f *httpwire.Findings, m machine) {
		if len(m.Labels) == 0 {
			f.Refuse("labels", "required")
		}
	}
	tb := &httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "machines.set", Method: http.MethodPost, Path: "/machines/set", Summary: "Set", Description: "Sets.",
		Request: reflect.TypeFor[machine](), Access: public, Check: true,
	}}}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("machines.set", func(ctx context.Context, c httpwire.Call[noP, noQ, machine, noH]) (httpwire.None, error) {
			return httpwire.None{}, httpwire.FindingsOf(ctx, nil, c.Body, needsLabels).Refusal()
		}),
		httpwire.BindCheck("machines.set", func(ctx context.Context, c httpwire.Call[noP, noQ, machine, noH]) (httpwire.Checked, error) {
			return httpwire.FindingsOf(ctx, nil, c.Body, needsLabels).Answer()
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, request(http.MethodPost, "/api/machines/set/check", `{"name":"a","host":"b","memory":1,"labels":{"/x":7}}`))
	var c httpwire.Checked
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || len(c.Fields) != 1 || c.Fields["labels"].Code == "required" {
		t.Errorf("%d %s, %v, want the fault of the entry alone", rec.Code, rec.Body, err)
	}
}

func TestAnAdapterRowWithACheck(t *testing.T) {
	with := func(bind bool) *httpwire.Table {
		tb := fixtureTable(t)
		a := toastAdapter()
		for i := range a.Endpoints {
			if ep := &a.Endpoints[i]; ep.Name == "toasts.mark_seen" {
				ep.Check, ep.Request = true, reflect.TypeFor[toast]()
				ep.Reasons = map[errcode.Code]httpwire.ReasonSet{"toast_gone": {Listed: []string{"seen"}}, "bad_body": {Open: true}}
			}
		}
		seen := func(context.Context, httpwire.Call[noP, noQ, toast, noH]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}
		a.Bindings[1] = httpwire.Bind("toasts.mark_seen", seen)
		if bind {
			a.Bindings = append(a.Bindings, httpwire.BindCheck("toasts.mark_seen", func(ctx context.Context, c httpwire.Call[noP, noQ, toast, noH]) (httpwire.Checked, error) {
				return httpwire.FindingsOf(ctx, nil, c.Body, func(*httpwire.Findings, toast) {}).Answer()
			}))
		}
		mountToasts(tb, a)
		return tb
	}
	d, err := httpwire.Derive(described(with(true)), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(d.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "toasts.mark_seen.check" })
	if i < 0 || d.Endpoints[i].Adapter != "toasthttp" || len(d.Endpoints[i].Reasons) != 1 || len(d.Endpoints[i].Reasons["toast_gone"].Listed) != 1 {
		t.Errorf("the check of an adapter's row is %v of %+v", i, d.Endpoints[max(i, 0)])
	}
	if _, err := httpwire.Derive(described(with(false)), guardCodes); err == nil || !strings.Contains(err.Error(), `row "toasts.mark_seen.check" has no binding`) {
		t.Errorf("Derive with no BindCheck: %v", err)
	}
}
