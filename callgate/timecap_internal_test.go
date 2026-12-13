package callgate

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestCountDropsExpiredTimes: with no service Cap, no cap query prunes the
// samples of a pool that has no PoolCap, so counting must.
func TestCountDropsExpiredTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dests, _ := ParseDestinations([]string{"http://svc.test/"})
		g, err := New(Config{Service: "svc", Destinations: dests, Classify: func(error) Answer { return Answer{Kind: OK} }, Disables: &noRecords{}, TimeCap: &TimeCap{Window: time.Minute, PoolCap: map[string]time.Duration{"graphql": time.Hour}}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		g.count("rest", time.Now())
		time.Sleep(2 * time.Minute)
		g.count("rest", time.Now())
		if len(g.spent) != 1 {
			t.Errorf("samples after a counted attempt past the window = %d, want 1", len(g.spent))
		}
	})
}
