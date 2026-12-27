package launch

import (
	"bytes"
	"testing"
	"testing/iotest"
)

// However the program arrives, the hash is the same.
func FuzzNodeHash_reads(f *testing.F) {
	f.Add([]byte("x" + testHash + "KIRO_KAS_NODE_PATH"))
	f.Add([]byte("KIRO_KAS_NODE_PATH" + testHash + "KIRO_KAS_NODE_PATHKIRO_KAS_NODE_PATH"))
	f.Add([]byte(testHash))
	f.Fuzz(func(t *testing.T, program []byte) {
		whole, wholeErr := NodeHash(bytes.NewReader(program))
		bytewise, bytewiseErr := NodeHash(iotest.OneByteReader(bytes.NewReader(program)))
		if whole != bytewise || (wholeErr == nil) != (bytewiseErr == nil) {
			t.Errorf("at once %q, %v; byte by byte %q, %v", whole, wholeErr, bytewise, bytewiseErr)
		}
		if wholeErr == nil && !bytes.Contains(program, []byte(whole+"KIRO_KAS_NODE_PATH")) {
			t.Errorf("NodeHash = %q, which the program does not hold before the name", whole)
		}
	})
}
