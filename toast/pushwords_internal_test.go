package toast

import "testing"

func TestPassCache(t *testing.T) {
	t.Run("a read keeps its answer for the pass", func(t *testing.T) {
		var c passCache[int]
		reads := 0
		read := func() (int, error) { reads++; return reads, nil }
		c.get("k", read)
		if v, _ := c.get("k", read); v != 1 || reads != 1 {
			t.Errorf("second get = %d after %d reads, want 1 after 1", v, reads)
		}
		c.reset()
		if v, _ := c.get("k", read); v != 2 {
			t.Errorf("get after reset = %d, want a fresh read", v)
		}
	})
	t.Run("a read a reset overtook answers but is not kept", func(t *testing.T) {
		var c passCache[int]
		v, _ := c.get("k", func() (int, error) { c.reset(); return 1, nil })
		if v != 1 {
			t.Errorf("get = %d, want the read's 1", v)
		}
		if v, _ := c.get("k", func() (int, error) { return 2, nil }); v != 2 {
			t.Errorf("next get = %d, want it to read again", v)
		}
	})
}
