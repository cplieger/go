package zstd_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"testing"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/zstd"
	kzstd "github.com/klauspost/compress/zstd"
)

// decode reads all of src through Decode.
func decode(src []byte, maxDict uint32) ([]byte, error) {
	r, err := zstd.Decode(context.Background(), bytes.NewReader(src), maxDict)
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

// stream compresses b as a streamed frame, which declares a window and no content size.
func stream(t testing.TB, b []byte, opts ...kzstd.EOption) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := kzstd.NewWriter(&buf, append([]kzstd.EOption{kzstd.WithSingleSegment(false)}, opts...)...)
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

// single compresses b as one single-segment frame, which declares its content size and no window.
func single(t testing.TB, b []byte) []byte {
	t.Helper()
	w, err := kzstd.NewWriter(nil, kzstd.WithSingleSegment(true))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	return w.EncodeAll(b, nil)
}

// frame is a frame header: the magic number, then the descriptor and fields given.
func frame(fields ...byte) []byte {
	return append(binary.LittleEndian.AppendUint32(nil, 0xFD2FB528), fields...)
}

// block is a block header of type typ and size n, last when last is set.
func block(last bool, typ, n uint32) []byte {
	h := typ<<1 | n<<3
	if last {
		h |= 1
	}
	return []byte{byte(h), byte(h >> 8), byte(h >> 16)}
}

var content = bytes.Repeat([]byte("zstd content, "), 6000)

func TestDecode_RoundTrip(t *testing.T) {
	t.Parallel()
	skippable := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 0x184D2A5F), 3)
	skippable = append(skippable, 1, 2, 3)
	for _, tc := range []struct {
		name      string
		src, want []byte
	}{
		{"streamed", stream(t, content), content},
		{"no checksum", stream(t, content, kzstd.WithEncoderCRC(false)), content},
		{"single segment", single(t, content), content},
		{"empty content", single(t, nil), nil},
		{"raw and RLE blocks", append(append(frame(0x00, 0x00), block(false, 0, 3)...), append([]byte("abc"),
			append(block(true, 1, 4), 'z')...)...), []byte("abczzzz")},
		{"concatenated", append(stream(t, content), single(t, []byte("tail"))...), append(bytes.Clone(content), "tail"...)},
		{"skippable frames", append(append(bytes.Clone(skippable), single(t, []byte("x"))...), skippable...), []byte("x")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decode(tc.src, 1<<20)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Errorf("Decode = %d bytes, %v; want %d bytes", len(got), err, len(tc.want))
			}
		})
	}
}

func TestDecode_MaxDict(t *testing.T) {
	t.Parallel()
	t.Run("window above maxDict", func(t *testing.T) {
		t.Parallel()
		src := stream(t, content, kzstd.WithWindowSize(1<<16))
		if _, err := decode(src, 1<<16); err != nil {
			t.Errorf("Decode(maxDict = window) = %v, want nil", err)
		}
		_, err := decode(src, 1<<16-1)
		le, ok := errors.AsType[*unpack.LimitError](err)
		if !ok || le.Limit != unpack.MaxDict || le.At != 1<<16-1 || err.Error() != "unpack: input exceeds max_dict" {
			t.Errorf("Decode = %v, want *LimitError{MaxDict, 64 KiB - 1}", err)
		}
	})
	t.Run("refused from the frame header alone", func(t *testing.T) {
		t.Parallel()
		if _, err := decode(stream(t, content, kzstd.WithWindowSize(1<<16))[:6], 1<<15); !isLimit(err) {
			t.Errorf("Decode = %v, want a *LimitError before any block", err)
		}
	})
	t.Run("a later frame", func(t *testing.T) {
		t.Parallel()
		got, err := decode(append(single(t, []byte("first")), stream(t, content, kzstd.WithWindowSize(1<<20))...), 1<<16)
		if !isLimit(err) || string(got) != "first" {
			t.Errorf("Decode = %q, %v; want the first frame and a *LimitError", got, err)
		}
	})
	for _, n := range []int{11, 5000, 70000} {
		t.Run("single segment of "+strconv.Itoa(n)+" bytes", func(t *testing.T) {
			t.Parallel()
			src := single(t, content[:n])
			if _, err := decode(src, uint32(n)); err != nil {
				t.Errorf("Decode(maxDict = %d bytes of content) = %v, want nil", n, err)
			}
			if _, err := decode(src, uint32(n-1)); !isLimit(err) {
				t.Errorf("Decode(maxDict below %d bytes of content) = %v, want a *LimitError", n, err)
			}
		})
	}
}

// TestDecode_LargestSkippableFrame pins the skip at its widest, which a 32-bit build must still hold: the gate passes
// payload bytes that would be refused as a frame magic and reports the payload cut short.
func TestDecode_LargestSkippableFrame(t *testing.T) {
	t.Parallel()
	src := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 0x184D2A50), 1<<32-1)
	src = append(src, bytes.Repeat([]byte{0xFF}, 64)...)
	if _, err := decode(src, 1<<20); err == nil || err.Error() != "zstd: stream is cut short" {
		t.Errorf("Decode = %v, want the stream cut short inside the skippable frame", err)
	}
}

// TestDecode_HeaderFields reads frame headers with no block after them: a header whose window is above maxDict is a
// *LimitError, and one within it ends cut short.
func TestDecode_HeaderFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		header  []byte
		maxDict uint32
		limit   bool
	}{
		{"window 1 KiB", frame(0x00, 0x00), 1024, false},
		{"window 1 KiB over", frame(0x00, 0x00), 1023, true},
		{"window mantissa", frame(0x00, 0x01), 1151, true},
		{"window mantissa within", frame(0x00, 0x01), 1152, false},
		{"window exponent", frame(0x00, 0x08), 2047, true},
		{"window with a content size", frame(0x40, 0x00, 0xFF, 0xFF), 1024, false},
		{"one-byte content size", frame(0x20, 200), 199, true},
		{"one-byte content size within", frame(0x20, 200), 200, false},
		{"two-byte content size adds 256", frame(0x60, 0x20, 0x03), 1055, true},
		{"two-byte content size within", frame(0x60, 0x20, 0x03), 1056, false},
		{"four-byte content size", frame(0xA0, 0xE9, 0x03, 0, 0), 1000, true},
		{"eight-byte content size", frame(0xE0, 0, 0, 0, 0, 2, 0, 0, 0), 1<<32 - 1, true},
		{"one-byte dictionary id", frame(0x61, 0, 0x00, 0x03), 1000, true},
		{"two-byte dictionary id", frame(0x62, 0, 0, 0x00, 0x03), 1000, true},
		{"four-byte dictionary id", frame(0x63, 0, 0, 0, 0, 0x00, 0x03), 1000, true},
		{"reserved bit before a huge window", frame(0x08, 0xFF), 1024, false},
		// The widest fields, which a 32-bit build must still hold: a 2^41-byte window and the largest content size.
		{"largest window", frame(0x00, 0xFF), 1<<32 - 1, true},
		{"largest content size", frame(0xE0, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF), 1<<32 - 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := decode(tc.header, tc.maxDict)
			if isLimit(err) != tc.limit || err == nil {
				t.Errorf("Decode = %v, want a *LimitError: %t", err, tc.limit)
			}
		})
	}
}

func TestDecode_Refused(t *testing.T) {
	t.Parallel()
	good := stream(t, content)
	flip := func(i int) []byte {
		b := bytes.Clone(good)
		b[i] ^= 1
		return b
	}
	for name, src := range map[string][]byte{
		"empty":                 nil,
		"not zstd":              []byte("plain text, not a zstd stream"),
		"checksum":              flip(len(good) - 1),
		"block data":            flip(len(good) / 2),
		"reserved block type":   append(frame(0x00, 0x00), block(true, 3, 0)...),
		"unknown dictionary":    append(append(frame(0x21, 7, 1), block(true, 0, 1)...), 'a'),
		"trailing garbage":      append(bytes.Clone(good), "junk"...),
		"skippable cut short":   append(binary.LittleEndian.AppendUint32(nil, 0x184D2A50), 9, 0, 0, 0, 1),
		"skippable frame alone": binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 0x184D2A50), 0)[:6],
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := decode(src, 1<<20); err == nil || isLimit(err) {
				t.Errorf("Decode = %v, want a corrupt-stream error", err)
			}
		})
	}
	t.Run("block larger than its window", func(t *testing.T) {
		t.Parallel()
		// klauspost/compress reports this as ErrWindowSizeExceeded, the error a window over its bound also gets; the
		// gate alone decides a limit, so this is a corrupt frame.
		src := append(append(frame(0x00, 0x00), block(true, 0, 2000)...), make([]byte, 2000)...)
		_, err := decode(src, 1<<20)
		if err == nil || err.Error() != "zstd: frame data is invalid" || errors.Unwrap(err) != nil {
			t.Errorf("Decode = %v, want a corrupt frame with no cause", err)
		}
	})
	t.Run("every truncation", func(t *testing.T) {
		t.Parallel()
		for n := range good {
			if _, err := decode(good[:n], 1<<20); err == nil || isLimit(err) {
				t.Fatalf("Decode(first %d bytes) = %v, want a corrupt-stream error", n, err)
			}
		}
	})
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestDecode_ReadErrorIsPathFree(t *testing.T) {
	t.Parallel()
	cause := errors.New("read /srv/secret/file.zst: input/output error")
	r, err := zstd.Decode(t.Context(), io.MultiReader(bytes.NewReader(stream(t, content)[:20]), errReader{cause}), 1<<20)
	if err == nil {
		_, err = io.ReadAll(r)
	}
	if err == nil || err.Error() != "zstd: input could not be read" || errors.Unwrap(err) != nil {
		t.Errorf("Decode = %v, want a fixed error with no cause", err)
	}
}

// entering closes entered when its first Read starts.
type entering struct {
	r       io.Reader
	entered chan struct{}
	once    sync.Once
}

func (e *entering) Read(p []byte) (int, error) {
	e.once.Do(func() { close(e.entered) })
	return e.r.Read(p)
}

func TestDecode_CloseWhileReading(t *testing.T) {
	t.Parallel()
	pr, pw := io.Pipe()
	src := &entering{r: pr, entered: make(chan struct{})}
	r, err := zstd.Decode(t.Context(), src, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(r)
		read <- err
	}()
	<-src.entered // the Read is pending in the source
	closed := make(chan error, 1)
	go func() { closed <- r.Close() }()
	head := stream(t, content)[:20]
	go func() {
		_, _ = pw.Write(head)
		pw.CloseWithError(errors.New("writer gone"))
	}()
	defer pr.Close()
	if err := <-read; err == nil {
		t.Error("ReadAll = nil, want an error")
	}
	if err := <-closed; err != nil {
		t.Errorf("Close = %v, want nil", err)
	}
	if _, err := r.Read(make([]byte, 1)); err == nil {
		t.Error("Read after Close = nil error, want one")
	}
	if err := r.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
}

func TestDecode_ThroughUnpack(t *testing.T) {
	t.Parallel()
	opt := unpack.WithDecoder(unpack.Zstd, zstd.Decode)
	decompress := func(src []byte, maxOut int64) ([]byte, error) {
		r, err := unpack.Decompress(t.Context(), bytes.NewReader(src), unpack.Zstd, maxOut, opt)
		if err != nil {
			return nil, err
		}
		got, err := io.ReadAll(r)
		if cerr := r.Close(); err == nil {
			err = cerr
		}
		return got, err
	}
	t.Run("Decompress", func(t *testing.T) {
		t.Parallel()
		if got, err := decompress(stream(t, content), 1<<20); err != nil || !bytes.Equal(got, content) {
			t.Errorf("Decompress = %d bytes, %v; want the content", len(got), err)
		}
	})
	t.Run("Decompress output as small as maxOut", func(t *testing.T) {
		t.Parallel()
		if got, err := decompress(single(t, []byte("hello world")), 11); err != nil || string(got) != "hello world" {
			t.Errorf("Decompress = %q, %v; want hello world", got, err)
		}
	})
	t.Run("Decompress past maxOut", func(t *testing.T) {
		t.Parallel()
		maxOut := int64(len(content) - 1)
		_, err := decompress(stream(t, content, kzstd.WithWindowSize(1<<10)), maxOut)
		if le, ok := errors.AsType[*unpack.LimitError](err); !ok || le.Limit != unpack.MaxBytes || le.At != maxOut {
			t.Errorf("Decompress = %v, want *LimitError{MaxBytes, %d}", err, maxOut)
		}
	})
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

// TestDecode_BytesWithAFailureAreNotUsed pins the source beneath the buffer: a read that returns a whole valid frame
// together with an error that is not io.EOF itself decodes nothing.
func TestDecode_BytesWithAFailureAreNotUsed(t *testing.T) {
	t.Parallel()
	for name, serr := range map[string]error{"wrapped EOF": fmt.Errorf("read: %w", io.EOF), "unexpected EOF": io.ErrUnexpectedEOF} {
		r, err := zstd.Decode(t.Context(), &failsWithData{data: single(t, []byte("hello world")), err: serr}, 1<<20)
		var got []byte
		if err == nil {
			got, err = io.ReadAll(r)
			_ = r.Close()
		}
		if err == nil || len(got) != 0 || isLimit(err) {
			t.Errorf("%s: Decode = %d bytes, %v; want no bytes and a corrupt-stream error", name, len(got), err)
		}
	}
}

// TestDecode_LimitVerdictIsACopy pins that a caller that changes the *LimitError it got reads the same verdict again.
func TestDecode_LimitVerdictIsACopy(t *testing.T) {
	t.Parallel()
	r, err := zstd.Decode(t.Context(), bytes.NewReader(stream(t, content, kzstd.WithWindowSize(1<<16))), 1<<16-1)
	if err == nil {
		_, err = r.Read(make([]byte, 64))
	}
	le, ok := errors.AsType[*unpack.LimitError](err)
	if !ok || r == nil {
		t.Fatalf("Decode then Read = %v, want a *LimitError from Read", err)
	}
	le.Limit, le.At = unpack.MaxBytes, 1
	_, err = r.Read(make([]byte, 64))
	if le, ok := errors.AsType[*unpack.LimitError](err); !ok || le.Limit != unpack.MaxDict || le.At != 1<<16-1 {
		t.Errorf("Read after a changed verdict = %v, want *LimitError{MaxDict, 64 KiB - 1}", err)
	}
}

// TestDecode_StopsWhenCancelled pins that a cancelled context fails the next Read, though decoded output is still
// buffered, and every Read after it.
func TestDecode_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	r, err := zstd.Decode(ctx, bytes.NewReader(stream(t, content)), 1<<20)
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

// TestDecode_FirstErrorIsLast pins the reader's own latch: after a failure every Read returns that same error and the
// backend is not asked again.
func TestDecode_FirstErrorIsLast(t *testing.T) {
	t.Parallel()
	bad := stream(t, content)
	bad[len(bad)/2] ^= 1
	r, err := zstd.Decode(t.Context(), bytes.NewReader(bad), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, first := io.ReadAll(r)
	if first == nil {
		t.Fatal("ReadAll = nil, want the corrupt block")
	}
	for range 2 {
		if n, again := r.Read(make([]byte, 16)); n != 0 || again != first { //nolint:errorlint // the latched value itself
			t.Errorf("Read after %v = %d, %v; want 0 and the same error", first, n, again)
		}
	}
}
