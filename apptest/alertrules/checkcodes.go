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
// is selected by a rule on family, the app's condition family such as "myapp_condition", or is
// a key of noRule with its reason, and no rule selects any other. It makes what the checks 4
// and 5 of docs/alert-rules.md ask of the rules, with the code kept in each alert, and a finding
// names a code by its place in codes, as PromQL.Codes[n]. CheckPromQL makes them too, so an app
// needs one of the two.
func CheckCodes(t testing.TB, dir, family string, codes health.Codes, noRule map[string]string) {
	t.Helper()
	rules, err := load(promqlRole, filepath.Join(dir, promqlRole.name))
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	c := &promChecker{cond: family, codes: codes, named: map[string]bool{}, firing: map[int][]string{}}
	var findings []string
	for i := range rules {
		e, err := metricsql.Parse(rules[i].Expr)
		if err != nil {
			findings = append(findings, string(rules[i].at)+": its expr does not parse as PromQL")
			continue
		}
		for k, s := range selectorsOf(e) {
			at := site(fmt.Sprintf("%s: selector %d", rules[i].at, k+1))
			switch name, ok := metricName(s.m); {
			case !ok:
				findings = append(findings, string(at)+" names no metric by =, so its family cannot be known")
			case name == family:
				findings = append(findings, c.condition(i, at, s.path, numbered(s.m))...)
			}
		}
	}
	for _, f := range append(findings, c.decided(noRule)...) {
		t.Errorf("alertrules: %s", f)
	}
}
