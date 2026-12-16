package unpack

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// decompress reads all of src through Decompress and closes it.
func decompress(t *testing.T, src []byte, f Format, maxOut int64, opts ...Option) ([]byte, error) {
	t.Helper()
	r, err := Decompress(t.Context(), bytes.NewReader(src), f, maxOut, opts...)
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
			if want := "unpack: corrupt or unreadable " + c.f.name() + " stream"; err.Error() != want {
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

// TestDecompress_Refusals pins each setup refusal as the module's fixed text with nothing in its chain, so no
// caller value, and no panic, comes out of a call set up wrong.
func TestDecompress_Refusals(t *testing.T) {
	t.Parallel()
	dec := func(r io.Reader, _ uint32) (io.ReadCloser, error) { return io.NopCloser(r), nil }
	noStream := func(io.Reader, uint32) (io.ReadCloser, error) { return nil, nil }
	cases := map[string]struct {
		f      Format
		maxOut int64
		opts   []Option
		want   string
	}{
		"zero maxOut":        {Raw, 0, nil, "unpack: maxOut must be positive"},
		"tar":                {Tar, 1, nil, "unpack: Decompress takes Raw, Gz, Bz2, Xz or Zstd"},
		"zip":                {Zip, 1, nil, "unpack: Decompress takes Raw, Gz, Bz2, Xz or Zstd"},
		"unknown format":     {Zstd + 1, 1, nil, "unpack: Decompress takes Raw, Gz, Bz2, Xz or Zstd"},
		"xz without decoder": {Xz, 1, nil, "unpack: no xz decoder; pass WithDecoder(Xz, ...)"},
		"zstd no decoder":    {Zstd, 1, []Option{WithDecoder(Xz, dec)}, "unpack: no zstd decoder; pass WithDecoder(Zstd, ...)"},
		"decoder for gz":     {Gz, 1, []Option{WithDecoder(Gz, dec)}, "unpack: WithDecoder takes Xz or Zstd"},
		"nil decoder":        {Xz, 1, []Option{WithDecoder(Xz, nil)}, "unpack: WithDecoder needs a decoder"},
		"nil Option":         {Raw, 1, []Option{nil}, "unpack: an Option is nil"},
		"no stream":          {Xz, 1, []Option{WithDecoder(Xz, noStream)}, "unpack: the Decoder returned no stream and no error"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, err := Decompress(t.Context(), strings.NewReader("x"), c.f, c.maxOut, c.opts...)
			if r != nil || err == nil || err.Error() != c.want || errors.Unwrap(err) != nil {
				t.Errorf("Decompress = %v, %v, want nil and the fixed error %q", r, err, c.want)
			}
		})
	}
}

// TestDecompress_PassesMaxDict pins the dictionary bound a Decoder receives: maxOut, clamped to uint32.
func TestDecompress_PassesMaxDict(t *testing.T) {
	t.Parallel()
	for maxOut, want := range map[int64]uint32{5: minDict, minDict + 1: minDict + 1, math.MaxInt64: min(math.MaxUint32, math.MaxInt)} {
		var got uint32
		dec := func(r io.Reader, maxDict uint32) (io.ReadCloser, error) {
			got = maxDict
			return io.NopCloser(r), nil
		}
		if _, err := decompress(t, []byte("x"), Zstd, maxOut, WithDecoder(Zstd, dec)); err != nil {
			t.Fatalf("Decompress(maxOut %d) = %v", maxOut, err)
		}
		if got != want {
			t.Errorf("maxOut %d: maxDict %d, want %d", maxOut, got, want)
		}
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
	r, err := Decompress(ctx, &cancelOnRead{cancel: cancel}, Raw, 1<<20)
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
	if _, err := Decompress(cancelled, strings.NewReader("x"), Raw, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("Decompress(cancelled ctx) = %v, want context.Canceled", err)
	}
}

// failOnce fails its first Read with a wrapped EOF and then serves data.
type failOnce struct {
	data   []byte
	failed bool
	reads  int
}

func (f *failOnce) Read(p []byte) (int, error) {
	f.reads++
	if !f.failed {
		f.failed = true
		return 0, fmt.Errorf("read: %w", io.EOF)
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	if len(f.data) == 0 {
		return n, io.EOF
	}
	return n, nil
}

// TestDecompress_FirstErrorIsLast pins that a failed stream stays failed: a later Read returns the same error and
// reads the source no more, so a source that recovers never makes a failed stream look whole.
func TestDecompress_FirstErrorIsLast(t *testing.T) {
	t.Parallel()
	bz, err := os.ReadFile(filepath.Join("testdata", "hello.bz2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []Format{Raw, Bz2} {
		data := map[Format][]byte{Raw: []byte("hello\n"), Bz2: bz}[f]
		src := &failOnce{data: data}
		r, err := Decompress(t.Context(), src, f, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		_, first := r.Read(make([]byte, 64))
		n, again := r.Read(make([]byte, 64))
		if first == nil || again != first || n != 0 { //nolint:errorlint // the same value, latched
			t.Errorf("%s: Read = %v, then %d, %v; want the first error again and no bytes", f.name(), first, n, again)
		}
		if src.reads != 1 {
			t.Errorf("%s: the source was read %d times, want once", f.name(), src.reads)
		}
		_ = r.Close()
	}
	// bzip2 itself does not latch a failed magic: junk before a valid stream, then the stream.
	r, err := Decompress(t.Context(), io.MultiReader(strings.NewReader("junk"), bytes.NewReader(bz)), Bz2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	_, first := r.Read(make([]byte, 64))
	if first == nil {
		t.Fatal("Read of junk = nil, want a corrupt stream")
	}
	if n, again := r.Read(make([]byte, 64)); n != 0 || again != first { //nolint:errorlint // the same value, latched
		t.Errorf("Read after the failure = %d, %v; want no bytes and the error", n, again)
	}
	_ = r.Close()
}

// TestMeter_NeverWraps pins the meter at the largest limit: a total one short of math.MaxInt64 takes one more byte
// and refuses the next without wrapping.
func TestMeter_NeverWraps(t *testing.T) {
	t.Parallel()
	b := &budget{ctxErr: func() error { return nil }, maxBytes: math.MaxInt64, f: Raw}
	total := int64(math.MaxInt64 - 1)
	m := &meter{r: strings.NewReader("abc"), b: b, total: &total, at: math.MaxInt64, limit: MaxBytes}
	p := make([]byte, 8)
	n, err := m.Read(p)
	if !isLimit(err, MaxBytes, math.MaxInt64) || n != 0 || total != math.MaxInt64-1 {
		t.Errorf("Read = %d, %v, total %d; want the limit with the total unchanged", n, err, total)
	}
	total = math.MaxInt64 - 1
	m = &meter{r: strings.NewReader("a"), b: &budget{ctxErr: b.ctxErr, maxBytes: math.MaxInt64, f: Raw}, total: &total, at: math.MaxInt64, limit: MaxBytes}
	if n, err := m.Read(p); n != 1 || err != nil || total != math.MaxInt64 {
		t.Errorf("Read = %d, %v, total %d; want 1 byte up to the limit", n, err, total)
	}
}

// readAhead serves data in one Read and counts every Read after it.
type readAhead struct {
	data  []byte
	after int
}

func (r *readAhead) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		r.after++
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestDecompress_GzipMemberEndsWithoutReadAhead pins that a gzip member's last bytes are returned before anything
// after the member is read, so a source that has sent one member and stays open still delivers it.
func TestDecompress_GzipMemberEndsWithoutReadAhead(t *testing.T) {
	t.Parallel()
	content := []byte("hello, world\n")
	src := &readAhead{data: gzipOf(t, content)}
	r, err := Decompress(t.Context(), src, Gz, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	buf := make([]byte, 1024)
	n, err := r.Read(buf)
	if err != nil || !bytes.Equal(buf[:n], content) || src.after != 0 {
		t.Errorf("Read = %q, %v, %d reads past the member; want the content, nil and none", buf[:n], err, src.after)
	}
	if rest, err := io.ReadAll(r); err != nil || len(rest) != 0 {
		t.Errorf("ReadAll after the member = %d bytes, %v; want the end", len(rest), err)
	}
}

// TestDecompress_LimitVerdictIsACopy pins that the latched limit is the module's own: a caller that changes the
// *LimitError it got reads the same verdict again.
func TestDecompress_LimitVerdictIsACopy(t *testing.T) {
	t.Parallel()
	r, err := Decompress(t.Context(), strings.NewReader("0123456789"), Raw, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = io.ReadAll(r)
	le, ok := errors.AsType[*LimitError](err)
	if !ok {
		t.Fatalf("ReadAll = %v, want a *LimitError", err)
	}
	for range 2 { // the first error comes from the meter, every later one from the latch
		le.Limit, le.At = MaxDict, 99
		_, err := r.Read(make([]byte, 8))
		if !isLimit(err, MaxBytes, 5) {
			t.Fatalf("Read after a changed verdict = %v, want *LimitError{MaxBytes, 5}", err)
		}
		le, _ = errors.AsType[*LimitError](err)
	}
}
