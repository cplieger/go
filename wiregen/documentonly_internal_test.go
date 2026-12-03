package wiregen

import (
	"fmt"
	"testing"
	"time"
)

// Hiding every row of a large table stays linear: the visibility checks
// look each row up in one set, so 16 times the rows costs about 16 times
// the time. A per-name scan of DocumentOnly would cost about 256 times.
func TestDocumentOnlyLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing ratio")
	}
	small, large := hiddenRowsCost(t, 1000), hiddenRowsCost(t, 16000)
	if ratio := float64(large) / float64(small); ratio > 64 {
		t.Errorf("16 times the hidden rows took %.0f times as long (%v against %v), want linear growth", ratio, large, small)
	}
}

// hiddenRowsCost is the fastest of five runs of the visibility checks over
// n rows, all hidden.
func hiddenRowsCost(t *testing.T, n int) time.Duration {
	t.Helper()
	g := &generator{}
	for i := range n {
		name := fmt.Sprintf("rows.r%d", i)
		g.endpoints = append(g.endpoints, endpoint{Name: name})
		g.DocumentOnly = append(g.DocumentOnly, name)
	}
	best := time.Duration(1<<63 - 1)
	for range 5 {
		start := time.Now()
		if err := g.checkDocumentOnly(); err != nil {
			t.Fatal(err)
		}
		if rows := g.clientEndpoints(); len(rows) != 0 {
			t.Fatalf("%d rows visible, want none", len(rows))
		}
		best = min(best, time.Since(start))
	}
	return max(best, time.Microsecond)
}
