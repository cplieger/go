package zipx

import (
	"bytes"
	"strings"
	"testing"
)

// An entry counts once, wherever a read ends inside it.
func TestWatched_countsAcrossReads(t *testing.T) {
	list := []byte(strings.Repeat(entrySig+"0123456789", 40) + "PK\x01PK\x01\x02")
	want := bytes.Count(list, []byte(entrySig))
	for size := 1; size <= 60; size++ {
		w := &watched{size: 1 << 20, maxEntries: 1000, next: -1}
		for off := 0; off < len(list); off += size {
			if w.look(list[off:min(off+size, len(list))], int64(off)) {
				t.Fatalf("reads of %d bytes: refused", size)
			}
		}
		if size >= 3 && w.entries != want {
			t.Errorf("reads of %d bytes: %d entries, want %d", size, w.entries, want)
		}
	}
}
