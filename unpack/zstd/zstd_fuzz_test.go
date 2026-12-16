package zstd_test

import (
	"bytes"
	"io"
	"testing"
	"testing/iotest"

	"github.com/cplieger/go/unpack/zstd"
	kzstd "github.com/klauspost/compress/zstd"
)

// FuzzDecode_matchesReference holds Decode, fed one byte per read, to klauspost/compress's own decoder: within
// Decode's output bound, an input Decode accepts decodes to the same bytes there, and a non-empty input it calls corrupt
// fails there too.
func FuzzDecode_matchesReference(f *testing.F) {
	const maxOut, maxDict = 1 << 20, 1 << 20
	for _, src := range [][]byte{
		stream(f, content),
		stream(f, content, kzstd.WithEncoderCRC(false), kzstd.WithWindowSize(1<<10)),
		single(f, []byte("hello world")),
		single(f, nil),
		append(append(frame(0x00, 0x00), block(false, 0, 3)...), append([]byte("abc"), append(block(true, 1, 4), 'z')...)...),
		append([]byte{0x5F, 0x2A, 0x4D, 0x18, 1, 0, 0, 0, 9}, single(f, []byte("x"))...),
	} {
		f.Add(src)
		f.Add(src[:len(src)/2])
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		r, err := zstd.Decode(t.Context(), iotest.OneByteReader(bytes.NewReader(src)), maxDict)
		if err != nil {
			t.Fatalf("Decode = %v, want it to defer every failure to Read", err)
		}
		got, err := io.ReadAll(io.LimitReader(r, maxOut+1))
		r.Close()
		if len(got) > maxOut || isLimit(err) {
			return
		}
		ref, rerr := kzstd.NewReader(bytes.NewReader(src), kzstd.WithDecoderConcurrency(1), kzstd.WithDecoderMaxWindow(maxDict))
		if rerr != nil {
			t.Fatal(rerr)
		}
		defer ref.Close()
		want, rerr := io.ReadAll(io.LimitReader(ref, maxOut+1))
		switch {
		case err == nil && rerr != nil:
			t.Fatalf("Decode accepted %d bytes the reference fails reading: %v", len(src), rerr)
		case err == nil && !bytes.Equal(got, want):
			t.Fatalf("Decode = %d bytes, the reference %d", len(got), len(want))
		case err != nil && rerr == nil && len(src) > 0 && len(want) <= maxOut:
			t.Fatalf("Decode refused %d bytes the reference decodes: %v", len(src), err)
		}
	})
}
