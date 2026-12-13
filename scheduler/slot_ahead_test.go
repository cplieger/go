package scheduler

import "testing"

// TestSlotAheadAlternates pins ahead's count against the order the slot
// serves its queues: interactive and yielded takes first, then automatic and
// batch takes one each while both wait (the order TestSlotOrder runs).
func TestSlotAheadAlternates(t *testing.T) {
	s := newSlot(func() {})
	holder := s.join(tierInteractive)
	defer s.drop(holder)
	auto1, auto2 := s.join(tierAutomatic), s.join(tierAutomatic)
	batch1, batch2 := s.join(tierBatch), s.join(tierBatch)
	person := s.join(tierInteractive)

	want := []struct {
		name string
		w    *waiter
		n    int
	}{
		{"person", person, 0},
		{"auto_1", auto1, 1},
		{"batch_1", batch1, 2},
		{"auto_2", auto2, 3},
		{"batch_2", batch2, 4},
		{"holder", holder, 0},
	}
	for _, c := range want {
		if got := s.ahead(c.w); got != c.n {
			t.Errorf("ahead(%s) = %d, want %d: a person first, then automatic and batch alternating", c.name, got, c.n)
		}
	}
}
