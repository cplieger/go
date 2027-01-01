package alertrules_test

import (
	"testing"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/health/v2"
)

// Each code has to be decided on, by the rules as they stand in the file.
func TestCheckCodes(t *testing.T) {
	codes := health.Codes{
		{Name: "store_full", Level: health.LevelProblem},
		{Name: "key_refused", Level: health.LevelProblem},
		{Name: "certificate_old", Level: health.LevelWarning},
	}
	up := alertRule{"AppDown", `up{job="app"} == 0`}
	for name, c := range map[string]struct {
		rules  []alertRule
		noRule map[string]string
		want   []string
	}{
		"every code has its rule or its reason": {
			rules:  []alertRule{up, {"AppStoreFull", `app_condition{code="store_full"} == 1`}, {"AppNeedsYou", `max by (code) (app_condition{code=~"key_refused"}) > 0`}},
			noRule: map[string]string{"certificate_old": "the page shows it, and it repairs itself"},
		},
		"a code that nobody decided on": {
			rules: []alertRule{{"AppStoreFull", `app_condition{code=~"store_full|key_refused"} == 1`}},
			want:  []string{"alertrules: PromQL.Codes[2] is selected by no rule and is not a NoRule key"},
		},
		"a code that is gone": {
			rules:  []alertRule{{"AppStoreFull", `app_condition{code=~"store_full|disk_full"} == 1`}},
			noRule: map[string]string{"key_refused": "seen on the page", "certificate_old": "seen on the page", "disk_full": "gone"},
			want: []string{
				"alertrules: rule 1 (line 4) of promql.yaml: selector 1 matcher 1 names a code that is not in PromQL.Codes",
				"alertrules: NoRule key 2 (in name order) is not a code in PromQL.Codes",
			},
		},
		"a rule over every code": {
			rules:  []alertRule{{"AppTrouble", `app_condition == 1`}},
			noRule: map[string]string{"store_full": "x", "key_refused": "x", "certificate_old": "x"},
			want:   []string{"alertrules: rule 1 (line 4) of promql.yaml: selector 1 has no code matcher, so it selects codes nobody decided on"},
		},
		"the family of another app": {
			rules:  []alertRule{{"OtherFull", `other_condition{code="store_full"} == 1`}},
			noRule: map[string]string{"key_refused": "x", "certificate_old": "x"},
			want:   []string{"alertrules: PromQL.Codes[0] is selected by no rule and is not a NoRule key"},
		},
		"a family that is not named": {
			rules:  []alertRule{{"AppStoreFull", `{__name__=~"app_.*",code="store_full"} == 1`}},
			noRule: map[string]string{"store_full": "x", "key_refused": "x", "certificate_old": "x"},
			want:   []string{"alertrules: rule 1 (line 4) of promql.yaml: selector 1 names no metric by =, so its family cannot be known"},
		},
		"a label that no condition has": {
			rules:  []alertRule{{"AppStoreFull", `app_condition{code="store_full",severity="problem"} == 1`}},
			noRule: map[string]string{"key_refused": "x", "certificate_old": "x"},
			want:   []string{"alertrules: rule 1 (line 4) of promql.yaml: selector 1 matcher 2 matches a label app_condition does not declare"},
		},
		"an alert that does not say which code": {
			rules:  []alertRule{{"AppStoreFull", `max(app_condition{code="store_full"} == 1)`}},
			noRule: map[string]string{"key_refused": "x", "certificate_old": "x"},
			want:   []string{"alertrules: rule 1 (line 4) of promql.yaml: selector 1 selects codes but the alert drops the code label, so it cannot say which code fired"},
		},
		"a rule that is no PromQL": {
			rules:  []alertRule{{"AppStoreFull", `app_condition{code=`}},
			noRule: map[string]string{"store_full": "x", "key_refused": "x", "certificate_old": "x"},
			want:   []string{"alertrules: rule 1 (line 4) of promql.yaml: its expr does not parse as PromQL"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"promql.yaml": ruleYAML(c.rules)})
			report(t, run(t, func(tb testing.TB) { alertrules.CheckCodes(tb, dir, "app_condition", codes, c.noRule) }), c.want)
		})
	}
	if got := run(t, func(tb testing.TB) { alertrules.CheckCodes(tb, t.TempDir(), "app_condition", codes, nil) }); got.fatal == "" {
		t.Error("a folder without the rules passes")
	}
}
