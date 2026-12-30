package health

import (
	"strings"
	"testing"
)

// The names of the failing checks stand in one header, in their order, and only plain
// ones; the body stays as it is without them.
func TestCheckHandler_namesTheFailingChecks(t *testing.T) {
	down := func(names ...string) []Check {
		checks := []Check{{Signal: stubSignal{healthy: true}, Name: "web"}}
		for _, n := range names {
			checks = append(checks, Check{Signal: stubSignal{}, Name: n})
		}
		return checks
	}
	for name, c := range map[string]struct {
		want   string
		checks []Check
	}{
		"all well":       {"", down()},
		"without a name": {"", down("")},
		"in order":       {"store, scan:movies", down("store", "scan:movies")},
		"no plain word":  {"store and 3 more", down("NO NAME", "store", "a\r\nb", "a,b")},
		"one unnamed":    {"store and 1 more", down("store", "")},
		"five":           {"a, b, c, d, e", down("a", "b", "c", "d", "e")},
		"more than five": {"a, b, c, d, e and 2 more", down("a", "b", "c", "d", "e", "f", "g")},
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(t, CheckHandler(c.checks...))
			if got := rec.Header().Get("Health-Failing"); got != c.want {
				t.Errorf("Health-Failing = %q, want %q", got, c.want)
			}
			if strings.Contains(rec.Body.String(), "store") {
				t.Errorf("the body names a check: %s", rec.Body)
			}
		})
	}
}
