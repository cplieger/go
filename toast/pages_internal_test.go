package toast

import (
	"strconv"
	"testing"
	"time"
)

// TestPagesForgetEnds keeps the ends in memory no longer than they count.
func TestPagesForgetEnds(t *testing.T) {
	var pg pages
	now := time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)
	for i := range 100 {
		account := strconv.Itoa(i)
		pg.begin(account)
		pg.end(account, now)
	}
	pg.begin("last")
	pg.end("last", now.Add(pageLinger))
	if len(pg.ended) != 1 || len(pg.open) != 0 {
		t.Errorf("ends kept = %d, open = %d; want the last end alone", len(pg.ended), len(pg.open))
	}
}
