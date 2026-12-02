package sealed

import (
	"bytes"
	"errors"
	"testing"
)

// FuzzParseWriteRecord_canonical checks docs/format.md's rule that one write
// record state has one spelling: the parser never panics; each refusal is
// ErrKeyFileFormat and holds no hex run an id would leave; and each record
// it accepts names one or two distinct attempted rings and encodes back to
// exactly its bytes.
func FuzzParseWriteRecord_canonical(f *testing.F) {
	for _, c := range writeRecordTexts(f) {
		f.Add([]byte(c.text))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		rec, err := parseWriteRecord(testKeyPath+recordSuffix, data)
		if err != nil {
			if rec.set() || !errors.Is(err, ErrKeyFileFormat) || hexRun.MatchString(err.Error()) {
				t.Fatalf("refused with a record %v and %q; want none, ErrKeyFileFormat and no hex run", rec.set(), err)
			}
			return
		}
		if !rec.set() || rec.attempted[0] == rec.attempted[1] {
			t.Fatalf("accepted attempted rings %+v", rec.attempted)
		}
		if enc := encodeWriteRecord(&rec); !bytes.Equal(enc, data) {
			t.Errorf("accepted %q, which encodes to %q", data, enc)
		}
	})
}
