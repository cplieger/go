package httpserver

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
)

// wantCode is one row of the condition table: a code, its level and Subject,
// and its facts' names and kinds in order.
type wantCode struct {
	name, subject string
	level         health.Level
	facts         []health.FactSpec
}

var wantCodes = []wantCode{
	{name: "tls_root_expiring", level: health.LevelWarning, facts: []health.FactSpec{
		{Name: "not_after_at", Kind: health.FactInstant},
		{Name: "root_fingerprint", Kind: health.FactText},
	}},
	{name: "tls_reissue_failed", level: health.LevelProblem},
	{name: "tls_leaf_file_unwritten", level: health.LevelWarning},
	{name: "tls_candidate_root_invalid", level: health.LevelWarning},
	{name: "tls_files_failing", level: health.LevelProblem, facts: []health.FactSpec{
		{Name: "file", Kind: health.FactText}, {Name: "reason", Kind: health.FactText},
	}},
	{name: "tls_files_expiring", level: health.LevelProblem, facts: []health.FactSpec{{Name: "not_after_at", Kind: health.FactInstant}}},
	{name: "trusted_proxies_refused", subject: "trusted_proxy", level: health.LevelProblem},
	{name: "trusted_proxies_unverifiable", level: health.LevelProblem},
	{name: "host_list_refused", subject: "host_entry", level: health.LevelWarning},
	{name: "host_list_empty", level: health.LevelProblem},
	{name: "host_setting_refused", subject: "host_entry", level: health.LevelWarning},
}

// condition is the condition an app derives for code name, at the table's
// level, so Check tests the derivation rather than the list against itself.
func condition(t *testing.T, name, id string, since time.Time) health.Condition {
	t.Helper()
	i := slices.IndexFunc(wantCodes, func(w wantCode) bool { return w.name == name })
	if i < 0 {
		t.Fatalf("no code %q in the table", name)
	}
	return health.Condition{Code: name, ID: id, Level: wantCodes[i].level, Since: since}
}

func checkConditions(t *testing.T, conds ...health.Condition) {
	t.Helper()
	codes := ConditionCodes()
	for _, c := range conds {
		if err := codes.Check(c); err != nil {
			t.Errorf("Check(%s %q): %v", c.Code, c.ID, err)
		}
	}
}

func TestConditionCodesValidateAndMatchTheTable(t *testing.T) {
	codes := ConditionCodes()
	if err := codes.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	if len(codes) != len(wantCodes) {
		t.Fatalf("%d codes %v, want %d", len(codes), codes.Names(), len(wantCodes))
	}
	for i, w := range wantCodes {
		c := codes[i]
		if c.Name != w.name || c.Subject != w.subject || c.Level != w.level || c.Urgent || c.Seen {
			t.Errorf("codes[%d] = %s subject %q level %s urgent %t seen %t, want %s subject %q level %s, neither urgent nor seen",
				i, c.Name, c.Subject, c.Level, c.Urgent, c.Seen, w.name, w.subject, w.level)
		}
		if c.Meaning == "" {
			t.Errorf("%s has no Meaning", c.Name)
		}
		if len(c.Facts) != len(w.facts) {
			t.Errorf("%s facts %+v, want %+v", c.Name, c.Facts, w.facts)
			continue
		}
		for j, f := range c.Facts {
			if f.Name != w.facts[j].Name || f.Kind != w.facts[j].Kind || f.Optional || f.Values != nil || f.Meaning == "" {
				t.Errorf("%s facts[%d] = %+v, want %s of kind %s, required, open, with a Meaning", c.Name, j, f, w.facts[j].Name, w.facts[j].Kind)
			}
		}
	}
}

func TestConditionCodesAreAFreshValuePerCall(t *testing.T) {
	a := ConditionCodes()
	if len(a) == 0 || len(a[0].Facts) == 0 {
		t.Fatalf("ConditionCodes() = %v, want the table with tls_root_expiring's facts first", a.Names())
	}
	a[0].Name = "changed"
	a[0].Facts[0].Name = "changed_at"
	b := ConditionCodes()
	if b[0].Name != "tls_root_expiring" || b[0].Facts[0].Name != "not_after_at" {
		t.Errorf("a change to one call's list reached the next: %s with %s", b[0].Name, b[0].Facts[0].Name)
	}
	if &a[0] == &b[0] || &a[0].Facts[0] == &b[0].Facts[0] {
		t.Error("two calls share a backing array")
	}
}

func TestConditionsFromProxyRefusalsPassCheck(t *testing.T) {
	routes := &fakeRoutes{}
	routes.set(nil, "192.0.2.1")
	tp, _ := newTrustedProxies(t.Context(), []string{"10.0.0.5", "nope", "0.0.0.0/0"}, trustOptions{src: routes.read})
	r := tp.Refused()
	if !slices.Equal(r.Positions, []int{1, 2}) {
		t.Fatalf("Positions %v, want [1 2]", r.Positions)
	}
	var conds []health.Condition
	for _, p := range r.Positions {
		conds = append(conds, condition(t, "trusted_proxies_refused", strconv.Itoa(p), r.RefusedSince))
	}
	checkConditions(t, conds...)

	routes.set(errors.New("unreadable"))
	if _, err := tp.Replace([]string{"10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	r = tp.Refused()
	if !r.RoutesUnreadable {
		t.Fatal("RoutesUnreadable false with the routes unreadable")
	}
	checkConditions(t, condition(t, "trusted_proxies_unverifiable", "", r.UnreadableSince))
}

func TestConditionsFromAuthorityRefusalsPassCheck(t *testing.T) {
	_, r := NewAuthorities([]string{"https://app.example", "http://plain.example"}, []string{"https://alias.example/path"})
	var conds []health.Condition
	for _, p := range r.PublicURLs {
		conds = append(conds, condition(t, "host_list_refused", "public_url."+strconv.Itoa(p), r.Since))
	}
	for _, p := range r.Aliases {
		conds = append(conds, condition(t, "host_list_refused", "alias."+strconv.Itoa(p), r.Since))
	}
	if len(conds) != 2 {
		t.Fatalf("refusals %+v, want one public URL and one alias", r)
	}
	checkConditions(t, conds...)

	_, empty := NewAuthorities([]string{"http://plain.example"}, nil)
	checkConditions(t, condition(t, "host_list_empty", "", empty.Since))
}

func TestConditionsFromHostSettingRefusalsPassCheck(t *testing.T) {
	_, r := ParseHostSetting("ALLOWED_HOSTS", []string{"app.example", "https://bad.example"},
		WithHostSource("the public URL in Settings", []string{"bad/entry"}))
	var conds []health.Condition
	for _, p := range r.Setting {
		conds = append(conds, condition(t, "host_setting_refused", "setting."+strconv.Itoa(p), r.Since))
	}
	for _, p := range r.Source {
		conds = append(conds, condition(t, "host_setting_refused", "source."+strconv.Itoa(p), r.Since))
	}
	if len(conds) != 2 {
		t.Fatalf("refusals %+v, want one setting and one source position", r)
	}
	checkConditions(t, conds...)
}

// With both positional lists configured under their Subjects, Series seeds
// each positional code only with its own Subject's ids, and every other code
// with the one id "".
func TestConditionCodesSeriesSeedsEachSubjectWithItsOwnIDs(t *testing.T) {
	configured := map[string][]string{
		"trusted_proxy": {"0", "1"},
		"host_entry":    {"public_url.0", "alias.0", "setting.0", "source.0"},
	}
	got := map[string][]string{}
	for _, s := range ConditionCodes().Series(nil, configured) {
		if s.Active {
			t.Errorf("series %s %q active with no condition", s.Code, s.ID)
		}
		got[s.Code] = append(got[s.Code], s.ID)
	}
	for _, w := range wantCodes {
		want := []string{""}
		if w.subject != "" {
			want = slices.Sorted(slices.Values(configured[w.subject]))
		}
		if !slices.Equal(got[w.name], want) {
			t.Errorf("%s seeded with %q, want %q", w.name, got[w.name], want)
		}
	}
	if len(got) != len(wantCodes) {
		t.Errorf("series for %d codes, want %d", len(got), len(wantCodes))
	}
}
