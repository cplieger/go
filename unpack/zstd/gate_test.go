package zstd

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/cplieger/go/unpack"
)

// TestGate_ReservedBitBeforeWindow feeds the gate a frame header whose descriptor sets the reserved bit and whose
// window is far over maxDict. The reserved bit is refused first, so the header is corrupt, not a limit, however
// the decoder above happens to read.
func TestGate_ReservedBitBeforeWindow(t *testing.T) {
	t.Parallel()
	g := &gate{maxDict: 1024, part: magicPart, want: 4}
	var err error
	for _, b := range append(binary.LittleEndian.AppendUint32(nil, frameMagic), reservedBit, 0xFF) {
		if err = g.push(b); err != nil {
			break
		}
	}
	if _, ok := errors.AsType[*unpack.LimitError](err); ok || err == nil {
		t.Errorf("push = %v, want a corrupt header, not a *LimitError", err)
	}
}
