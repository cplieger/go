package unpack

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/unpack/internal/seal"
)

func gzipOf(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testDict is the dictionary limit of the tests that name none.
const testDict = 1 << 26

// decompress reads all of src through Decompress and closes it.
func decompress(t *testing.T, src []byte, f Format, maxOut int64, opts ...Option) ([]byte, error) {
	t.Helper()
	r, err := Decompress(t.Context(), bytes.NewReader(src), f, maxOut, testDict, opts...)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return b, err
}

func isLimit(err error, field Limit, at int64) bool {
	le, ok := errors.AsType[*LimitError](err)
	return ok && le.Limit == field && le.At == at
}

func TestDecompress_Formats(t *testing.T) {
	t.Parallel()
	bz, err := os.ReadFile(filepath.Join("testdata", "hello.bz2"))
	if err != nil {
		t.Fatal(err)
	}
	hello := []byte("hello\n")
	cases := map[string]struct {
		src []byte
		f   Format
	}{
		"raw":                {hello, Raw},
		"gz":                 {gzipOf(t, hello), Gz},
		"gz two members":     {append(gzipOf(t, []byte("hel")), gzipOf(t, []byte("lo\n"))...), Gz},
		"gz zero padding":    {append(gzipOf(t, hello), make([]byte, 1024)...), Gz},
		"gz members padding": {append(append(gzipOf(t, []byte("he")), gzipOf(t, []byte("llo\n"))...), 0, 0), Gz},
		"bz2":                {bz, Bz2},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := decompress(t, c.src, c.f, 1<<20)
			if err != nil || !bytes.Equal(got, hello) {
				t.Errorf("Decompress = %q, %v, want %q", got, err, hello)
			}
		})
	}
}

// TestDecompress_Corrupt pins that a corrupt stream is an error that is not a *LimitError and names no input.
func TestDecompress_Corrupt(t *testing.T) {
	t.Parallel()
	gz := gzipOf(t, []byte("hello, secret-input\n"))
	badCRC := bytes.Clone(gz)
	badCRC[len(badCRC)-8] ^= 0xff
	cases := map[string]struct {
		src []byte
		f   Format
	}{
		"gz truncated":     {gz[:len(gz)-4], Gz},
		"gz bad crc":       {badCRC, Gz},
		"gz not gzip":      {[]byte("secret-input"), Gz},
		"gz empty":         {nil, Gz},
		"gz after padding": {append(append(bytes.Clone(gz), 0, 0), "secret-input"...), Gz},
		"bz2 not bzip2":    {[]byte("secret-input"), Bz2},
		"bz2 truncated":    {[]byte("BZh9"), Bz2},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := decompress(t, c.src, c.f, 1<<20)
			if err == nil {
				t.Fatal("Decompress = nil, want a corrupt-stream error")
			}
			if want := "unpack: corrupt " + c.f.name() + " stream"; err.Error() != want {
				t.Errorf("Error() = %q, want %q", err, want)
			}
			if errors.Unwrap(err) != nil {
				t.Errorf("Decompress = %v, want no cause", err)
			}
		})
	}
}

func TestDecompress_MaxOut(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("x"), 1000)
	for _, f := range []Format{Raw, Gz} {
		src := data
		if f == Gz {
			src = gzipOf(t, data)
		}
		t.Run(f.name(), func(t *testing.T) {
			t.Parallel()
			got, err := decompress(t, src, f, 1000)
			if err != nil || len(got) != 1000 {
				t.Errorf("at the limit: %d bytes, %v, want 1000 and nil", len(got), err)
			}
			got, err = decompress(t, src, f, 999)
			if !isLimit(err, MaxBytes, 999) {
				t.Errorf("one byte over: %v, want *LimitError{MaxBytes, 999}", err)
			}
			if len(got) > 999 {
				t.Errorf("one byte over returned %d bytes, want at most the limit", len(got))
			}
		})
	}
	got, err := decompress(t, data, Raw, math.MaxInt64)
	if err != nil || len(got) != 1000 {
		t.Errorf("unbounded maxOut: %d bytes, %v, want 1000 and nil", len(got), err)
	}
}

func TestDecompress_Refusals(t *testing.T) {
	t.Parallel()
	dec := sealed(seal.Xz, func(r io.Reader, _ uint32) (io.ReadCloser, error) { return io.NopCloser(r), nil })
	cases := map[string]struct {
		f      Format
		maxOut int64
		opts   []Option
		want   string
	}{
		"zero maxOut":        {Raw, 0, nil, "maxOut and maxDict must be positive"},
		"tar":                {Tar, 1, nil, "use Extract"},
		"zip":                {Zip, 1, nil, "use Extract"},
		"unknown format":     {Zstd + 1, 1, nil, "use Extract"},
		"xz without decoder": {Xz, 1, nil, "no xz decoder"},
		"zstd no decoder":    {Zstd, 1, []Option{dec}, "no zstd decoder"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, err := Decompress(t.Context(), strings.NewReader("x"), c.f, c.maxOut, 1, c.opts...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Decompress = %v, %v, want %q", r, err, c.want)
			}
		})
	}
}

// cancelOnRead cancels its context on the first Read and returns data.
type cancelOnRead struct {
	cancel context.CancelFunc
}

func (c *cancelOnRead) Read(p []byte) (int, error) {
	c.cancel()
	return copy(p, "abc"), nil
}

func TestDecompress_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	r, err := Decompress(ctx, &cancelOnRead{cancel: cancel}, Raw, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = io.ReadAll(r)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("ReadAll = %v, want context.Canceled", err)
	}
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	if _, err := Decompress(cancelled, strings.NewReader("x"), Raw, 1, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("Decompress(cancelled ctx) = %v, want context.Canceled", err)
	}
}
