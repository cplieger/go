package wiregen

import (
	"fmt"
	"testing"
	"time"
)

// Hiding every row of a large table stays linear: the visibility checks
// look each row up in one set, so 16 times the rows costs about 16 times
// the time. A per-name scan of DocumentOnly would cost about 256 times. The
// two sizes are timed in turn and each keeps its fastest run, so load from
// parallel tests slows both alike instead of inflating one.
func TestDocumentOnlyLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing ratio")
	}
	small, large := hiddenRows(1000), hiddenRows(16000)
	bestSmall, bestLarge := time.Duration(1<<63-1), time.Duration(1<<63-1)
	for range 15 {
		bestSmall = min(bestSmall, visibilityCost(t, small))
		bestLarge = min(bestLarge, visibilityCost(t, large))
	}
	bestSmall = max(bestSmall, time.Microsecond)
	if ratio := float64(bestLarge) / float64(bestSmall); ratio > 64 {
		t.Errorf("16 times the hidden rows took %.0f times as long (%v against %v), want linear growth", ratio, bestLarge, bestSmall)
	}
}

// hiddenRows is a generator of n rows, all hidden.
func hiddenRows(n int) *generator {
	g := &generator{}
	for i := range n {
		name := fmt.Sprintf("rows.r%d", i)
		g.endpoints = append(g.endpoints, endpoint{Name: name})
		g.DocumentOnly = append(g.DocumentOnly, name)
	}
	return g
}

// visibilityCost is one run of g's visibility checks.
func visibilityCost(t *testing.T, g *generator) time.Duration {
	t.Helper()
	start := time.Now()
	if err := g.checkDocumentOnly(); err != nil {
		t.Fatal(err)
	}
	if rows := g.clientEndpoints(); len(rows) != 0 {
		t.Fatalf("%d rows visible, want none", len(rows))
	}
	return time.Since(start)
}
