package alertrules

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/VictoriaMetrics/metricsql"
)

// errorsLoggedSuffix is the family of measure's NewErrorsLogged behind an app's prefix.
const errorsLoggedSuffix = "_errors_logged_total"

// maxErrorsFor is how long the alert's rule may wait: one line keeps the expression true for
// 15 minutes.
const maxErrorsFor = 5 * time.Minute

// ErrorsLogged returns the expression of an app's one alert on the lines it logs at ERROR,
// over measure's NewErrorsLogged behind prefix, the app's own. It fires while a line was
// logged in the last 15 minutes. quiet are the names of lines that ring nobody.
//
// increase alone misses the first count of a name, which has no series before it. So a
// series counts that was not there 15 minutes ago, if the app was scraped then: after a
// scrape that failed, every series looks new. And every count of a process younger than 15
// minutes is new, also where the process before it had the same number.
func ErrorsLogged(prefix string, quiet ...string) string {
	family := prefix + errorsLoggedSuffix
	x := family
	if len(quiet) > 0 {
		not := make([]string, 0, len(quiet))
		for _, q := range slices.Sorted(slices.Values(quiet)) {
			not = append(not, "event!="+strconv.Quote(q))
		}
		x += "{" + strings.Join(not, ",") + "}"
	}
	return fmt.Sprintf(`increase(%[1]s[15m]) > 0
or (%[1]s unless %[1]s offset 15m) > 0 and on (job, instance) %[2]s{event="other"} offset 15m
or %[1]s > 0 and on (job, instance) process_start_time_seconds > time() - 900`, x, family)
}

// errorsLogged checks that an app which counts its ERROR lines has the one alert on them,
// with the quiet names of the test and no others.
func (c *promChecker) errorsLogged(prefix string, rules []placedRule, quiet map[string]string) []string {
	family := prefix + errorsLoggedSuffix
	if _, ok := c.page[family]; !ok {
		if len(quiet) > 0 {
			return []string{"PromQL.QuietErrors is set and the page does not serve " + family}
		}
		return nil
	}
	var out []string
	names := slices.Sorted(maps.Keys(quiet))
	for i, name := range names {
		if strings.TrimSpace(quiet[name]) == "" {
			out = append(out, fmt.Sprintf("PromQL.QuietErrors key %d has no reason", i+1))
		}
	}
	want := canonical(ErrorsLogged(prefix, names...))
	var others []string
	for i := range rules {
		if !strings.Contains(rules[i].Expr, family) {
			continue
		}
		if canonical(rules[i].Expr) == want {
			if waitsTooLong(rules[i].For) {
				out = append(out, string(rules[i].at)+": its for is over 5m, and one line keeps the expression true for 15 minutes alone")
			}
			return out
		}
		others = append(others, string(rules[i].at))
	}
	if len(others) == 0 {
		return append(out, "no rule reads "+family+"; its expression is what ErrorsLogged returns")
	}
	return append(out, strings.Join(others, " and ")+": the expression on "+family+" is not what ErrorsLogged returns for the names in PromQL.QuietErrors")
}

func waitsTooLong(wait string) bool {
	ms, err := metricsql.DurationValue(cmp.Or(wait, "0s"), 0)
	return err != nil || time.Duration(ms)*time.Millisecond > maxErrorsFor
}

// canonical is expr in metricsql's own writing, so that spaces and brackets do not count.
func canonical(expr string) string {
	e, err := metricsql.Parse(expr)
	if err != nil {
		return ""
	}
	return string(e.AppendString(nil))
}
