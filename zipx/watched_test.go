package zipx

import (
	"encoding/binary"
	"strings"
	"testing"
)

// An entry counts once, wherever a read ends inside it, and what its notes look like does
// not count.
func TestWatched_followsTheEntries(t *testing.T) {
	entry := func(name, extra, comment string) string {
		b := make([]byte, 46)
		copy(b, entrySig)
		binary.LittleEndian.PutUint16(b[28:], uint16(len(name)))
		binary.LittleEndian.PutUint16(b[30:], uint16(len(extra)))
		binary.LittleEndian.PutUint16(b[32:], uint16(len(comment)))
		return string(b) + name + extra + comment
	}
	list := strings.Repeat(entry("a", "", "")+entry("", entrySig, entrySig+entrySig)+entry("name", "x", strings.Repeat("c", 90)), 15)
	data := list + endSig + strings.Repeat("\x00", 42) + entry("behind the end", "", "")
	for size := 1; size <= 200; size++ {
		w := &watched{size: 1 << 20, maxEntries: 45, maxListed: int64(len(list)), next: -1}
		for off := 0; off < len(data); off += size {
			w.look([]byte(data[off:min(off+size, len(data))]), int64(off))
		}
		if w.entries != 45 || w.listed != int64(len(list)) || w.err != nil {
			t.Errorf("reads of %d bytes: %d entries of %d bytes, %v; want 45 of %d", size, w.entries, w.listed, w.err, len(list))
		}
	}
}
