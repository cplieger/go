package sealed

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

// recordVersionLine is the first line of every write record this release
// reads and writes.
const recordVersionLine = "sealed-key-write/v1"

// pendingWrite is a write record: the ids of the ring proven durable, and
// those of each ring a write may have left at the key path, the earlier
// first. at, what Lstat found at the path after the last such write (nil
// for nothing), is kept in memory only.
type pendingWrite struct {
	at        os.FileInfo
	prior     KeyIDs
	attempted [2]KeyIDs
}

// set reports whether w names a write.
func (w *pendingWrite) set() bool { return w.attempted[0] != (KeyIDs{}) }

// names reports whether ids are those of a ring w names as written.
func (w *pendingWrite) names(ids KeyIDs) bool {
	return ids != (KeyIDs{}) && (ids == w.attempted[0] || ids == w.attempted[1])
}

// next returns the record of a write of the ring with ids next, made while
// prior is installed and the path holds the ring with ids at (none for
// nothing). Beside next it names the latest of w's rings a power loss can
// still leave at the path: at, when w names it, else w's last ring.
func (w *pendingWrite) next(prior, at, next KeyIDs) pendingWrite {
	rec := pendingWrite{prior: prior, attempted: [2]KeyIDs{next}}
	if !w.set() {
		return rec
	}
	candidates := [3]KeyIDs{w.attempted[1], w.attempted[0]}
	if w.names(at) {
		candidates = [3]KeyIDs{at, w.attempted[1], w.attempted[0]}
	}
	for _, own := range candidates {
		if own != (KeyIDs{}) && own != next {
			rec.attempted = [2]KeyIDs{own, next}
			break
		}
	}
	return rec
}

// encodeWriteRecord returns w in docs/format.md's grammar. It holds key ids,
// never a key.
func encodeWriteRecord(w *pendingWrite) []byte {
	b := append([]byte(recordVersionLine), '\n')
	b = appendIDLine(b, "prior", w.prior)
	for _, ids := range w.attempted {
		if ids != (KeyIDs{}) {
			b = appendIDLine(b, "attempted", ids)
		}
	}
	return b
}

func appendIDLine(b []byte, word string, ids KeyIDs) []byte {
	b = append(b, word...)
	for _, id := range [2]string{ids.Current, ids.Previous} {
		if id != "" {
			b = append(b, ' ')
			b = append(b, id...)
		}
	}
	return append(b, '\n')
}

// parseWriteRecord returns the write record data read from path, or
// ErrKeyFileFormat naming path and the line it refused.
func parseWriteRecord(path string, data []byte) (pendingWrite, error) {
	refuse := func(line int, reason string) (pendingWrite, error) {
		return pendingWrite{}, fmt.Errorf("%w: %s: line %d: %s", ErrKeyFileFormat, path, line, reason)
	}
	lines := bytes.Split(data, lf)
	if !bytes.Equal(lines[0], []byte(recordVersionLine)) {
		return refuse(1, "not a write record version line")
	}
	if last := lines[len(lines)-1]; len(last) != 0 {
		return refuse(len(lines), "no line feed at its end")
	}
	idLines := lines[1 : len(lines)-1]
	switch {
	case len(idLines) < 2:
		return refuse(len(idLines)+2, "no attempted line")
	case len(idLines) > 3:
		return refuse(5, "more than two attempted lines")
	}
	var w pendingWrite
	for i, line := range idLines {
		word, least := "attempted", 1
		if i == 0 {
			word, least = "prior", 0
		}
		ids, ok := splitIDLine(string(line), word, least)
		if !ok {
			return refuse(i+2, "not a "+word+" line")
		}
		if i == 0 {
			w.prior = ids
		} else {
			w.attempted[i-1] = ids
		}
	}
	if w.attempted[0] == w.attempted[1] {
		return refuse(4, "the same ids as line 3")
	}
	return w, nil
}

// splitIDLine returns the ids of a line that is word and then least to two
// distinct ids, each 32 lowercase hex digits.
func splitIDLine(line, word string, least int) (KeyIDs, bool) {
	fields := strings.Split(line, " ")
	if fields[0] != word || len(fields)-1 < least || len(fields)-1 > 2 {
		return KeyIDs{}, false
	}
	for _, id := range fields[1:] {
		if len(id) != 2*idLen || strings.ContainsFunc(id, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') }) {
			return KeyIDs{}, false
		}
	}
	var ids KeyIDs
	if len(fields) > 1 {
		ids.Current = fields[1]
	}
	if len(fields) > 2 {
		ids.Previous = fields[2]
	}
	return ids, ids.Previous != ids.Current || ids.Current == ""
}
