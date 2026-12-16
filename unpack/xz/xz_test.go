package xz_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/xz"
	ulxz "github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decode reads all of src through Decode.
func decode(src []byte, maxDict uint32) ([]byte, error) {
	r, err := xz.Decode(context.Background(), bytes.NewReader(src), maxDict)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func isLimit(err error) bool {
	_, ok := errors.AsType[*unpack.LimitError](err)
	return ok
}

// encode compresses b with ulikunitz's writer, which declares no sizes in its block headers.
func encode(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := ulxz.WriterConfig{DictCap: 1 << 16}.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The samples are xz-utils output: sample-blocks holds several blocks, the check samples one block each with both
// sizes in its header, and the dict samples a 16 MiB and a 24 MiB dictionary with no sizes declared.
func TestDecode_Samples(t *testing.T) {
	t.Parallel()
	want := read(t, "sample.srt")
	for _, tc := range []struct {
		name    string
		maxDict uint32
	}{
		{"blocks", 16 << 20},
		{"crc32", 16 << 20},
		{"crc64", 16 << 20},
		{"sha256", 16 << 20},
		{"none", 16 << 20},
		{"dict16", 16 << 20},
		{"dict24", 24 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decode(read(t, "sample-"+tc.name+".srt.xz"), tc.maxDict)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("Decode = %d bytes, %v; want sample.srt", len(got), err)
			}
		})
	}
}

func TestDecode_MaxDict(t *testing.T) {
	t.Parallel()
	t.Run("declared dictionary above maxDict", func(t *testing.T) {
		t.Parallel()
		_, err := decode(read(t, "sample-dict24.srt.xz"), 16<<20)
		le, ok := errors.AsType[*unpack.LimitError](err)
		if !ok || le.Limit != unpack.MaxDict || le.At != 16<<20 {
			t.Errorf("Decode = %v, want *LimitError{MaxDict, 16 MiB}", err)
		}
	})
	t.Run("refused from the block header alone", func(t *testing.T) {
		t.Parallel()
		// The stream header and the first block's 12-byte header, with no compressed data after it.
		_, err := decode(read(t, "sample-dict24.srt.xz")[:24], 16<<20)
		if !isLimit(err) {
			t.Errorf("Decode = %v, want a *LimitError before any LZMA2 data", err)
		}
	})
	t.Run("bounded by the declared content size", func(t *testing.T) {
		t.Parallel()
		src := read(t, "sample-crc32.srt.xz") // an 8 MiB dictionary over 4946 declared bytes
		if _, err := decode(src, 4946); err != nil {
			t.Errorf("Decode(maxDict = content size) = %v, want nil", err)
		}
		if _, err := decode(src, 4945); !isLimit(err) {
			t.Errorf("Decode(maxDict below content size) = %v, want a *LimitError", err)
		}
	})
}

func TestDecode_Refused(t *testing.T) {
	t.Parallel()
	good := read(t, "sample-crc64.srt.xz")
	flip := func(i int) []byte {
		b := bytes.Clone(good)
		b[i] ^= 1
		return b
	}
	for name, src := range map[string][]byte{
		"delta filter chain":   read(t, "sample-delta.srt.xz"),
		"empty":                nil,
		"not xz":               []byte("plain text, not an xz stream"),
		"stream header flags":  flip(7),
		"block header":         flip(14),
		"LZMA2 data":           flip(40),
		"block check":          flip(len(good) - 30),
		"index":                flip(len(good) - 18),
		"footer":               flip(len(good) - 3),
		"trailing garbage":     append(bytes.Clone(good), "junk"...),
		"padding not of four":  append(bytes.Clone(good), 0, 0, 0),
		"stream after padding": append(append(bytes.Clone(good), 0, 0, 0, 0), 1, 2, 3, 4),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := decode(src, 16<<20)
			if err == nil || isLimit(err) {
				t.Errorf("Decode = %v, want a corrupt-stream error", err)
			}
		})
	}
	t.Run("every truncation", func(t *testing.T) {
		t.Parallel()
		for n := range good {
			if _, err := decode(good[:n], 16<<20); err == nil || isLimit(err) {
				t.Fatalf("Decode(first %d bytes) = %v, want a corrupt-stream error", n, err)
			}
		}
	})
}

func TestDecode_Concatenated(t *testing.T) {
	t.Parallel()
	one := read(t, "sample-crc32.srt.xz")
	want := read(t, "sample.srt")
	src := append(append(append(bytes.Clone(one), 0, 0, 0, 0), one...), 0, 0, 0, 0, 0, 0, 0, 0)
	got, err := decode(src, 16<<20)
	if err != nil || !bytes.Equal(got, append(bytes.Clone(want), want...)) {
		t.Errorf("Decode = %d bytes, %v; want sample.srt twice", len(got), err)
	}
}

func TestDecode_ReadErrorIsPathFree(t *testing.T) {
	t.Parallel()
	cause := errors.New("read /srv/secret/file.xz: input/output error")
	src := io.MultiReader(bytes.NewReader(read(t, "sample-none.srt.xz")[:100]), errReader{cause})
	r, err := xz.Decode(t.Context(), src, 16<<20)
	if err == nil {
		_, err = io.ReadAll(r)
	}
	if err == nil || errors.Unwrap(err) != nil || errors.Is(err, cause) {
		t.Errorf("Decode = %v, want a fixed error with no cause", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestDecode_ThroughUnpack(t *testing.T) {
	t.Parallel()
	opt := unpack.WithDecoder(unpack.Xz, xz.Decode)
	t.Run("Decompress", func(t *testing.T) {
		t.Parallel()
		want := read(t, "sample.srt")
		r, err := unpack.Decompress(t.Context(), bytes.NewReader(read(t, "sample-blocks.srt.xz")), unpack.Xz, 1<<20, opt)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if cerr := r.Close(); err == nil {
			err = cerr
		}
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("Decompress = %d bytes, %v; want sample.srt", len(got), err)
		}
	})
	t.Run("Decompress past maxOut", func(t *testing.T) {
		t.Parallel()
		r, err := unpack.Decompress(t.Context(), bytes.NewReader(read(t, "sample-blocks.srt.xz")), unpack.Xz, 4945, opt)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := io.ReadAll(r); !isLimit(err) {
			t.Errorf("ReadAll = %v, want a *LimitError", err)
		}
	})
}

// part is one block of a built stream: its header fields between the size byte and the CRC, and its content.
type part struct {
	fields  []byte
	content []byte
}

// lone is the header fields of a block holding a lone LZMA2 filter with a 64 KiB dictionary and no declared sizes.
var lone = []byte{0x00, 0x21, 0x01, 0x08}

func vliOf(v int64) []byte {
	var b []byte
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func pad4(b []byte, from int) []byte {
	for (len(b)-from)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func lzma2Of(t *testing.T, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := lzma.Writer2Config{DictCap: 1 << 16}.NewWriter2(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// stream builds an xz stream with a CRC32 check from parts, by xz-file-format 1.2.0. edit, when set, changes the index
// records (unpadded, uncompressed) before they are written; backward adds to the footer's backward size.
func stream(t *testing.T, parts []part, edit func([][2]int64) [][2]int64, backward uint32) []byte {
	t.Helper()
	le32 := binary.LittleEndian.AppendUint32
	flags := []byte{0, 1}
	out := append([]byte{0xFD, '7', 'z', 'X', 'Z', 0}, flags...)
	out = le32(out, crc32.ChecksumIEEE(flags))
	var recs [][2]int64
	for _, p := range parts {
		h := pad4(append([]byte{0}, p.fields...), -4)
		h[0] = byte((len(h)+4)/4 - 1)
		h = le32(h, crc32.ChecksumIEEE(h))
		data := lzma2Of(t, p.content)
		start := len(out)
		out = pad4(append(append(out, h...), data...), start)
		out = le32(out, crc32.ChecksumIEEE(p.content))
		recs = append(recs, [2]int64{int64(len(h) + len(data) + 4), int64(len(p.content))})
	}
	if edit != nil {
		recs = edit(recs)
	}
	idx := append([]byte{0}, vliOf(int64(len(recs)))...)
	for _, r := range recs {
		idx = append(append(idx, vliOf(r[0])...), vliOf(r[1])...)
	}
	idx = pad4(idx, 0)
	idx = le32(idx, crc32.ChecksumIEEE(idx))
	out = append(out, idx...)
	f := append(le32(nil, uint32(len(idx)/4-1)+backward), flags...)
	out = le32(out, crc32.ChecksumIEEE(f))
	return append(append(out, f...), 'Y', 'Z')
}

// TestDecode_DeclaredSizeOverrun pins a block that holds more than its header declares: Decode fails it as corrupt,
// handing out the bytes that came with the failure, so through Decompress with maxOut at the declared size the
// overrun is the MaxBytes limit and no byte past maxOut reaches the caller.
func TestDecode_DeclaredSizeOverrun(t *testing.T) {
	t.Parallel()
	a := []byte("first block content")
	declared := int64(len(a)) - 5
	fields := append(append([]byte{0x80}, vliOf(declared)...), lone[1:]...)
	src := stream(t, []part{{fields, a}}, nil, 0)
	if _, err := decode(src, 1<<16); err == nil || isLimit(err) {
		t.Errorf("Decode = %v, want a corrupt-stream error", err)
	}
	for maxOut, wantLimit := range map[int64]bool{declared: true, int64(len(a)) + 10: false} {
		r, err := unpack.Decompress(t.Context(), bytes.NewReader(src), unpack.Xz, maxOut, unpack.WithDecoder(unpack.Xz, xz.Decode))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		_ = r.Close()
		if le, ok := errors.AsType[*unpack.LimitError](err); ok != wantLimit || ok && (le.Limit != unpack.MaxBytes || le.At != maxOut) || err == nil {
			t.Errorf("maxOut %d: ReadAll = %v, want a MaxBytes limit: %v", maxOut, err, wantLimit)
		}
		if int64(len(got)) > min(maxOut, declared) {
			t.Errorf("maxOut %d: %d bytes reached the caller, want at most %d", maxOut, len(got), min(maxOut, declared))
		}
	}
}

// failsWithData returns all of data together with err in one Read, as a reader may at its last read.
type failsWithData struct {
	err  error
	data []byte
}

func (f *failsWithData) Read(p []byte) (int, error) {
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, f.err
}

// TestDecode_BytesWithAFailureAreNotUsed pins the gate beneath the buffer: a read that returns a whole valid stream
// together with an error that is not io.EOF itself decodes nothing.
func TestDecode_BytesWithAFailureAreNotUsed(t *testing.T) {
	t.Parallel()
	for name, serr := range map[string]error{"wrapped EOF": fmt.Errorf("read: %w", io.EOF), "unexpected EOF": io.ErrUnexpectedEOF} {
		r, err := xz.Decode(t.Context(), &failsWithData{data: read(t, "sample-crc32.srt.xz"), err: serr}, 1<<20)
		var got []byte
		if err == nil {
			got, err = io.ReadAll(r)
		}
		if err == nil || len(got) != 0 || isLimit(err) {
			t.Errorf("%s: Decode = %d bytes, %v; want no bytes and a corrupt-stream error", name, len(got), err)
		}
	}
}

// TestDecode_Spec drives the container rules with streams whose checksums are all valid, so only the rule under test
// can refuse them.
func TestDecode_Spec(t *testing.T) {
	t.Parallel()
	a, b := []byte("first block content"), []byte("second")
	two := []part{{lone, a}, {lone, b}}
	sized := func(compressed, uncompressed int64) []byte { // lone with both sizes declared
		return append(append([]byte{0xC0}, append(vliOf(compressed), vliOf(uncompressed)...)...), lone[1:]...)
	}
	compressedA := int64(len(lzma2Of(t, a)))
	ab := append(bytes.Clone(a), b...)
	for _, tc := range []struct {
		name      string
		src, want []byte
	}{
		{"two blocks", stream(t, two, nil, 0), ab},
		{"declared sizes", stream(t, []part{{sized(compressedA, int64(len(a))), a}}, nil, 0), a},
		{"padded concatenation", append(append(stream(t, two, nil, 0), 0, 0, 0, 0), stream(t, two, nil, 0)...), append(bytes.Clone(ab), ab...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := decode(tc.src, 1<<16); err != nil || !bytes.Equal(got, tc.want) {
				t.Errorf("Decode = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	for name, src := range map[string][]byte{
		"index lists one block fewer": stream(t, two, func(r [][2]int64) [][2]int64 { return r[:1] }, 0),
		"index lists one block more":  stream(t, two, func(r [][2]int64) [][2]int64 { return append(r, r[0]) }, 0),
		"index record contradicts": stream(t, two, func(r [][2]int64) [][2]int64 {
			r[1][1]++
			return r
		}, 0),
		"footer backward size":                stream(t, two, nil, 1),
		"two filters":                         stream(t, []part{{append([]byte{0x01}, append(lone[1:], 0, 0)...), a}}, nil, 0),
		"declared content too small":          stream(t, []part{{sized(compressedA, int64(len(a))-1), a}}, nil, 0),
		"declared content too large":          stream(t, []part{{sized(compressedA, int64(len(a))+1), a}}, nil, 0),
		"declared compressed size wrong":      stream(t, []part{{sized(compressedA+1, int64(len(a))), a}}, nil, 0),
		"declared compressed size short":      stream(t, []part{{sized(compressedA-1, int64(len(a))), a}}, nil, 0),
		"padding between streams not of four": append(append(stream(t, two, nil, 0), 0, 0), stream(t, two, nil, 0)...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := decode(src, 1<<16); err == nil || isLimit(err) {
				t.Errorf("Decode = %v, want a corrupt-stream error", err)
			}
		})
	}
}

// TestDecode_DictionaryFloor pins that the decoder's 4096-byte floor counts against maxDict: a block declaring 19
// bytes of content still needs 4096.
func TestDecode_DictionaryFloor(t *testing.T) {
	t.Parallel()
	a := []byte("first block content")
	fields := append(append([]byte{0xC0}, append(vliOf(int64(len(lzma2Of(t, a)))), vliOf(int64(len(a)))...)...), lone[1:]...)
	src := stream(t, []part{{fields, a}}, nil, 0)
	if got, err := decode(src, 4096); err != nil || !bytes.Equal(got, a) {
		t.Errorf("Decode(maxDict 4096) = %q, %v; want %q", got, err, a)
	}
	_, err := decode(src, 4095)
	if le, ok := errors.AsType[*unpack.LimitError](err); !ok || le.Limit != unpack.MaxDict || le.At != 4095 {
		t.Errorf("Decode(maxDict 4095) = %v, want *LimitError{MaxDict, 4095}", err)
	}
}

// TestDecode_IndexCountComesFirst pins that an index whose record count differs from the blocks read is refused
// at its count, before any record is read: the stream is cut just after the count.
func TestDecode_IndexCountComesFirst(t *testing.T) {
	t.Parallel()
	two := []part{{lone, []byte("first block content")}, {lone, []byte("second")}}
	full := stream(t, two, func(r [][2]int64) [][2]int64 { return append(r, r[0]) }, 0)
	backward := int(binary.LittleEndian.Uint32(full[len(full)-8:]))
	index := len(full) - 12 - (backward+1)*4
	if full[index] != 0 || full[index+1] != 3 {
		t.Fatalf("index at %d starts %x, want 00 03", index, full[index:index+2])
	}
	_, err := decode(full[:index+2], 1<<16)
	if err == nil || err.Error() != "xz: the index does not list the blocks read" {
		t.Errorf("Decode = %v, want the index count refused before the stream is found cut short", err)
	}
}

// oneByte delivers src one byte per Read and counts what it delivered.
type oneByte struct {
	src []byte
	n   int
}

func (o *oneByte) Read(p []byte) (int, error) {
	if o.n == len(o.src) {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = o.src[o.n]
	o.n++
	return 1, nil
}

// TestDecode_ReadsNoFurtherThanTheDeclaredCompressedSize pins the read bound a block's declared compressed size
// sets, apart from the verdict: a block declaring one byte fewer than its LZMA2 data fails without the decoder
// reading the last byte, as a source handing out one byte at a time shows.
func TestDecode_ReadsNoFurtherThanTheDeclaredCompressedSize(t *testing.T) {
	t.Parallel()
	a := []byte("first block content")
	compressed := int64(len(lzma2Of(t, a)))
	fields := append(append([]byte{0xC0}, append(vliOf(compressed-1), vliOf(int64(len(a)))...)...), lone[1:]...)
	src := stream(t, []part{{fields, a}}, nil, 0)
	const streamHeader = 12
	blockHeader := (int(src[streamHeader]) + 1) * 4
	o := &oneByte{src: src}
	r, err := xz.Decode(t.Context(), o, 1<<16)
	if err == nil {
		_, err = io.ReadAll(r)
	}
	if err == nil || isLimit(err) {
		t.Fatalf("Decode = %v, want a corrupt-stream error", err)
	}
	if bound := streamHeader + blockHeader + int(compressed) - 1; o.n > bound {
		t.Errorf("the decoder read %d bytes, want at most %d: past the declared compressed size", o.n, bound)
	}
}

// TestDecode_BytesBeforeAnInvalidChunkComeWithTheError pins that a read decoding one LZMA2 chunk and then meeting an
// invalid chunk header returns that chunk's bytes together with the corrupt-stream error, so a meter above counts them.
func TestDecode_BytesBeforeAnInvalidChunkComeWithTheError(t *testing.T) {
	t.Parallel()
	content := []byte("first chunk content")
	data := lzma2Of(t, content)
	src := stream(t, []part{{lone, content}}, nil, 0)
	i := bytes.Index(src, data)
	if i < 0 || data[len(data)-1] != 0 {
		t.Fatal("the LZMA2 data does not end with its end marker")
	}
	src[i+len(data)-1] = 0x03 // the end marker becomes a control byte LZMA2 does not define
	r, err := xz.Decode(t.Context(), bytes.NewReader(src), 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	n, err := r.Read(make([]byte, 1024))
	if n != len(content) || err == nil || isLimit(err) {
		t.Errorf("Read = %d, %v; want %d bytes with a corrupt-stream error", n, err, len(content))
	}
}

// TestDecode_LimitVerdictIsACopy pins that a caller that changes the *LimitError it got reads the same verdict again.
func TestDecode_LimitVerdictIsACopy(t *testing.T) {
	t.Parallel()
	r, err := xz.Decode(t.Context(), bytes.NewReader(read(t, "sample-dict24.srt.xz")), 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Read(make([]byte, 64))
	le, ok := errors.AsType[*unpack.LimitError](err)
	if !ok {
		t.Fatalf("Read = %v, want a *LimitError", err)
	}
	for range 2 { // the first error is the one raised, every later one the latch's
		le.Limit, le.At = unpack.MaxBytes, 1
		_, err = r.Read(make([]byte, 64))
		if le, ok = errors.AsType[*unpack.LimitError](err); !ok || le.Limit != unpack.MaxDict || le.At != 16<<20 {
			t.Fatalf("Read after a changed verdict = %v, want *LimitError{MaxDict, 16 MiB}", err)
		}
	}
}

// TestDecode_DictionaryAnIntCannotHold pins the 32-bit refusal: a block declaring a 3 GiB dictionary under a maxDict
// of math.MaxUint32 is refused from its header, with the largest int as At. A 64-bit build allows that dictionary,
// and opening it would allocate it, so the test runs on 32-bit builds only (GOARCH=386 go test).
func TestDecode_DictionaryAnIntCannotHold(t *testing.T) {
	t.Parallel()
	if math.MaxInt > math.MaxUint32 {
		t.Skip("a 64-bit int holds every uint32 dictionary")
	}
	fields := []byte{0x00, 0x21, 0x01, 39} // a lone LZMA2 filter, property 39: a 3 GiB dictionary
	_, err := decode(stream(t, []part{{fields, []byte("x")}}, nil, 0), math.MaxUint32)
	if le, ok := errors.AsType[*unpack.LimitError](err); !ok || le.Limit != unpack.MaxDict || le.At != math.MaxInt {
		t.Errorf("Decode = %v, want *LimitError{MaxDict, math.MaxInt}", err)
	}
}

// TestDecode_StopsWhenCancelled pins that a cancelled context fails the next Read, though decoded output is still
// buffered, and every Read after it.
func TestDecode_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	r, err := xz.Decode(ctx, bytes.NewReader(read(t, "sample-crc32.srt.xz")), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if n, err := r.Read(make([]byte, 16)); n == 0 || err != nil {
		t.Fatalf("first Read = %d, %v; want data", n, err)
	}
	cancel()
	for range 2 {
		if n, err := r.Read(make([]byte, 16)); n != 0 || !errors.Is(err, context.Canceled) {
			t.Errorf("Read after cancel = %d, %v; want 0, context.Canceled", n, err)
		}
	}
}
