package sealed

import (
	"bytes"
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

// holderNameRE is docs/format.md's holder rule, written apart from the
// parser's own check.
var holderNameRE = regexp.MustCompile(`^[a-z0-9._/-]{1,257}$`)

// FuzzRecord checks that every text either is refused with errRecordFormat
// or is a record whose encoding is that text byte for byte (one spelling),
// whose hooks are holder names in strictly increasing order, and whose
// state fits its lines: no hook while rotating, a new key and a hook after;
// a record naming a new key has a ttl line, in whole seconds a Duration
// holds.
func FuzzRecord(f *testing.F) {
	oldID, newID := recordIDs()
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "state rotating")))
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 946684800", "ttl 86400", "state rotating")))
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 0", "state resealed", "hook accounts.users", "hook product.settings")))
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 9223372036", "state done", "hook a")))
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 07", "ttl 1", "state retired", "hook b", "hook a")))
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "state done", "hook a")))
	f.Add([]byte(recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 9223372037", "state done", "hook a")))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := parseRecord(data)
		if err != nil {
			if !errors.Is(err, errRecordFormat) {
				t.Fatalf("parseRecord = %v, want errRecordFormat", err)
			}
			return
		}
		if got := encodeRecord(&r); !bytes.Equal(got, data) {
			t.Fatalf("encodeRecord(parseRecord(%q)) = %q, want the same text", data, got)
		}
		for i, h := range r.hooks {
			if !holderNameRE.MatchString(h) {
				t.Fatalf("hook %q is not a holder name", h)
			}
			if i > 0 && strings.Compare(r.hooks[i-1], h) >= 0 {
				t.Fatalf("hooks %q not in strictly increasing order", r.hooks)
			}
		}
		rotating := bytes.Contains(data, []byte("\nstate rotating\n"))
		if rotating != (len(r.hooks) == 0) || (!rotating && r.newID == "") {
			t.Fatalf("record %q: a rotating record holds no hook, and a later one a new key and a hook", data)
		}
		if bytes.Contains(data, []byte("\nnew ")) != bytes.Contains(data, []byte("\nttl ")) {
			t.Fatalf("record %q: a new line without a ttl line, or the other way round", data)
		}
		if r.ttl < 0 || r.ttl > math.MaxInt64/int64(time.Second) {
			t.Fatalf("record %q: ttl %d is not whole seconds a Duration holds", data, r.ttl)
		}
	})
}
