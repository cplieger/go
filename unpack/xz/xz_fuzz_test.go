package xz_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"

	"github.com/cplieger/go/unpack/xz"
	ulxz "github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

// refDictCap bounds the reference decoder, which allocates the dictionary a block header declares even when the
// block declares a smaller content size, as Decode does not.
const refDictCap = 16 << 20

// FuzzDecode_matchesReference holds Decode, fed one byte per read, to ulikunitz's own xz reader: whatever Decode
// accepts within its output bound, the reference decodes to the same bytes, unless the reference would need a
// dictionary over refDictCap.
func FuzzDecode_matchesReference(f *testing.F) {
	const maxOut = 1 << 20
	for _, name := range []string{"blocks", "crc32", "crc64", "sha256", "none", "dict16", "delta"} {
		b, err := os.ReadFile(filepath.Join("testdata", "sample-"+name+".srt.xz"))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
		f.Add(b[:len(b)/2])
		f.Add(append(append(bytes.Clone(b), 0, 0, 0, 0), b...))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		r, err := xz.Decode(t.Context(), iotest.OneByteReader(bytes.NewReader(src)), maxOut)
		if err != nil {
			return
		}
		got, err := io.ReadAll(io.LimitReader(r, maxOut+1))
		if err != nil || len(got) > maxOut {
			return
		}
		ref, err := ulxz.ReaderConfig{DictCap: refDictCap}.NewReader(bytes.NewReader(src))
		if _, big := errors.AsType[*lzma.ErrDictSize](err); big {
			return
		}
		if err != nil {
			t.Fatalf("Decode accepted %d bytes the reference refuses: %v", len(src), err)
		}
		want, err := io.ReadAll(io.LimitReader(ref, maxOut+1))
		if _, big := errors.AsType[*lzma.ErrDictSize](err); big {
			return
		}
		if err != nil {
			t.Fatalf("Decode accepted %d bytes the reference fails reading: %v", len(src), err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("Decode = %d bytes, the reference %d", len(got), len(want))
		}
	})
}
