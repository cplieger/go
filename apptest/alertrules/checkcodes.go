package alertrules

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/VictoriaMetrics/metricsql"
	"github.com/cplieger/go/health/v2"
)

// CheckCodes checks the condition codes in dir/promql.yaml for an app that cannot hand
// [CheckPromQL] its registry, such as one whose shared server keeps it to itself. Each of codes
// is selected by a rule on name, the app's condition family such as "myapp_condition", or is
// a key of noRule with its reason, and no rule selects any other. It makes what the checks 4
// and 5 of docs/alert-rules.md ask of the rules, with the code kept in each alert, and a finding
// names a code by its place in codes, as PromQL.Codes[n]. It reads the alerts that name that
// family themselves, and not one over a series that a recording rule makes of it. CheckPromQL makes
// these checks too, so an app needs one of the two.
func CheckCodes(t testing.TB, dir, name string, codes health.Codes, noRule map[string]string) {
	t.Helper()
	rules, err := load(promqlRole, filepath.Join(dir, promqlRole.name))
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	c := &promChecker{
		page: map[string]family{name: {labels: []string{"code", "id"}}},
		cond: name, codes: codes, named: map[string]bool{}, firing: map[int][]string{},
	}
	var findings []string
	for i := range rules {
		e, err := metricsql.Parse(rules[i].Expr)
		if err != nil {
			findings = append(findings, string(rules[i].at)+": its expr does not parse as PromQL")
			continue
		}
		for k, s := range selectorsOf(e) {
			at := site(fmt.Sprintf("%s: selector %d", rules[i].at, k+1))
			if read, ok := metricName(s.m); !ok || read == name {
				_, problems := c.selector(i, at, s)
				findings = append(findings, problems...)
			}
		}
	}
	for _, f := range append(findings, c.decided(noRule)...) {
		t.Errorf("alertrules: %s", f)
	}
}
