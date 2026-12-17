//go:build integration

package alertrules_test

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/apptest/alertrules"
)

// TestLokiIntegration runs Push and Query against the Loki at
// APPTEST_LOKI_URL, started with testdata/loki/config.yaml and the version
// production runs; CONTRIBUTING.md gives the command. The answers it
// expects are the ones Loki 3.7.11 gave.
func TestLokiIntegration(t *testing.T) {
	base := os.Getenv("APPTEST_LOKI_URL")
	if base == "" {
		t.Fatal("APPTEST_LOKI_URL is not set: start Loki and name its HTTP API")
	}
	loki := alertrules.Loki{URL: base}
	now := time.Now().UTC().Truncate(time.Second)
	at := func(ago time.Duration) time.Time { return now.Add(-ago) }

	t.Run("a state over mixed lines", func(t *testing.T) {
		nut := map[string]string{"container": "nut-upsd"}
		onBattery := `last_over_time({container="nut-upsd"} | logfmt | event=~"ONBATT|ONLINE" or msg="starting upsmon"` +
			` | label_format raised=` + "`{{ if eq .event \"ONBATT\" }}1{{ else }}0{{ end }}`" + ` | unwrap raised [6h]) by (container)`
		tn := loki.Push(t, alertrules.Stream{Labels: nut, Entries: []alertrules.Entry{
			{Time: at(30 * time.Second), Line: `level=info msg="UPS event" event=ONLINE ups=ups@localhost`},
			{Time: at(300 * time.Second), Line: `level=info msg="starting upsmon"`},
			{Time: at(60*time.Second + 123456*time.Nanosecond), Line: "0.001 Host sync timer expired, forcing shutdown"},
			{Time: at(120 * time.Second), Line: `level=info msg="UPS event" event=ONBATT ups=ups@localhost`},
		}})
		for _, c := range []struct {
			at   time.Time
			want float64
		}{
			{at(200 * time.Second), 0},
			{at(90 * time.Second), 1},
			{at(45 * time.Second), 1},
			{now, 0},
		} {
			got := tn.Query(t, onBattery, c.at)
			if want := []alertrules.Sample{{Labels: nut, Value: c.want}}; !reflect.DeepEqual(got, want) {
				t.Errorf("on battery at %s: got %v, want %v", c.at, got, want)
			}
		}
		sync := `sum by (container) (count_over_time({container="nut-upsd"} |~ ` +
			"`Host sync timer expired, forcing shutdown$`" + ` [15m])) > 0`
		if got, want := tn.Query(t, sync, now), []alertrules.Sample{{Labels: nut, Value: 1}}; !reflect.DeepEqual(got, want) {
			t.Errorf("host sync: got %v, want %v", got, want)
		}
	})

	t.Run("a named key a stream label also names", func(t *testing.T) {
		// The key stops Loki's scan, so the unwrapped field stays empty and
		// the line gives no sample.
		renovate := `last_over_time({container="renovate"} |= ` + "`msg=\"run finished\"`" +
			` | logfmt ok, scope | unwrap ok [14h]) by (container, scope) == 0`
		line := []alertrules.Entry{{Time: at(time.Minute), Line: `msg="run finished" scope=full result=failed ok=0`}}
		collide := loki.Push(t, alertrules.Stream{Labels: map[string]string{"container": "renovate", "scope": "full"}, Entries: line})
		if got := collide.Query(t, renovate, now); len(got) != 0 {
			t.Errorf("colliding scope: got %v, want no series", got)
		}
		plain := loki.Push(t, alertrules.Stream{Labels: map[string]string{"container": "renovate"}, Entries: line})
		want := []alertrules.Sample{{Labels: map[string]string{"container": "renovate", "scope": "full"}, Value: 0}}
		if got := plain.Query(t, renovate, now); !reflect.DeepEqual(got, want) {
			t.Errorf("plain: got %v, want %v", got, want)
		}
	})

	t.Run("a tenant per push", func(t *testing.T) {
		line := []alertrules.Entry{{Time: at(time.Minute), Line: "one"}}
		loki.Push(t, alertrules.Stream{Labels: map[string]string{"c": "x"}, Entries: line})
		other := loki.Push(t, alertrules.Stream{Labels: map[string]string{"c": "y"}, Entries: line})
		if got := other.Query(t, `count_over_time({c="x"} [1h])`, now); len(got) != 0 {
			t.Errorf("another tenant's stream: got %v, want no series", got)
		}
		if got := loki.Push(t).Query(t, `count_over_time({c=~".+"} [1h])`, now); len(got) != 0 {
			t.Errorf("an empty push: got %v, want no series", got)
		}
	})

	t.Run("overlapping selectors, quoting and both window edges", func(t *testing.T) {
		first, last := at(90*time.Second+1), at(10*time.Second)
		odd := map[string]string{"_a": `q"t\`, "d": "a\nb"}
		tn := loki.Push(t,
			alertrules.Stream{Labels: map[string]string{"c": "x"}, Entries: []alertrules.Entry{{Time: first, Line: "first"}}},
			alertrules.Stream{Labels: map[string]string{"c": "x", "d": "y"}, Entries: []alertrules.Entry{{Time: last, Line: "last"}}},
			alertrules.Stream{Labels: odd, Entries: []alertrules.Entry{{Time: last, Line: ""}}},
		)
		count := `sum(count_over_time({c="x"} [1ms]))`
		for _, c := range []struct {
			at   time.Time
			want []alertrules.Sample
		}{
			{first, []alertrules.Sample{{Labels: map[string]string{}, Value: 1}}},
			{first.Add(-time.Nanosecond), nil},
			{last, []alertrules.Sample{{Labels: map[string]string{}, Value: 1}}},
		} {
			got := tn.Query(t, count, c.at)
			if len(got) == 0 && len(c.want) == 0 {
				continue
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("count at %s: got %v, want %v", c.at, got, c.want)
			}
		}
	})

	t.Run("refusals", func(t *testing.T) {
		tn := loki.Push(t)
		for _, c := range []struct {
			expr, want string
		}{
			{`count_over_time({c="x"} | bogus [1m])`,
				"alertrules: Loki query: parse error at line 0, col 33: syntax error: unexpected RANGE"},
			{`{c="x"}`,
				"alertrules: Loki query: a log query, and Query takes a metric query, as a rule does"},
		} {
			r := run(t, func(tb testing.TB) { tn.Query(tb, c.expr, now) })
			if r.fatal != c.want {
				t.Errorf("%s:\n got %q\nwant %q", c.expr, r.fatal, c.want)
			}
		}
		secret := "sentinel-4f1c"
		leaky := loki.Push(t, alertrules.Stream{Labels: map[string]string{"c": "x"},
			Entries: []alertrules.Entry{{Time: at(time.Minute), Line: "n=" + secret}}})
		r := run(t, func(tb testing.TB) {
			leaky.Query(tb, `sum(count_over_time({c="x"} | logfmt | n > 1 [5m]))`, now)
		})
		want := "alertrules: Loki query: pipeline error LabelFilterErr, which fails the rule's evaluation in Loki too: " +
			"keep such lines out with an __error__ filter"
		if r.fatal != want || strings.Contains(r.fatal, secret) {
			t.Errorf("pipeline error:\n got %q\nwant %q", r.fatal, want)
		}
	})
}
