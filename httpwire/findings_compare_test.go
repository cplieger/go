package httpwire_test

import (
	"context"
	"encoding/json"
	"log/slog"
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
		Limits  map[meter]int          `json:"limits,omitempty"`
		Quotas  httpwire.Null[quotas]  `json:"quotas"`
		Tokens  []httpwire.Secret      `json:"tokens,omitempty"`
		Shelves map[string][]volume    `json:"shelves,omitempty"`
		*Tuning
	}
	meter  string
	quotas map[meter]int
	Tuning struct {
		Speed int `json:"speed"`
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

func (meter) Values() []string { return []string{"cpu", "disk"} }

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
		"every quota in place of none":        {server{Quotas: httpwire.Null[quotas]{Valid: true}}, server{}, "quotas", true},
		"what an embedded pointer brings":     {server{}, server{Tuning: &Tuning{}}, "speed", true},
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

// A key that a person chose can be read as any path, and may be a secret in the
// wrong place. So the answer names the map, whatever the key is.
func TestAFindingOnAnEntryOfAMap(t *testing.T) {
	sized := func(f *httpwire.Findings, s server) {
		for key, v := range s.Volumes {
			if v.Size > 9 {
				f.Refuse("volumes["+key+"].size", "over_host", "volumes["+key+"].size")
			}
		}
		for key, all := range s.Shelves {
			for range all {
				f.Refuse("shelves["+key+"][0].size", "over_host", "shelves["+key+"]")
			}
		}
	}
	for _, key := range []string{"data", "/config", "app.kubernetes.io/name", "", "a]b", "a].b", "a[b", "a][b", "123].b", "#3", strings.Repeat("k", 200)} {
		for at, sent := range map[string]server{"volumes": {Volumes: map[string]volume{key: {10}}}, "shelves": {Shelves: map[string][]volume{key: {{10}}}}} {
			stored := sent
			if got := fields(t, httpwire.FindingsOf(t.Context(), nil, sent, sized).Refusal()); !reflect.DeepEqual(got, map[string]errcode.Code{at: "over_host"}) {
				t.Errorf("the key %q: refused %v, want %s", key, got, at)
			}
			sent.Name = "another"
			if got := fields(t, httpwire.FindingsOf(t.Context(), &stored, sent, sized).Refusal()); got != nil {
				t.Errorf("the key %q, as it was stored: refused %v", key, got)
			}
		}
	}
	f := httpwire.FindingsOf(t.Context(), nil, server{Limits: map[meter]int{"cpu": 0}}, func(f *httpwire.Findings, _ server) {
		f.Close("limits[cpu]", 0, "over_host")
		f.Refuse("config.port", "over_host")
	})
	if got := fields(t, f.Refusal()); !reflect.DeepEqual(got, map[string]errcode.Code{"limits[cpu]": "over_host", "config": "over_host"}) {
		t.Errorf("a key of the app and a value of any form: refused %v", got)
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
		"one in a list":        func(f *httpwire.Findings, _ server) { f.Close("tokens", "a", "over_host") },
		"what holds one":       func(f *httpwire.Findings, _ server) { f.Close("mirrors", mirror{}, "over_host") },
		"an entry of a map":    func(f *httpwire.Findings, _ server) { f.Close("volumes[a]", volume{}, "over_host") },
	} {
		sent := server{Mirrors: []mirror{{Address: "a", Key: httpwire.NewSecret("a")}}, Limits: map[meter]int{"cpu": 8}}
		if err := httpwire.FindingsOf(t.Context(), nil, sent, rule).Refusal(); err == nil || fieldsHeld(err) {
			t.Errorf("%s: %v, want the request to fail", name, err)
		}
	}
}

// defaultLog is what the default logger gets from here on.
func defaultLog(t *testing.T) *logSink {
	t.Helper()
	log := &logSink{}
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(log))
	return log
}

// No key that a person sent reaches the log, and no code that a rule outside of
// a row took from one.
func TestALogOfAMistakeHoldsNoKey(t *testing.T) {
	for _, tc := range []struct {
		at, below string
		code      errcode.Code
		field     string
		value     any
	}{
		{"nothing[hunter2]", "", "over_host", "code_bytes", int64(9)},
		{"volumes.hunter2", "volumes", "over_host", "code_bytes", int64(9)},
		{"mirrors[0].nothing[hunter2", "mirrors[0]", "over_host", "code_bytes", int64(9)},
		{"mirrors[1].street", "mirrors[1]", "over_host", "code_bytes", int64(9)},
		{"street", "", "hunter2", "code_bytes", int64(7)},
		{"street", "", errcode.FieldRequired, "code", errcode.FieldRequired},
	} {
		t.Run(tc.at+" "+string(tc.code), func(t *testing.T) {
			log := defaultLog(t)
			_ = httpwire.FindingsOf(t.Context(), nil, server{}, func(f *httpwire.Findings, _ server) { f.Refuse(tc.at, tc.code) })
			got := log.named("httpwire.rule.field_unknown")
			if len(got) != 1 || len(log.all()) != 1 || got[0].fields["below"] != tc.below || got[0].fields[tc.field] != tc.value {
				t.Errorf("logged %q, want one httpwire.rule.field_unknown below %q with %s %v", log.all(), tc.below, tc.field, tc.value)
			}
			if s := strings.Join(log.all(), "\n"); strings.Contains(s, "hunter2") {
				t.Errorf("the log holds what was sent: %s", s)
			}
		})
	}
}

// setMachine sends a machine to an API with no logger of its own, whose save
// runs rule.
func setMachine(t *testing.T, rule func(*httpwire.Findings)) {
	t.Helper()
	api := machinesUnder(t, func(f *httpwire.Findings, _ machine) { rule(f) }, nil, new([]string))
	api.ServeHTTP(httptest.NewRecorder(), request(http.MethodPost, "/api/machines/a/set", `{"name":"a","host":"big","memory":4}`))
}

func TestEachMistakeOfARuleHasItsName(t *testing.T) {
	alone := func(sent server, rule func(*httpwire.Findings)) func(*testing.T) {
		return func(t *testing.T) {
			_ = httpwire.FindingsOf(t.Context(), nil, sent, func(f *httpwire.Findings, _ server) { rule(f) })
		}
	}
	inARow := func(rule func(*httpwire.Findings)) func(*testing.T) {
		return func(t *testing.T) { setMachine(t, rule) }
	}
	mistakes := map[string]func(*testing.T){
		"httpwire.rule.value_unwritable":   alone(server{Config: func() {}}, func(*httpwire.Findings) {}),
		"httpwire.rule.limit_invalid":      alone(server{}, func(f *httpwire.Findings) { f.RefuseRange("name", errcode.Range{}) }),
		"httpwire.rule.closed_unwritable":  alone(server{}, func(f *httpwire.Findings) { f.Close("config", func() {}, "over_host") }),
		"httpwire.rule.closed_unnameable":  alone(server{}, func(f *httpwire.Findings) { f.Close("volumes[a]", volume{}, "over_host") }),
		"httpwire.rule.closed_impossible":  alone(server{}, func(f *httpwire.Findings) { f.Close("mirrors", "a", "over_host") }),
		"httpwire.rule.warning_undeclared": inARow(func(f *httpwire.Findings) { f.Warn("over_host") }),
		"httpwire.rule.code_undeclared":    inARow(func(f *httpwire.Findings) { f.Refuse("name", "job_running") }),
		"httpwire.rule.field_unknown":      inARow(func(f *httpwire.Findings) { f.Refuse("street", "over_host") }),
	}
	for name, mistake := range mistakes {
		t.Run(name, func(t *testing.T) {
			log := defaultLog(t)
			mistake(t)
			for other := range mistakes {
				want := 0
				if other == name {
					want = 1
				}
				if got := log.named(other); len(got) != want || want == 1 && got[0].level != slog.LevelError {
					t.Errorf("logged %d of %s, want %d at ERROR: %q", len(got), other, want, log.all())
				}
			}
		})
	}
}

// The line goes to the logger that is the default as it is written, in a row of
// an API with no logger of its own as well as outside of one.
func TestAMistakeGoesToTheLoggerOfTheMoment(t *testing.T) {
	for name, run := range map[string]func(*testing.T, func(*httpwire.Findings)){
		"in a row": setMachine,
		"outside of one": func(t *testing.T, rule func(*httpwire.Findings)) {
			_ = httpwire.FindingsOf(t.Context(), nil, server{}, func(f *httpwire.Findings, _ server) { rule(f) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			before, later := defaultLog(t), &logSink{}
			run(t, func(f *httpwire.Findings) {
				slog.SetDefault(slog.New(later))
				f.Refuse("street", "over_host")
			})
			const line = "httpwire.rule.field_unknown"
			if len(before.named(line)) != 0 || len(later.named(line)) != 1 {
				t.Errorf("the earlier logger holds %q and the later one %q, want the line in the later one alone", before.all(), later.all())
			}
		})
	}
}

type (
	source struct {
		Kind   label           `json:"kind"`
		Config json.RawMessage `json:"config,omitempty"`
		Limit  json.RawMessage `json:"limit,omitempty"`
		Rate   json.RawMessage `json:"rate,omitempty"`
	}
	gitSource struct {
		Config struct {
			Host label `json:"host"`
		} `json:"config"`
		Limit int `json:"limit,string"`
	}
	fileSource struct {
		Config struct {
			Folder label `json:"folder"`
		} `json:"config"`
		Limit int     `json:"limit"`
		Rate  float64 `json:"rate"`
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
		return holder{source{Kind: "git", Config: json.RawMessage(`{"host": "` + host + `"}`)}}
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
	// Each case has limit in a form of its own.
	for kind, sent := range map[string]string{"git": `"3"`, "file": `3`} {
		s := holder{source{Kind: label(kind), Limit: json.RawMessage(sent)}}
		f := httpwire.FindingsOf(t.Context(), nil, s, func(f *httpwire.Findings, _ holder) { f.Close("source.limit", 3, "over_host") })
		c, err := f.Answer()
		if at := c.Fields["source.limit"]; err != nil || at.Code != "over_host" || string(at.Closed[0].Value) != sent {
			t.Errorf("%s: %+v, %v, want 3 closed as the case writes it", kind, at, err)
		}
	}
	slow, same := holder{source{Kind: "file", Rate: json.RawMessage(`1.0`)}}, holder{source{Kind: "file", Rate: json.RawMessage(`1`)}}
	if err := httpwire.FindingsOf(t.Context(), &slow, same, func(f *httpwire.Findings, _ holder) { f.Refuse("source.rate", "over_host", "source.rate") }).Refusal(); err != nil {
		t.Errorf("one number in two spellings: %v", err)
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
